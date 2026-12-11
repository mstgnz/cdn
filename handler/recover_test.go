package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/minio/minio-go/v7"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// The batch endpoints work on their own goroutines, outside the HTTP recoverer,
// where an unrecovered panic ends the process. Each test makes one file panic
// and expects that file reported as failed and the request answered.

type panickingQueue struct{}

func (panickingQueue) Enqueue(string, string) service.MirrorStatus { panic("unit test panic") }

type panickingDeleter struct{}

func (panickingDeleter) Delete(context.Context, string, string) error { panic("unit test panic") }

// panickingStore panics on the first call tiering makes for an object.
type panickingStore struct{ service.ObjectStore }

func (panickingStore) StatObject(context.Context, string, string, minio.StatObjectOptions) (minio.ObjectInfo, error) {
	panic("unit test panic")
}

// openArchive is on for every bucket; anything else it is asked panics through
// the embedded nil interface, which the recover catches too.
type openArchive struct{ service.Archive }

func (openArchive) Enabled() bool               { return true }
func (openArchive) InScope(string) bool         { return true }
func (openArchive) Location(_, _ string) string { return "" }

func decodeItems(t *testing.T, resp *http.Response) []map[string]any {
	t.Helper()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, raw)
	}
	var out struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	var items []map[string]any
	if err := json.Unmarshal(out.Data, &items); err != nil {
		var wrapped struct {
			Results []map[string]any `json:"results"`
		}
		if err := json.Unmarshal(out.Data, &wrapped); err != nil {
			t.Fatalf("decode data %s: %v", out.Data, err)
		}
		items = wrapped.Results
	}
	return items
}

func TestBatchUploadReportsAPanickingFileAsFailed(t *testing.T) {
	h := NewImage(bucketsExistMinio(t), openArchive{}, nil, panickingQueue{}, &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(h.BatchUpload))
	})
	body, ct := multipartForm(t, map[string]string{"bucket": "photos"}, "files", "contract.pdf", []byte("%PDF-1.4 unit test"))
	req := httptest.NewRequest(http.MethodPost, "/batch/upload", body)
	req.Header.Set("Content-Type", ct)

	items := decodeItems(t, serve(app, req))

	if len(items) != 1 || items[0]["filename"] != "contract.pdf" || items[0]["success"] != false || items[0]["error"] != "internal error" {
		t.Fatalf("items %v, want contract.pdf failed with internal error", items)
	}
}

func TestBatchDeleteReportsAPanickingFileAsFailed(t *testing.T) {
	h := NewImage(bucketsExistMinio(t), nil, panickingDeleter{}, nil, &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodDelete, "/batch/delete", httpx.Handler(h.BatchDelete))
	})
	req := httptest.NewRequest(http.MethodDelete, "/batch/delete", strings.NewReader(`{"bucket":"photos","files":["a.jpg"]}`))
	req.Header.Set("Content-Type", "application/json")

	items := decodeItems(t, serve(app, req))

	if len(items) != 1 || items[0]["filename"] != "a.jpg" || items[0]["success"] != false || items[0]["error"] != errDeleteFailed {
		t.Fatalf("items %v, want a.jpg failed with %q", items, errDeleteFailed)
	}
}

func TestArchiveBatchReportsAPanickingFileAsFailed(t *testing.T) {
	h := NewArchiveHandler(service.NewTiering(panickingStore{}, openArchive{}), bucketsExistMinio(t))
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/archive", httpx.Handler(h.ArchiveObjects))
	})
	req := httptest.NewRequest(http.MethodPost, "/archive", bytes.NewReader([]byte(`{"bucket":"photos","files":["a.jpg"]}`)))
	req.Header.Set("Content-Type", "application/json")

	items := decodeItems(t, serve(app, req))

	if len(items) != 1 || items[0]["file"] != "a.jpg" || items[0]["status"] != string(service.TierFailed) || items[0]["error"] != "internal error" {
		t.Fatalf("items %v, want a.jpg failed with internal error", items)
	}
}
