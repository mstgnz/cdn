package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// bucketsExistMinio answers every request with 200, which is all the delete
// handlers ask MinIO directly: does the bucket exist. The removal itself goes
// through the deleter.
func bucketsExistMinio(t *testing.T) *minio.Client {
	t.Helper()
	return minioAt(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

// minioAt is a MinIO client whose every request goes to answer.
func minioAt(t *testing.T, answer http.HandlerFunc) *minio.Client {
	t.Helper()
	srv := httptest.NewServer(answer)
	t.Cleanup(srv.Close)

	cl, err := minio.New(strings.TrimPrefix(srv.URL, "http://"), &minio.Options{
		Creds:  credentials.NewStaticV4("unit-test-key-id", "unit-test-secret-value", ""),
		Secure: false,
		Region: "us-east-1", // set, so no bucket-location lookup is made
	})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}
	return cl
}

type recordingRemover struct {
	mu      sync.Mutex
	removed []string
}

func (f *recordingRemover) RemoveObject(_ context.Context, bucket, object string, _ minio.RemoveObjectOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, bucket+"/"+object)
	return nil
}

func (f *recordingRemover) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.removed...)
	sort.Strings(out)
	return out
}

// failingEraser is an enabled archive whose delete fails for one key, with an
// error that names the archive bucket the way the real one does.
type failingEraser struct {
	service.ArchiveEraser // only Enabled and Remove are called by a delete
	failKey               string
}

func (failingEraser) Enabled() bool { return true }

func (f failingEraser) Remove(_ context.Context, bucket, key string) error {
	if key == f.failKey {
		return fmt.Errorf("archive remove unit-test-archive/%s/%s: AccessDenied", bucket, key)
	}
	return nil
}

func newDeleteApp(t *testing.T, remover *recordingRemover, failKey string) http.Handler {
	t.Helper()
	cl := bucketsExistMinio(t)
	deleter := service.NewObjectDeleter(remover, failingEraser{failKey: failKey})
	h := NewImage(cl, nil, deleter, nil, &service.ImageService{})
	return testRouter(func(r chi.Router) {
		r.Method(http.MethodDelete, "/batch/delete", httpx.Handler(h.BatchDelete))
		r.Method(http.MethodDelete, "/{bucket}/*", httpx.Handler(h.DeleteImage))
	})
}

func TestDeleteImageGoesThroughTheDeleterAndIgnoresAwsDelete(t *testing.T) {
	remover := &recordingRemover{}
	app := newDeleteApp(t, remover, "")

	resp := doReq(t, app, http.MethodDelete, "/photos/2024/a.jpg?aws_delete=false")

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	if got := remover.keys(); len(got) != 1 || got[0] != "photos/2024/a.jpg" {
		t.Fatalf("MinIO removed %v, want [photos/2024/a.jpg]", got)
	}
}

// The archive delete failed, so the file is kept and the client gets a generic
// message: the cause names the archive bucket and key, which stay in the log.
func TestDeleteImageKeepsTheFileAndHidesTheCauseWhenTheArchiveFails(t *testing.T) {
	remover := &recordingRemover{}
	app := newDeleteApp(t, remover, "2024/a.jpg")

	resp := doReq(t, app, http.MethodDelete, "/photos/2024/a.jpg")
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", resp.StatusCode)
	}
	if !strings.Contains(string(body), errDeleteFailed) {
		t.Fatalf("body %s, want the generic message", body)
	}
	for _, leak := range []string{"unit-test-archive", "AccessDenied"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("body leaks %q: %s", leak, body)
		}
	}
	if got := remover.keys(); len(got) != 0 {
		t.Fatalf("removed the local copy after the archive delete failed: %v", got)
	}
}

type batchDeleteItem struct {
	Filename string `json:"filename"`
	Success  bool   `json:"success"`
	Error    string `json:"error"`
}

func TestBatchDeleteReportsEachFileWithoutLeakingTheCause(t *testing.T) {
	remover := &recordingRemover{}
	app := newDeleteApp(t, remover, "fails.jpg")

	payload, _ := json.Marshal(map[string]any{
		"bucket":     "photos",
		"files":      []string{"ok.jpg", "../other-bucket/contract.pdf", "fails.jpg"},
		"aws_delete": true,
	})
	req := httptest.NewRequest(http.MethodDelete, "/batch/delete", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	resp := serve(app, req)
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, body)
	}
	var out struct {
		Data []batchDeleteItem `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	got := map[string]batchDeleteItem{}
	for _, item := range out.Data {
		got[item.Filename] = item
	}

	want := map[string]batchDeleteItem{
		"ok.jpg":                       {Filename: "ok.jpg", Success: true},
		"../other-bucket/contract.pdf": {Filename: "../other-bucket/contract.pdf", Error: "invalid object key"},
		"fails.jpg":                    {Filename: "fails.jpg", Error: errDeleteFailed},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d: %s", len(got), len(want), body)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: got %+v, want %+v", name, got[name], w)
		}
	}
	if strings.Contains(string(body), "unit-test-archive") {
		t.Fatalf("body leaks the archive bucket: %s", body)
	}
	if keys := remover.keys(); len(keys) != 1 || keys[0] != "photos/ok.jpg" {
		t.Fatalf("MinIO removed %v, want only [photos/ok.jpg]", keys)
	}
}
