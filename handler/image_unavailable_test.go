package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-chi/chi/v5"
	"github.com/minio/minio-go/v7"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// objectAnswerMinio has every bucket and answers every object request with
// status: 404 is MinIO's definite "no such key", 500 leaves the question open.
func objectAnswerMinio(t *testing.T, status int) *minio.Client {
	t.Helper()
	previousRetry := minio.MaxRetry
	minio.MaxRetry = 1
	t.Cleanup(func() { minio.MaxRetry = previousRetry })
	return minioAt(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Count(strings.Trim(r.URL.Path, "/"), "/") == 0 {
			w.WriteHeader(http.StatusOK) // the bucket check
			return
		}
		w.WriteHeader(status)
	})
}

// openingArchive is an enabled archive whose Open answers with err, or else
// with body and size.
type openingArchive struct {
	service.Archive
	err  error
	body io.Reader
	size int64
}

func (openingArchive) Enabled() bool { return true }

func (a openingArchive) Open(context.Context, string, string) (io.ReadCloser, int64, error) {
	if a.err != nil {
		return nil, 0, a.err
	}
	return io.NopCloser(a.body), a.size, nil
}

// A body that fails on its first read: the connection dropped as the read began.
func brokenBody() io.Reader { return iotest.ErrReader(errors.New("unit test: connection reset")) }

// Every GetImage exit that sends a placeholder, with the Cache-Control it must
// carry. A new exit belongs in this table.
func TestGetImagePlaceholderExits(t *testing.T) {
	t.Chdir("..")
	shortBucketCheck(t)

	cases := []struct {
		name        string
		minio       func(t *testing.T) *minio.Client
		archive     service.Archive
		target      string
		wantNoStore bool
	}{
		{"unsafe key", bucketsExistMinio, nil, "/unit-test-bucket/a/../b.png", false},
		{"bucket check unanswered", stalledMinio, nil, "/unit-test-bucket/a.png", true},
		{"bucket missing", missingBucketMinio, nil, "/unit-test-bucket/a.png", false},
		{"object missing in both tiers", func(t *testing.T) *minio.Client { return objectAnswerMinio(t, http.StatusNotFound) },
			openingArchive{err: service.ErrArchiveNotFound}, "/unit-test-bucket/a.png", false},
		{"object unanswered", func(t *testing.T) *minio.Client { return objectAnswerMinio(t, http.StatusInternalServerError) },
			nil, "/unit-test-bucket/a.png", true},
		{"read fails on the direct path", func(t *testing.T) *minio.Client { return objectAnswerMinio(t, http.StatusNotFound) },
			openingArchive{body: brokenBody(), size: 1000}, "/unit-test-bucket/a.png", true},
		{"read fails on the resize path", func(t *testing.T) *minio.Client { return objectAnswerMinio(t, http.StatusNotFound) },
			openingArchive{body: brokenBody(), size: 1000}, "/unit-test-bucket/a.png?width=10", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewImage(tc.minio(t), tc.archive, nil, nil, &service.ImageService{})
			app := testRouter(func(r chi.Router) {
				r.Method(http.MethodGet, "/{bucket}/*", httpx.Handler(h.GetImage))
			})

			resp := answerWithin(t, app, httptest.NewRequest(http.MethodGet, tc.target, nil))

			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("got %d %q, want the png placeholder", resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			if noStore := resp.Header.Get("Cache-Control") == "no-store"; noStore != tc.wantNoStore {
				t.Fatalf("Cache-Control %q, want no-store %v", resp.Header.Get("Cache-Control"), tc.wantNoStore)
			}
		})
	}
}

// MinIO not answering must not hide a file the archive holds: it is served from
// there, and like any real file it may be cached.
func TestGetImageServesTheArchiveWhenMinioDoesNotAnswer(t *testing.T) {
	const content = "%PDF-1.4 unit test archived bytes"
	archive := openingArchive{body: strings.NewReader(content), size: int64(len(content))}
	h := NewImage(objectAnswerMinio(t, http.StatusInternalServerError), archive, nil, nil, &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodGet, "/{bucket}/*", httpx.Handler(h.GetImage))
	})

	resp := answerWithin(t, app, httptest.NewRequest(http.MethodGet, "/unit-test-bucket/a.pdf", nil))
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK || string(body) != content {
		t.Fatalf("got %d with %q, want 200 with the archived bytes", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc == "no-store" {
		t.Fatalf("a real file was marked no-store")
	}
}

// A placeholder for a definite "no such object" may be cached like any answer.
// One for a tier that did not answer must not be: cached, it would stand in for
// a real file for the whole cache lifetime (7 days in nginx, 30 in browsers).
func TestGetImageCachesThePlaceholderOnlyForADefiniteMiss(t *testing.T) {
	t.Chdir("..") // the placeholder path is relative to the service's directory

	cases := []struct {
		name        string
		minioStatus int
		archive     service.Archive
		wantNoStore bool
	}{
		{"MinIO says no such key, no archive", http.StatusNotFound, nil, false},
		{"MinIO says no such key, archive says not found", http.StatusNotFound, openingArchive{err: service.ErrArchiveNotFound}, false},
		{"MinIO errors, no archive", http.StatusInternalServerError, nil, true},
		{"MinIO errors, archive says not found", http.StatusInternalServerError, openingArchive{err: service.ErrArchiveNotFound}, true},
		{"MinIO says no such key, archive errors", http.StatusNotFound, openingArchive{err: errors.New("archive open: timeout")}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewImage(objectAnswerMinio(t, tc.minioStatus), tc.archive, nil, nil, &service.ImageService{})
			app := testRouter(func(r chi.Router) {
				r.Method(http.MethodGet, "/{bucket}/*", httpx.Handler(h.GetImage))
			})

			resp := answerWithin(t, app, httptest.NewRequest(http.MethodGet, "/unit-test-bucket/a.png", nil))

			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("got %d %q, want the png placeholder", resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			noStore := resp.Header.Get("Cache-Control") == "no-store"
			if noStore != tc.wantNoStore {
				t.Fatalf("Cache-Control %q, want no-store %v", resp.Header.Get("Cache-Control"), tc.wantNoStore)
			}
		})
	}
}
