package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/minio/minio-go/v7"
)

// ErrUnsafeObjectKey refuses a key with a ".." segment or no name at all. The
// archive key is "<bucket>/<object>", so such a key could reach another bucket.
var ErrUnsafeObjectKey = errors.New("unsafe object key")

// objectDeleteTimeout bounds one object's delete across both tiers: room for two
// S3 attempts at the transport's 30 s header timeout, then the MinIO remove.
const objectDeleteTimeout = 75 * time.Second

// ObjectRemover is the one MinIO call a delete needs.
type ObjectRemover interface {
	RemoveObject(ctx context.Context, bucket, object string, opts minio.RemoveObjectOptions) error
}

// ObjectDeleter removes an object from every tier that holds it. It is the only
// holder of an ArchiveEraser on the request path.
type ObjectDeleter struct {
	store   ObjectRemover
	archive ArchiveEraser
}

func NewObjectDeleter(store ObjectRemover, archive ArchiveEraser) *ObjectDeleter {
	return &ObjectDeleter{store: store, archive: archive}
}

// Delete removes the archived copy first, then the local one. If the archive
// fails, the local copy stays and keeps serving the same bytes, so a retry is
// safe; the other order would leave only the archived copy, which GET serves.
func (d *ObjectDeleter) Delete(ctx context.Context, bucket, key string) error {
	if HasUnsafeObjectKey(key) {
		return ErrUnsafeObjectKey
	}

	ctx, cancel := context.WithTimeout(ctx, objectDeleteTimeout)
	defer cancel()

	if d.archive != nil && d.archive.Enabled() {
		if err := d.archive.Remove(ctx, bucket, key); err != nil {
			return fmt.Errorf("delete archived copy: %w", err)
		}
	}

	if err := d.store.RemoveObject(ctx, bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete local copy of %q: %w", bucket+"/"+key, err)
	}
	return nil
}
