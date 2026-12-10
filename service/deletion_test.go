package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

// The bug this type exists for: with the archive on, a delete that removed only
// the local copy left the archived one, and the read fallback kept serving it.
func TestDeleteRemovesTheLocalAndTheArchivedCopy(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	archive := &fakeArchive{
		enabled: true,
		sizes:   map[string]int64{"photos/cat.jpg": 11},
		bodies:  map[string][]byte{"photos/cat.jpg": []byte("image bytes")},
	}

	if err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", "cat.jpg"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if got := store.removedKeys(); len(got) != 1 || got[0] != "photos/cat.jpg" {
		t.Fatalf("local copy: removed %v, want [photos/cat.jpg]", got)
	}
	if _, _, err := archive.Open(context.Background(), "photos", "cat.jpg"); !errors.Is(err, ErrArchiveNotFound) {
		t.Fatalf("the archived copy is still readable after a delete: %v", err)
	}
}

// If the archive cannot delete, the local copy must stay. The reverse would leave
// only the archived copy, which is exactly the state that keeps a deleted file
// on the web.
func TestDeleteKeepsTheLocalCopyWhenTheArchiveDeleteFails(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	denied := errors.New("AccessDenied")
	archive := &fakeArchive{enabled: true, removeErr: denied}

	err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", "cat.jpg")

	if !errors.Is(err, denied) {
		t.Fatalf("want the archive error, got %v", err)
	}
	if got := store.removedKeys(); len(got) != 0 {
		t.Fatalf("removed the local copy although the archive copy is still there: %v", got)
	}
}

type deadlineArchive struct {
	*fakeArchive
	hadDeadline bool
}

func (d *deadlineArchive) Remove(ctx context.Context, bucket, key string) error {
	_, d.hadDeadline = ctx.Deadline()
	return d.fakeArchive.Remove(ctx, bucket, key)
}

type deadlineRemover struct{ hadDeadline bool }

func (d *deadlineRemover) RemoveObject(ctx context.Context, _, _ string, _ minio.RemoveObjectOptions) error {
	_, d.hadDeadline = ctx.Deadline()
	return nil
}

// Handlers pass a context with no deadline. Each delete must bound itself, or a
// hung S3 or MinIO call holds the request and its batch slot forever.
func TestDeleteBoundsBothTiersWithADeadline(t *testing.T) {
	archive := &deadlineArchive{fakeArchive: &fakeArchive{enabled: true}}
	store := &deadlineRemover{}

	if err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", "cat.jpg"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !archive.hadDeadline || !store.hadDeadline {
		t.Fatalf("deadline on archive delete=%v, local delete=%v; want both", archive.hadDeadline, store.hadDeadline)
	}
}

// A MinIO-only deployment deletes exactly as before.
func TestDeleteWithTheArchiveOffRemovesOnlyTheLocalCopy(t *testing.T) {
	store := &fakeStore{}
	archive := &fakeArchive{enabled: false}

	if err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", "cat.jpg"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := store.removedKeys(); len(got) != 1 {
		t.Fatalf("local copy not removed: %v", got)
	}
	if len(archive.removed) != 0 {
		t.Fatalf("called a disabled archive: %v", archive.removed)
	}
}

// A bucket dropped from ARCHIVE_ONLY_BUCKETS can still hold archived copies from
// before, so the scope must not decide whether the archive is asked to delete.
func TestDeleteReachesTheArchiveForAnOutOfScopeBucket(t *testing.T) {
	store := &fakeStore{}
	archive := &fakeArchive{enabled: true, scope: map[string]struct{}{"photos": {}}}

	if err := NewObjectDeleter(store, archive).Delete(context.Background(), "videos", "clip.mp4"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(archive.removed) != 1 || archive.removed[0] != "videos/clip.mp4" {
		t.Fatalf("archive removed %v, want [videos/clip.mp4]", archive.removed)
	}
}

// The archive key is "<bucket>/<object>", so a ".." segment could reach another
// bucket's archived files. Nothing may be touched for such a key, in either tier.
func TestDeleteRefusesAnUnsafeKeyBeforeTouchingAnyTier(t *testing.T) {
	for _, key := range []string{"../other-bucket/contract.pdf", "a/../../other-bucket/x.pdf", "", "  "} {
		t.Run(key, func(t *testing.T) {
			store := &fakeStore{}
			archive := &fakeArchive{enabled: true}

			err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", key)

			if !errors.Is(err, ErrUnsafeObjectKey) {
				t.Fatalf("want ErrUnsafeObjectKey, got %v", err)
			}
			if len(archive.removed) != 0 || len(store.removedKeys()) != 0 {
				t.Fatalf("touched storage for an unsafe key: archive %v, local %v", archive.removed, store.removedKeys())
			}
		})
	}
}

// A local failure after the archive delete is reported, so the caller retries;
// the retry converges because deleting a missing archive key succeeds.
func TestDeleteReportsALocalFailureAfterTheArchiveDelete(t *testing.T) {
	broken := errors.New("disk error")
	store := &fakeStore{removeErr: broken}
	archive := &fakeArchive{enabled: true}

	err := NewObjectDeleter(store, archive).Delete(context.Background(), "photos", "cat.jpg")

	if !errors.Is(err, broken) {
		t.Fatalf("want the local error, got %v", err)
	}
	if len(archive.removed) != 1 {
		t.Fatalf("archive copy should have gone first: %v", archive.removed)
	}
}

// Retention and tiering hold a plain Archive, so they cannot delete from it.
// These pin that guarantee against a refactor that passes them the eraser and
// reaches for Remove through a type assertion. Each first proves it evicted,
// or it proves nothing.
func TestRetentionNeverRemovesFromTheArchive(t *testing.T) {
	old := time.Now().Add(-400 * 24 * time.Hour)
	store := &fakeStore{
		buckets: []string{"photos"},
		objects: map[string][]minio.ObjectInfo{"photos": {{Key: "old.jpg", Size: 3, LastModified: old}}},
	}
	archive := &fakeArchive{enabled: true, sizes: map[string]int64{"photos/old.jpg": 3}}

	if _, err := newTestRetention(t, store, archive, 365, false).RunOnce(context.Background(), time.Now()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := store.removedKeys(); len(got) != 1 || got[0] != "photos/old.jpg" {
		t.Fatalf("retention evicted %v, want [photos/old.jpg]", got)
	}
	if got := archive.removedKeys(); len(got) != 0 {
		t.Fatalf("retention removed archived copies: %v", got)
	}
}

func TestTieringNeverRemovesFromTheArchive(t *testing.T) {
	store := &fakeStore{contents: map[string][]byte{"photos/cat.jpg": []byte("image bytes")}}
	archive := &fakeArchive{enabled: true}

	res := NewTiering(store, archive).ArchiveObject(context.Background(), "photos", "cat.jpg", true)

	if res.Outcome != TierArchived {
		t.Fatalf("outcome %s (%v), want %s", res.Outcome, res.Err, TierArchived)
	}
	if got := store.removedKeys(); len(got) != 1 || got[0] != "photos/cat.jpg" {
		t.Fatalf("tiering evicted %v, want [photos/cat.jpg]", got)
	}
	if got := archive.removedKeys(); len(got) != 0 {
		t.Fatalf("tiering removed archived copies: %v", got)
	}
}
