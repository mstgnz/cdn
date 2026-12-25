package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/mstgnz/cdn/service"
)

var errListing = errors.New("unit test listing failure")

// memStore is MinIO in memory, for the calls backfill and tiering make.
type memStore struct {
	service.ObjectStore // only the methods below are called

	mu       sync.Mutex
	objects  map[string][]byte // "bucket/key"
	breaks   map[string]int    // key -> how many times a listing fails right after it ("" is the start)
	listings int               // ListObjects calls

	listerEnd  sync.Once
	listerDone chan struct{} // closed when the first listing goroutine ends
}

func newMemStore(objects map[string]string) *memStore {
	s := &memStore{objects: map[string][]byte{}, listerDone: make(chan struct{})}
	for k, v := range objects {
		s.objects[k] = []byte(v)
	}
	return s
}

func (s *memStore) remove(bucket, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, bucket+"/"+key)
}

// breakAt reports whether a listing positioned after key fails now.
func (s *memStore) breakAt(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.breaks[key] == 0 {
		return false
	}
	s.breaks[key]--
	return true
}

func (s *memStore) listed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listings
}

// ListObjects behaves like minio-go: an error is the last entry before the
// channel closes, and after a cancel it sends ctx.Err() with a blocking send.
func (s *memStore) ListObjects(ctx context.Context, bucket string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo {
	s.mu.Lock()
	s.listings++
	var infos []minio.ObjectInfo
	for k, v := range s.objects {
		key, ok := strings.CutPrefix(k, bucket+"/")
		if ok && key > opts.StartAfter {
			infos = append(infos, minio.ObjectInfo{Key: key, Size: int64(len(v)), LastModified: time.Unix(0, 0).UTC()})
		}
	}
	s.mu.Unlock()
	sort.Slice(infos, func(i, j int) bool { return infos[i].Key < infos[j].Key })

	ch := make(chan minio.ObjectInfo)
	go func() {
		defer s.listerEnd.Do(func() { close(s.listerDone) })
		defer close(ch)
		pos := opts.StartAfter
		for i := 0; ; i++ {
			var next minio.ObjectInfo
			broken := s.breakAt(pos)
			switch {
			case broken:
				next.Err = errListing
			case i == len(infos):
				return
			default:
				next = infos[i]
			}
			select {
			case ch <- next:
			case <-ctx.Done():
				ch <- minio.ObjectInfo{Err: ctx.Err()}
				return
			}
			if broken {
				return
			}
			pos = next.Key
		}
	}()
	return ch
}

func (s *memStore) StatObject(_ context.Context, bucket, key string, _ minio.StatObjectOptions) (minio.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.objects[bucket+"/"+key]
	if !ok {
		return minio.ObjectInfo{}, minio.ErrorResponse{Code: "NoSuchKey", StatusCode: 404}
	}
	return minio.ObjectInfo{Key: key, Size: int64(len(v))}, nil
}

func (s *memStore) OpenObject(_ context.Context, bucket, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.objects[bucket+"/"+key]
	if !ok {
		return nil, minio.ErrorResponse{Code: "NoSuchKey", StatusCode: 404}
	}
	return io.NopCloser(bytes.NewReader(v)), nil
}

// memArchive is an enabled archive in memory; onPut runs after a write lands.
type memArchive struct {
	service.Archive // only the methods below are called

	mu      sync.Mutex
	objects map[string]int64
	onPut   func(bucket, key string)
	putErr  error
}

func (a *memArchive) held() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.objects)
}

func (a *memArchive) Enabled() bool         { return true }
func (a *memArchive) InScope(_ string) bool { return true }

func (a *memArchive) Location(bucket, key string) string {
	return "s3://unit-test-archive/" + bucket + "/" + key
}

func (a *memArchive) Stat(_ context.Context, bucket, key string) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	size, ok := a.objects[bucket+"/"+key]
	if !ok {
		return 0, service.ErrArchiveNotFound
	}
	return size, nil
}

func (a *memArchive) Put(_ context.Context, bucket, key string, body io.Reader) error {
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if a.putErr != nil {
		return a.putErr
	}
	a.mu.Lock()
	a.objects[bucket+"/"+key] = int64(len(b))
	a.mu.Unlock()
	if a.onPut != nil {
		a.onPut(bucket, key)
	}
	return nil
}

func newTestRunner(store *memStore, archive *memArchive, limit int64) *runner {
	return &runner{
		tiering: service.NewTiering(store, archive),
		store:   store,
		archive: archive,
		stats:   &stats{},
		apply:   true,
		workers: 1,
		limit:   limit,
		stop:    make(chan struct{}),
	}
}

// A DELETE that lands while backfill copies the object leaves a copy in S3. It
// is reported, never removed: an eviction looks the same from MinIO.
func TestHandleReportsAnObjectThatLeftMinioDuringItsCopy(t *testing.T) {
	store := newMemStore(map[string]string{"bucket-a/a.jpg": "bytes"})
	archive := &memArchive{objects: map[string]int64{}}
	archive.onPut = func(bucket, key string) { store.remove(bucket, key) }
	b := newTestRunner(store, archive, 0)

	info := minio.ObjectInfo{Key: "a.jpg", Size: 5}
	if !b.handle(context.Background(), "bucket-a", info) {
		t.Fatal("handle reported a failure, want the object passed")
	}

	if got := b.stats.uploaded.Load(); got != 1 {
		t.Errorf("uploaded = %d, want 1", got)
	}
	if got := b.stats.vanished.Load(); got != 1 {
		t.Errorf("vanished = %d, want 1", got)
	}
	if _, err := archive.Stat(context.Background(), "bucket-a", "a.jpg"); err != nil {
		t.Fatalf("the archived copy is gone: %v", err)
	}
}

// Deleted between the listing and its copy: nothing to copy, nothing to retry.
func TestHandleCountsAnObjectDeletedBeforeItsCopyAsGone(t *testing.T) {
	b := newTestRunner(newMemStore(nil), &memArchive{objects: map[string]int64{}}, 0)

	if !b.handle(context.Background(), "bucket-a", minio.ObjectInfo{Key: "gone.jpg", Size: 5}) {
		t.Fatal("a deleted object held the resume point")
	}
	if gone, failed := b.stats.gone.Load(), b.stats.failed.Load(); gone != 1 || failed != 0 {
		t.Fatalf("gone=%d failed=%d, want 1 and 0", gone, failed)
	}
}

// A copy that fails while the object is still there must be retried: it holds
// the resume point and counts as failed.
func TestHandleCountsAFailedCopyAsFailed(t *testing.T) {
	store := newMemStore(map[string]string{"bucket-a/a.jpg": "bytes"})
	archive := &memArchive{objects: map[string]int64{}, putErr: errors.New("unit test put failure")}
	b := newTestRunner(store, archive, 0)

	if b.handle(context.Background(), "bucket-a", minio.ObjectInfo{Key: "a.jpg", Size: 5}) {
		t.Fatal("a failed copy let the resume point pass it")
	}
	if gone, failed := b.stats.gone.Load(), b.stats.failed.Load(); gone != 0 || failed != 1 {
		t.Fatalf("gone=%d failed=%d, want 0 and 1", gone, failed)
	}
}

// A MinIO that stalls mid-listing must cost a retry, not the rest of the bucket:
// every object is copied once, whether the break falls before the first key,
// between keys, or after the last key.
func TestRunContinuesABrokenListingAfterTheLastListedKey(t *testing.T) {
	for _, at := range []string{"", "1.jpg", "2.jpg", "4.jpg"} {
		t.Run("break after "+at, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := newMemStore(map[string]string{
					"bucket-a/1.jpg": "one",
					"bucket-a/2.jpg": "two",
					"bucket-a/3.jpg": "three",
					"bucket-a/4.jpg": "four",
				})
				store.breaks = map[string]int{at: 2}
				archive := &memArchive{objects: map[string]int64{}}
				b := newTestRunner(store, archive, 0)

				mark := newProgressMark("")
				if !b.run(context.Background(), "bucket-a", "", mark) {
					t.Fatal("the bucket was reported incomplete after the listing recovered")
				}
				if got := archive.held(); got != 4 {
					t.Errorf("archive holds %d objects, want 4", got)
				}
				scanned, skipped, failed := b.stats.scanned.Load(), b.stats.skipped.Load(), b.stats.failed.Load()
				if scanned != 4 || skipped != 0 || failed != 0 {
					t.Errorf("scanned=%d skipped=%d failed=%d, want 4, 0 and 0", scanned, skipped, failed)
				}
				if got := mark.position(); got != "4.jpg" {
					t.Errorf("resume position = %q, want 4.jpg", got)
				}
			})
		})
	}
}

// Objects outside the dates never move the resume point, so a retry has to
// continue from the last listed key, or it walks them all again.
func TestRunCountsAnObjectOutsideTheDatesOnceAcrossARetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemStore(map[string]string{"bucket-a/1.jpg": "one", "bucket-a/2.jpg": "two"})
		store.breaks = map[string]int{"1.jpg": 1}
		b := newTestRunner(store, &memArchive{objects: map[string]int64{}}, 0)
		dates, err := newWindow("2026-01-01", "")
		if err != nil {
			t.Fatal(err)
		}
		b.dates = dates

		if !b.run(context.Background(), "bucket-a", "", newProgressMark("")) {
			t.Fatal("the bucket was reported incomplete after the listing recovered")
		}
		if got := b.stats.outside.Load(); got != 2 {
			t.Fatalf("outside = %d, want 2", got)
		}
	})
}

// The retry budget is per stall: a long walk may meet more stalls than one
// budget holds, as long as it moves between them.
func TestRunRenewsItsListingRetriesAfterProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemStore(map[string]string{"bucket-a/1.jpg": "one", "bucket-a/2.jpg": "two"})
		store.breaks = map[string]int{"": 10, "1.jpg": 10, "2.jpg": 10}
		b := newTestRunner(store, &memArchive{objects: map[string]int64{}}, 0)

		if !b.run(context.Background(), "bucket-a", "", newProgressMark("")) {
			t.Fatal("stalls with progress between them used up one retry budget")
		}
	})
}

// A listing that never recovers leaves part of the bucket unseen, so the bucket
// is not complete, the failure counts once, and the resume point stays put.
func TestRunIsIncompleteWhenTheListingNeverRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemStore(map[string]string{"bucket-a/1.jpg": "one", "bucket-a/2.jpg": "two"})
		store.breaks = map[string]int{"1.jpg": 1000}
		b := newTestRunner(store, &memArchive{objects: map[string]int64{}}, 0)

		mark := newProgressMark("")
		if b.run(context.Background(), "bucket-a", "", mark) {
			t.Fatal("a bucket with a listing error was reported complete")
		}
		if got := b.stats.failed.Load(); got != 1 {
			t.Errorf("failed = %d, want 1 for the listing error", got)
		}
		if got := store.listed(); got != 11 {
			t.Errorf("listed %d times, want the first try and 10 retries", got)
		}
		if got := mark.position(); got != "1.jpg" {
			t.Errorf("resume position = %q, want 1.jpg, the last key before the break", got)
		}
	})
}

// Neither signal may wait out a retry pause.
func TestRunEndsAListingRetryPauseOnASignal(t *testing.T) {
	for _, signal := range []string{"stop", "abort"} {
		t.Run(signal, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := newMemStore(map[string]string{"bucket-a/1.jpg": "one"})
				store.breaks = map[string]int{"": 1000}
				b := newTestRunner(store, &memArchive{objects: map[string]int64{}}, 0)
				stop := make(chan struct{})
				b.stop = stop
				ctx, abort := context.WithCancel(context.Background())
				defer abort()

				start := time.Now()
				time.AfterFunc(time.Second, func() {
					if signal == "stop" {
						close(stop)
						return
					}
					abort()
				})
				if b.run(ctx, "bucket-a", "", newProgressMark("")) {
					t.Fatal("a stopped run reported the bucket complete")
				}
				if got := time.Since(start); got != time.Second {
					t.Errorf("run returned after %s, want 1s, when the signal came", got)
				}
				if got := b.stats.failed.Load(); got != 0 {
					t.Errorf("failed = %d, want 0: the operator stopped it", got)
				}
			})
		})
	}
}

// After the first signal no new copy may start. Objects already queued are left
// for the next run, and the resume point stays before them.
func TestRunStartsNoCopyAfterTheStopSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		objects := map[string]string{}
		for n := 1; n <= 6; n++ {
			objects[fmt.Sprintf("bucket-a/%d.jpg", n)] = "bytes"
		}
		store := newMemStore(objects)
		archive := &memArchive{objects: map[string]int64{}}
		b := newTestRunner(store, archive, 0)
		stop := make(chan struct{})
		b.stop = stop

		// One worker and a queue of four. The signal comes once every other
		// goroutine is blocked: 1.jpg is being copied, 2-5 wait in the queue and
		// the feeder waits to queue 6. Signalled earlier, the feeder can drop 6
		// before queueing it, which is also correct but leaves 4.
		var once sync.Once
		archive.onPut = func(string, string) {
			once.Do(func() {
				synctest.Wait()
				close(stop)
			})
		}

		mark := newProgressMark("")
		if b.run(context.Background(), "bucket-a", "", mark) {
			t.Fatal("a stopped run reported the bucket complete")
		}
		if got := archive.held(); got != 1 {
			t.Fatalf("copied %d objects, want only the one in flight at the signal", got)
		}
		if got := b.stats.left.Load(); got != 5 {
			t.Errorf("left = %d, want 5", got)
		}
		if got := mark.position(); got != "1.jpg" {
			t.Fatalf("resume position = %q, want 1.jpg", got)
		}
	})
}

// A run stopped by -limit must let the lister end, or every stopped bucket
// leaks a goroutine blocked on its last send.
func TestRunEndsItsListingAfterAnEarlyStop(t *testing.T) {
	store := newMemStore(map[string]string{
		"bucket-a/1.jpg": "one",
		"bucket-a/2.jpg": "two",
		"bucket-a/3.jpg": "three",
	})
	archive := &memArchive{objects: map[string]int64{}}
	b := newTestRunner(store, archive, 1)

	if b.run(context.Background(), "bucket-a", "", newProgressMark("")) {
		t.Fatal("a run stopped by -limit reported the bucket complete")
	}

	select {
	case <-store.listerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the listing goroutine is still blocked after run returned")
	}
}
