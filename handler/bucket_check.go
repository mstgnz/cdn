package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/minio/minio-go/v7/pkg/s3utils"

	"github.com/mstgnz/cdn/service"
)

// bucketCheckTimeout bounds one BucketExists on the request path. minio-go
// retries a failing call, so without it a stalled MinIO holds a request for
// minutes. A var only so tests can shorten it; nothing changes it at runtime.
var bucketCheckTimeout = 10 * time.Second

// errStorageUnavailable answers a bucket check MinIO did not answer. It is a
// 503 so a caller retries, where "Bucket not found" would read as final.
const errStorageUnavailable = "Storage is not answering, retry later"

// errBucketCheckFailed is the upload refusal for the same case. MinIO's error
// text stays out of it: it can quote the storage endpoint.
const errBucketCheckFailed = "bucket check failed"

// bucketChecker is the one MinIO call a handler makes before acting on a bucket.
type bucketChecker interface {
	BucketExists(ctx context.Context, bucket string) (bool, error)
}

// bucketExists asks MinIO whether bucket exists, within bucketCheckTimeout.
// (false, nil) means it does not; an error is no answer in time, or an answer
// other than yes or no (AccessDenied, for one).
func bucketExists(ctx context.Context, store bucketChecker, bucket string) (bool, error) {
	// minio-go refuses such a name before sending anything, with a plain error
	// that would otherwise read as an outage; no bucket can have that name.
	if s3utils.CheckValidBucketName(bucket) != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, bucketCheckTimeout)
	defer cancel()
	return store.BucketExists(ctx, bucket)
}

// storageUnavailable writes the 503 for a bucket check MinIO did not answer.
func storageUnavailable(w http.ResponseWriter) error {
	return service.Response(w, http.StatusServiceUnavailable, false, errStorageUnavailable, nil)
}
