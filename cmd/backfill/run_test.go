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

// memStore is MinIO in memory, for the calls backfill and tiering make.
type memStore struct {
	service.ObjectStore // only the methods below are called

	mu      sync.Mutex
	objects map[string][]byte // "bucket/key"
	listErr error             // sent as the first listing entry when set

	listerDone chan struct{}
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

// ListObjects behaves like minio-go after a cancel: it sends ctx.Err() with a
// blocking send before it closes the channel.
func (s *memStore) ListObjects(ctx context.Context, bucket string, opts minio.ListObjectsOptions) <-chan minio.ObjectInfo {
	s.mu.Lock()
	var infos []minio.ObjectInfo
	for k, v := range s.objects {
		key, ok := strings.CutPrefix(k, bucket+"/")
		if ok && key > opts.StartAfter {
			infos = append(infos, minio.ObjectInfo{Key: key, Size: int64(len(v)), LastModified: time.Unix(0, 0).UTC()})
		}
	}
	s.mu.Unlock()
	sort.Slice(infos, func(i, j int) bool { return infos[i].Key < infos[j].Key })

	if s.listErr != nil {
		infos = append([]minio.ObjectInfo{{Err: s.listErr}}, infos...)
	}

	ch := make(chan minio.ObjectInfo)
	go func() {
		defer close(s.listerDone)
		defer close(ch)
		for _, info := range infos {
			select {
			case ch <- info:
			case <-ctx.Done():
				ch <- minio.ObjectInfo{Err: ctx.Err()}
				return
			}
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

// A listing error means part of the bucket was never seen, so the bucket is
// not complete even if every listed object was copied.
func TestRunIsIncompleteAfterAListingError(t *testing.T) {
	store := newMemStore(map[string]string{"bucket-a/a.jpg": "bytes"})
	store.listErr = errors.New("unit test listing failure")
	b := newTestRunner(store, &memArchive{objects: map[string]int64{}}, 0)

	if b.run(context.Background(), "bucket-a", "", newProgressMark("")) {
		t.Fatal("a bucket with a listing error was reported complete")
	}
	if got := b.stats.failed.Load(); got != 1 {
		t.Fatalf("failed = %d, want 1 for the listing error", got)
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
