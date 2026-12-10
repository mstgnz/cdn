package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

func newTestMirror(store *fakeStore, archive *fakeArchive, queue, workers int) *ArchiveMirror {
	return NewArchiveMirror(store, archive, queue, workers)
}

func drain(t *testing.T, m *ArchiveMirror) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// The copy reads the object back from MinIO, so the upload request does not
// wait for S3 and no file bytes sit in memory while a job is queued.
func TestMirrorCopiesTheStoredObject(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	archive := &fakeArchive{enabled: true}
	m := newTestMirror(store, archive, 10, 1)
	m.Start()

	if got := m.Enqueue("photos", "cat.jpg"); got != MirrorQueued {
		t.Fatalf("Enqueue = %v, want MirrorQueued", got)
	}
	drain(t, m)

	if len(archive.putBodies) != 1 || archive.putBodies[0] != "image bytes" {
		t.Fatalf("archive received %q, want [image bytes]", archive.putBodies)
	}
}

func TestMirrorSkipsWhenThereIsNothingToMirrorTo(t *testing.T) {
	cases := map[string]*fakeArchive{
		"archive off":         {enabled: false},
		"bucket out of scope": {enabled: true, scope: map[string]struct{}{"photos": {}}},
	}
	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{contents: map[string][]byte{"videos/clip.mp4": []byte("frames")}}
			m := newTestMirror(store, archive, 10, 1)
			m.Start()

			if got := m.Enqueue("videos", "clip.mp4"); got != MirrorSkipped {
				t.Fatalf("Enqueue = %v, want MirrorSkipped", got)
			}
			drain(t, m)
			if archive.putCount() != 0 {
				t.Fatalf("mirrored with nowhere to mirror to: %v", archive.putBodies)
			}
		})
	}
}

// A full queue must not block or fail the upload: the object is safe in MinIO
// and the weekly backfill copies it.
func TestMirrorRefusesWithoutBlockingWhenTheQueueIsFull(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{
		"photos/a.jpg": []byte("a"),
		"photos/b.jpg": []byte("b"),
	}}
	archive := &fakeArchive{enabled: true}
	m := newTestMirror(store, archive, 1, 1) // not started: nothing drains the queue

	if got := m.Enqueue("photos", "a.jpg"); got != MirrorQueued {
		t.Fatalf("first Enqueue = %v, want MirrorQueued", got)
	}
	done := make(chan MirrorStatus, 1)
	go func() { done <- m.Enqueue("photos", "b.jpg") }()
	select {
	case got := <-done:
		if got != MirrorQueueFull {
			t.Fatalf("second Enqueue = %v, want MirrorQueueFull", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Enqueue blocked on a full queue")
	}

	m.Start()
	drain(t, m)
	if archive.putCount() != 1 {
		t.Fatalf("want only the queued object archived, got %v", archive.putBodies)
	}
}

// Deleted before its turn came: nothing to copy.
func TestMirrorSkipsAnObjectDeletedBeforeItsTurn(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{}}
	archive := &fakeArchive{enabled: true}
	m := newTestMirror(store, archive, 10, 1)
	m.Start()

	m.Enqueue("photos", "gone.jpg")
	drain(t, m)

	if archive.putCount() != 0 || len(archive.removedKeys()) != 0 {
		t.Fatalf("touched the archive for a missing object: put %v, removed %v", archive.putBodies, archive.removed)
	}
}

// The owner evicts the object (POST /archive, evict by default) while its mirror
// copy is in flight. Afterwards MinIO has nothing and the archive copy is the
// only one: the mirror must never take it away.
func TestMirrorKeepsTheCopyOfAnObjectEvictedDuringIt(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	archive := &fakeArchive{enabled: true}
	tiering := NewTiering(store, archive)
	var once sync.Once
	archive.onPut = func(bucket, object string) {
		once.Do(func() {
			if res := tiering.ArchiveObject(context.Background(), bucket, object, true); res.Outcome != TierArchived {
				t.Errorf("eviction: got %q (err %v), want %q", res.Outcome, res.Err, TierArchived)
			}
		})
	}
	m := newTestMirror(store, archive, 10, 1)
	m.Start()

	m.Enqueue("photos", "cat.jpg")
	drain(t, m)

	if _, err := store.StatObject(context.Background(), "photos", "cat.jpg", minio.StatObjectOptions{}); !IsNoSuchKey(err) {
		t.Fatalf("the eviction left a local copy (stat err %v)", err)
	}
	if _, err := archive.Stat(context.Background(), "photos", "cat.jpg"); err != nil {
		t.Fatalf("the only copy is gone from the archive: %v", err)
	}
	if got := archive.removedKeys(); len(got) != 0 {
		t.Fatalf("the mirror removed from the archive: %v", got)
	}
}

// A DELETE that lands while the copy is in flight leaves the copy behind; that
// residual is accepted and logged, because the mirror cannot tell it from an
// eviction. The mirror still must not remove anything.
func TestMirrorLeavesTheCopyWhenTheSourceLeftDuringIt(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	archive := &fakeArchive{enabled: true}
	archive.onPut = func(bucket, object string) { store.deleteContent(bucket, object) }
	m := newTestMirror(store, archive, 10, 1)
	m.Start()

	m.Enqueue("photos", "cat.jpg")
	drain(t, m)

	if archive.putCount() != 1 || len(archive.removedKeys()) != 0 {
		t.Fatalf("want one copy and no removal, got put %v, removed %v", archive.putBodies, archive.removedKeys())
	}
}

// A panic in one copy must not take the replica down or stop the queue: the
// next job is still copied and Shutdown still drains.
func TestMirrorSurvivesAPanicInOneCopy(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{
		"photos/bad.jpg":  []byte("bad"),
		"photos/good.jpg": []byte("good"),
	}}
	archive := &fakeArchive{enabled: true}
	archive.onPut = func(_, object string) {
		if object == "bad.jpg" {
			panic("unit test panic")
		}
	}
	m := newTestMirror(store, archive, 10, 1)
	m.Start()

	m.Enqueue("photos", "bad.jpg")
	m.Enqueue("photos", "good.jpg")
	drain(t, m)

	if _, err := archive.Stat(context.Background(), "photos", "good.jpg"); err != nil {
		t.Fatalf("the job after the panic was not copied: %v", err)
	}
}

func TestMirrorShutdownDrainsTheQueueAndRefusesNewWork(t *testing.T) {
	contents := map[string][]byte{}
	for i := 0; i < 50; i++ {
		contents[fmt.Sprintf("photos/%02d.jpg", i)] = []byte{byte(i)}
	}
	store := &fakeStore{contents: contents}
	archive := &fakeArchive{enabled: true}
	m := newTestMirror(store, archive, 100, 4)

	for i := 0; i < 50; i++ {
		if got := m.Enqueue("photos", fmt.Sprintf("%02d.jpg", i)); got != MirrorQueued {
			t.Fatalf("Enqueue %d = %v", i, got)
		}
	}
	m.Start()
	drain(t, m)

	if got := archive.putCount(); got != 50 {
		t.Fatalf("archived %d objects, want all 50 queued before shutdown", got)
	}
	if got := m.Enqueue("photos", "late.jpg"); got != MirrorClosed {
		t.Fatalf("Enqueue after Shutdown = %v, want MirrorClosed", got)
	}
}

// Shutdown is bounded by the caller's deadline; whatever is left is reported, not
// waited for, so a stuck S3 cannot hold the process past its stop timeout.
func TestMirrorShutdownGivesUpAtTheDeadline(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	release := make(chan struct{})
	archive := &fakeArchive{enabled: true}
	archive.onPut = func(string, string) { <-release }
	m := newTestMirror(store, archive, 10, 1)
	m.Start()
	m.Enqueue("photos", "cat.jpg")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := m.Shutdown(ctx)
	close(release)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want the deadline error", err)
	}
}

// The report at the deadline counts the copy still running, not only the queue:
// an upload in flight when the process stops is an upload not archived.
func TestMirrorShutdownCountsTheCopyInFlight(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	entered, release := make(chan struct{}), make(chan struct{})
	archive := &fakeArchive{enabled: true}
	archive.onPut = func(string, string) { close(entered); <-release }
	m := newTestMirror(store, archive, 10, 1)
	m.Start()
	m.Enqueue("photos", "cat.jpg")
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the copy never started")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := m.Shutdown(ctx)
	close(release)

	if err == nil || !strings.Contains(err.Error(), "0 queued and 1 in flight") {
		t.Fatalf("Shutdown = %v, want it to report 0 queued and 1 in flight", err)
	}
}

// Uploads call Enqueue from many request goroutines while Shutdown may be
// closing the queue. A send on a closed channel would panic the server.
func TestMirrorEnqueueDuringShutdownNeverPanics(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("x")}}
	archive := &fakeArchive{enabled: true}
	m := newTestMirror(store, archive, 1000, 2)
	m.Start()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				m.Enqueue("photos", "cat.jpg")
			}
		}()
	}
	drain(t, m)
	wg.Wait()
}
