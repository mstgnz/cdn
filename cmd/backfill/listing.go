package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/minio/minio-go/v7"
)

// minio-go does not retry a listing whose response headers time out (60s): it
// reports the error and ends the listing, however much of the bucket is left.
const (
	listRetries      = 10 // in a row, without one new key
	listBackoffFirst = 5 * time.Second
	listBackoffMax   = time.Minute
)

// errListEnded is a listing the caller ended, as opposed to one that broke.
var errListEnded = errors.New("listing ended by the caller")

// listBackoff is the pause before the next try, after n failed ones in a row.
func listBackoff(n int) time.Duration {
	d := listBackoffFirst
	for ; n > 0 && d < listBackoffMax; n-- {
		d *= 2
	}
	return min(d, listBackoffMax)
}

// list passes every object after startAfter to visit, in listing order, until
// visit returns false (errListEnded) or the listing breaks. last is the last key
// listed, the point another listing continues from without a gap.
func (b *runner) list(ctx context.Context, bucket, startAfter string, visit func(minio.ObjectInfo) bool) (last string, err error) {
	listCtx, end := context.WithCancel(ctx)
	objects := b.store.ListObjects(listCtx, bucket, minio.ListObjectsOptions{Recursive: true, StartAfter: startAfter})
	defer func() {
		// After an early end the lister still sends its cancellation error before
		// closing the channel; reading it lets that goroutine end.
		end()
		for range objects {
		}
	}()

	last = startAfter
	for obj := range objects {
		if obj.Err != nil {
			return last, obj.Err
		}
		if !visit(obj) {
			return last, errListEnded
		}
		last = obj.Key
	}
	return last, nil
}

// listAll is list over a whole bucket: a broken listing continues after its last
// key, and gives up after listRetries failures in a row without a new one. It
// reports whether the listing reached the end of the bucket.
func (b *runner) listAll(ctx context.Context, bucket, startAfter string, mark *progressMark, visit func(minio.ObjectInfo) bool) bool {
	failures := 0
	for {
		last, err := b.list(ctx, bucket, startAfter, visit)
		if err == nil {
			return true
		}
		if errors.Is(err, errListEnded) || stopped(b.stop) || ctx.Err() != nil {
			return false
		}

		if last != startAfter {
			startAfter, failures = last, 0
		}
		if failures == listRetries {
			b.stats.failed.Add(1)
			fmt.Fprintf(os.Stderr, "FAILED listing %s after %q: %v\n", bucket, last, err)
			mark.stall()
			return false
		}

		pause := listBackoff(failures)
		failures++
		fmt.Fprintf(os.Stderr, "listing %s broke after %q, retry %d of %d in %s: %v\n", bucket, last, failures, listRetries, pause, err)
		select {
		case <-time.After(pause):
		case <-b.stop:
			return false
		case <-ctx.Done():
			return false
		}
	}
}
