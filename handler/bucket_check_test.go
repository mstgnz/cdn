package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/minio/minio-go/v7"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// stalledMinio accepts every request and never answers until the test ends,
// the way a hung MinIO behaves.
func stalledMinio(t *testing.T) *minio.Client {
	t.Helper()
	release := make(chan struct{})
	cl := minioAt(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	// Registered after minioAt's server close, so it runs first and frees the handlers.
	t.Cleanup(func() { close(release) })
	return cl
}

// missingBucketMinio answers every request with a bare 404, which is how MinIO
// answers HEAD on a bucket that does not exist.
func missingBucketMinio(t *testing.T) *minio.Client {
	t.Helper()
	return minioAt(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
}

func shortBucketCheck(t *testing.T) {
	t.Helper()
	previous := bucketCheckTimeout
	bucketCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { bucketCheckTimeout = previous })
}

// answerWithin serves req and fails the test if no answer comes in time.
func answerWithin(t *testing.T, h http.Handler, req *http.Request) *http.Response {
	t.Helper()
	done := make(chan *http.Response, 1)
	go func() { done <- serve(h, req) }()
	select {
	case resp := <-done:
		return resp
	case <-time.After(3 * time.Second):
		t.Fatalf("%s %s: no answer within 3s, the bucket check is not bounded", req.Method, req.URL.Path)
		return nil
	}
}

// scopedArchive is an enabled archive covering every bucket. The archive
// handler asks it nothing else before a file reaches the tiering.
type scopedArchive struct {
	service.Archive
}

func (scopedArchive) Enabled() bool         { return true }
func (scopedArchive) InScope(_ string) bool { return true }

// bucketCheckApp mounts every handler that checks a bucket on the request path.
func bucketCheckApp(t *testing.T, cl *minio.Client) http.Handler {
	t.Helper()
	img := NewImage(cl, nil, service.NewObjectDeleter(&recordingRemover{}, nil), nil, &service.ImageService{})
	arch := NewArchiveHandler(service.NewTiering(nil, scopedArchive{}), cl)
	return testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/upload", httpx.Handler(img.UploadImage))
		r.Method(http.MethodPost, "/upload-url", httpx.Handler(img.UploadWithUrl))
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(img.BatchUpload))
		r.Method(http.MethodDelete, "/batch/delete", httpx.Handler(img.BatchDelete))
		r.Method(http.MethodPost, "/archive", httpx.Handler(arch.ArchiveObjects))
		r.Method(http.MethodDelete, "/{bucket}/*", httpx.Handler(img.DeleteImage))
		r.Method(http.MethodGet, "/{bucket}/*", httpx.Handler(img.GetImage))
	})
}

type bucketCheckCase struct {
	name string
	req  func(t *testing.T) *http.Request
}

func jsonRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func multipartRequest(t *testing.T, target, field string) *http.Request {
	t.Helper()
	body, ct := multipartForm(t, map[string]string{"bucket": "unit-test-bucket"}, field, "a.pdf", []byte("%PDF-unit test"))
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", ct)
	return req
}

// Every request-path bucket check: a new one belongs in this list.
var bucketCheckRoutes = []bucketCheckCase{
	{"get", func(*testing.T) *http.Request {
		return httptest.NewRequest(http.MethodGet, "/unit-test-bucket/a.png", nil)
	}},
	{"upload", func(t *testing.T) *http.Request { return multipartRequest(t, "/upload", "file") }},
	{"upload-url", func(*testing.T) *http.Request {
		return jsonRequest(http.MethodPost, "/upload-url", `{"bucket":"unit-test-bucket","url":"https://example.com/a.png"}`)
	}},
	{"batch upload", func(t *testing.T) *http.Request { return multipartRequest(t, "/batch/upload", "files") }},
	{"delete", func(*testing.T) *http.Request {
		return httptest.NewRequest(http.MethodDelete, "/unit-test-bucket/a.png", nil)
	}},
	{"batch delete", func(*testing.T) *http.Request {
		return jsonRequest(http.MethodDelete, "/batch/delete", `{"bucket":"unit-test-bucket","files":["a.png"]}`)
	}},
	{"archive", func(*testing.T) *http.Request {
		return jsonRequest(http.MethodPost, "/archive", `{"bucket":"unit-test-bucket","files":["a.png"]}`)
	}},
}

// A hung MinIO must not hold a request: each check gives up after
// bucketCheckTimeout, and no route answers an outage as a missing bucket.
func TestBucketChecksAreBoundedAndNeverCallAnOutageMissing(t *testing.T) {
	want := map[string]struct {
		status  int
		message string
	}{
		"get":          {http.StatusOK, ""}, // the placeholder, as for any unreadable object
		"upload":       {http.StatusBadRequest, "bucket check failed"},
		"upload-url":   {http.StatusBadRequest, "bucket check failed"},
		"batch upload": {http.StatusBadRequest, "bucket check failed"},
		"delete":       {http.StatusServiceUnavailable, errStorageUnavailable},
		"batch delete": {http.StatusServiceUnavailable, errStorageUnavailable},
		"archive":      {http.StatusServiceUnavailable, errStorageUnavailable},
	}
	if len(want) != len(bucketCheckRoutes) {
		t.Fatalf("%d expectations for %d routes", len(want), len(bucketCheckRoutes))
	}

	// The placeholder path is relative to the service's working directory, and
	// httpx caches a failed load for the life of the test binary.
	t.Chdir("..")
	shortBucketCheck(t)
	app := bucketCheckApp(t, stalledMinio(t))

	for _, rc := range bucketCheckRoutes {
		t.Run(rc.name, func(t *testing.T) {
			resp := answerWithin(t, app, rc.req(t))
			w := want[rc.name]
			if resp.StatusCode != w.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, w.status)
			}
			if w.message == "" {
				if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
					t.Fatalf("content type %q, want the png placeholder", ct)
				}
				// Cached, the placeholder would stand in for a real file for days.
				if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
					t.Fatalf("Cache-Control %q, want no-store for an unanswered check", cc)
				}
				return
			}
			if got := decodeBody(t, resp).Message; got != w.message {
				t.Fatalf("message %q, want %q", got, w.message)
			}
		})
	}
}

// A bucket MinIO says does not exist keeps its final 400 on the routes that
// write or remove, and the archive endpoint now gives the same answer.
func TestMissingBucketIsStillAFinalAnswer(t *testing.T) {
	want := map[string]string{
		"delete":       "Bucket Not Found On Minio!",
		"batch delete": "Bucket not found",
		"archive":      "Bucket not found",
	}
	app := bucketCheckApp(t, missingBucketMinio(t))

	for _, rc := range bucketCheckRoutes {
		message, ok := want[rc.name]
		if !ok {
			continue
		}
		t.Run(rc.name, func(t *testing.T) {
			resp := answerWithin(t, app, rc.req(t))
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
			if got := decodeBody(t, resp).Message; got != message {
				t.Fatalf("message %q, want %q", got, message)
			}
		})
	}
}

// minio-go refuses a malformed bucket name itself; that is not an outage, so a
// delete answers it as a missing bucket rather than "retry later".
func TestMalformedBucketNameIsMissingNotUnavailable(t *testing.T) {
	app := bucketCheckApp(t, bucketsExistMinio(t))

	resp := answerWithin(t, app, httptest.NewRequest(http.MethodDelete, "/AB/a.png", nil))

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
}

// The upload refusal names the failure without MinIO's error text, which can
// quote the storage endpoint.
func TestUploadBucketCheckRefusalDoesNotQuoteTheError(t *testing.T) {
	shortBucketCheck(t)
	app := bucketCheckApp(t, stalledMinio(t))

	resp := answerWithin(t, app, multipartRequest(t, "/upload", "file"))
	body, _ := io.ReadAll(resp.Body)

	for _, leak := range []string{"127.0.0.1", "deadline", "context"} {
		if bytes.Contains(body, []byte(leak)) {
			t.Fatalf("body quotes the error (%q): %s", leak, body)
		}
	}
}

type archiveItem struct {
	File   string `json:"file"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

// A reference that can never name an object is invalid, not failed: a caller
// retries failed, and retrying these would never end.
func TestArchiveAnswersInvalidForReferencesThatCanNeverWork(t *testing.T) {
	t.Setenv("APP_URL", "https://cdn.example.com")
	app := bucketCheckApp(t, bucketsExistMinio(t))

	files := []string{
		"   ",
		"https://evil.example.net/unit-test-bucket/a.jpg",
		"https://cdn.example.com/other-bucket/a.jpg",
		"https://cdn.example.com/unit-test-bucket/",
		"../other-bucket/a.jpg",
		strings.Repeat("k", 1025),
	}
	payload, _ := json.Marshal(map[string]any{"bucket": "unit-test-bucket", "files": files})
	resp := answerWithin(t, app, jsonRequest(http.MethodPost, "/archive", string(payload)))
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, body)
	}
	var out struct {
		Data struct {
			Results []archiveItem  `json:"results"`
			Summary map[string]any `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if len(out.Data.Results) != len(files) {
		t.Fatalf("got %d results, want %d: %s", len(out.Data.Results), len(files), body)
	}
	for i, item := range out.Data.Results {
		if item.Status != string(service.TierInvalid) || item.Error == "" {
			t.Errorf("file %d (%.40q): status %q error %q, want invalid with a reason", i, files[i], item.Status, item.Error)
		}
	}
	if out.Data.Summary["invalid"] != float64(len(files)) || out.Data.Summary["failed"] != float64(0) {
		t.Fatalf("summary %v, want invalid %d and failed 0", out.Data.Summary, len(files))
	}
}
