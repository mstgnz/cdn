package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/rs/zerolog"

	"github.com/mstgnz/cdn/pkg/observability"
)

// MirrorStatus says what Enqueue did with an upload.
type MirrorStatus int

const (
	// MirrorSkipped: the archive is off or the bucket is out of scope.
	MirrorSkipped MirrorStatus = iota
	// MirrorQueued: a worker will copy the object to the archive.
	MirrorQueued
	// MirrorQueueFull: the upload stands; the object stays in MinIO only until a
	// backfill copies it.
	MirrorQueueFull
	// MirrorClosed: the process is shutting down; same consequence as a full queue.
	MirrorClosed
)

// mirrorJobTimeout bounds one copy. Uploads are capped at 100 MB by nginx, so
// this is minutes of headroom on a slow uplink, not a tuning knob.
const mirrorJobTimeout = 10 * time.Minute

// MirrorSource is the slice of MinIO the mirror reads back from.
type MirrorSource interface {
	StatObject(ctx context.Context, bucket, object string, opts minio.StatObjectOptions) (minio.ObjectInfo, error)
	OpenObject(ctx context.Context, bucket, object string) (io.ReadCloser, error)
}

type mirrorJob struct{ bucket, key string }

// ArchiveMirror copies uploads to the archive off the request path. A job holds
// only the object's name: the worker reads the bytes back from MinIO, so nothing
// waits in memory. The queue lives in this process, so a crash loses what is
// queued; the object is safe in MinIO and a `backfill -since` run copies it.
//
// It holds an Archive, which cannot delete: a missing source after the copy
// looks the same for a DELETE and for a verified eviction, and undoing the copy
// on an eviction would destroy the only one left.
type ArchiveMirror struct {
	source  MirrorSource
	archive Archive
	workers int
	logger  zerolog.Logger

	// mu guards closed and the close of jobs: Enqueue sends under the read lock
	// and Shutdown closes under the write lock, so no send can hit a closed channel.
	mu     sync.RWMutex
	closed bool
	jobs   chan mirrorJob

	startOnce sync.Once
	wg        sync.WaitGroup
	inFlight  atomic.Int64 // copies started and not finished, for the Shutdown report
}

// NewArchiveMirror builds a mirror; Start launches its workers.
func NewArchiveMirror(source MirrorSource, archive Archive, queueSize, workers int) *ArchiveMirror {
	if queueSize < 1 {
		queueSize = 1
	}
	if workers < 1 {
		workers = 1
	}
	return &ArchiveMirror{
		source:  source,
		archive: archive,
		workers: workers,
		logger:  observability.Logger(),
		jobs:    make(chan mirrorJob, queueSize),
	}
}

// Start launches the workers once; later calls do nothing.
func (m *ArchiveMirror) Start() {
	m.startOnce.Do(func() {
		for i := 0; i < m.workers; i++ {
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				for job := range m.jobs {
					m.copy(job)
				}
			}()
		}
	})
}

// Enqueue never blocks: an upload must not wait for the archive.
func (m *ArchiveMirror) Enqueue(bucket, key string) MirrorStatus {
	if m.archive == nil || !m.archive.InScope(bucket) {
		return MirrorSkipped
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return MirrorClosed
	}
	select {
	case m.jobs <- mirrorJob{bucket: bucket, key: key}:
		return MirrorQueued
	default:
		m.logger.Warn().Str("bucket", bucket).Str("key", key).
			Msg("archive mirror queue full; the object stays in MinIO only until the next backfill")
		return MirrorQueueFull
	}
}

// Shutdown stops accepting work and waits for the queued copies until ctx ends.
// Workers that were never started are started, so queued jobs still run.
func (m *ArchiveMirror) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.jobs)
	}
	m.mu.Unlock()
	m.Start()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("archive mirror stopped with uploads not copied, %d queued and %d in flight: %w",
			len(m.jobs), m.inFlight.Load(), ctx.Err())
	}
}

func (m *ArchiveMirror) copy(job mirrorJob) {
	// First defer, so it runs last and catches a panic anywhere below; the
	// worker then takes the next job.
	defer observability.RecoverGoroutine("archive mirror")

	m.inFlight.Add(1)
	defer m.inFlight.Add(-1)

	ctx, cancel := context.WithTimeout(context.Background(), mirrorJobTimeout)
	defer cancel()
	log := m.logger.With().Str("bucket", job.bucket).Str("key", job.key).Logger()

	// Deleted before its turn came: nothing to copy.
	if _, err := m.source.StatObject(ctx, job.bucket, job.key, minio.StatObjectOptions{}); err != nil {
		if !IsNoSuchKey(err) {
			log.Error().Err(err).Msg("archive mirror: cannot read the stored object; the next backfill copies it")
		}
		return
	}

	body, err := m.source.OpenObject(ctx, job.bucket, job.key)
	if err != nil {
		log.Error().Err(err).Msg("archive mirror: cannot open the stored object; the next backfill copies it")
		return
	}
	putErr := m.archive.Put(ctx, job.bucket, job.key, body)
	if closeErr := body.Close(); closeErr != nil {
		log.Warn().Err(closeErr).Msg("archive mirror: closing the stored object failed")
	}
	if putErr != nil {
		log.Error().Err(putErr).Msg("archive mirror: copy failed; the next backfill copies it")
		return
	}

	// Gone from MinIO during the copy: a DELETE (its archive remove ran before
	// this copy landed) or an eviction. The copy stays; an operator removes it if
	// it was a delete, or GET keeps serving the deleted file.
	if _, err := m.source.StatObject(ctx, job.bucket, job.key, minio.StatObjectOptions{}); IsNoSuchKey(err) {
		log.Warn().Str("archived_copy", m.archive.Location(job.bucket, job.key)).
			Msg("archive mirror: the object left MinIO during its copy; if it was deleted, remove the archived copy by hand")
	}
}

// IsNoSuchKey is true only for a definite "object does not exist" from MinIO,
// never for an error that leaves the question open.
func IsNoSuchKey(err error) bool {
	var resp minio.ErrorResponse
	return errors.As(err, &resp) && resp.Code == "NoSuchKey"
}
