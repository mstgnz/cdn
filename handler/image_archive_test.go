package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

type stubQueue struct {
	status service.MirrorStatus

	mu  sync.Mutex // batch uploads enqueue from several goroutines
	got []string
}

func (q *stubQueue) Enqueue(bucket, key string) service.MirrorStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.got = append(q.got, bucket+"/"+key)
	return q.status
}

func (q *stubQueue) enqueued() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.got...)
}

// locatingArchive answers Location only; any other call panics through the
// embedded nil interface, which keeps the test honest about what it touches.
type locatingArchive struct{ service.Archive }

func (locatingArchive) Location(bucket, object string) string {
	return "s3://cold/" + bucket + "/" + object
}

func TestQueueArchiveReportsTheStatusAndWhereTheCopyGoes(t *testing.T) {
	cases := []struct {
		status     service.MirrorStatus
		wantStatus string
		wantLink   string
	}{
		{service.MirrorQueued, "Archive Queued", "s3://cold/photos/a.jpg"},
		{service.MirrorQueueFull, "Archive Failed queue full", "s3://cold/photos/a.jpg"},
		{service.MirrorClosed, "Archive Failed shutting down", "s3://cold/photos/a.jpg"},
		{service.MirrorSkipped, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.wantStatus, func(t *testing.T) {
			q := &stubQueue{status: tc.status}
			img := image{archive: locatingArchive{}, mirror: q}

			status, link := img.queueArchive("photos", "a.jpg")

			if status != tc.wantStatus || link != tc.wantLink {
				t.Fatalf("got (%q, %q), want (%q, %q)", status, link, tc.wantStatus, tc.wantLink)
			}
			if got := q.enqueued(); len(got) != 1 || got[0] != "photos/a.jpg" {
				t.Fatalf("enqueued %v, want [photos/a.jpg]", got)
			}
		})
	}
}

// Without an archive the upload response must stay byte-identical: the e2e
// golden files record it, and consumers parse it.
func TestUploadResponseAddsArchiveLinkOnlyWhenThereIsOne(t *testing.T) {
	without := uploadResponse(map[string]any{"link": "https://cdn/photos/a.jpg"}, "")
	if _, ok := without["archiveLink"]; ok {
		t.Fatalf("archiveLink present without an archive: %v", without)
	}

	with := uploadResponse(map[string]any{"link": "https://cdn/photos/a.jpg"}, "s3://cold/photos/a.jpg")
	if with["archiveLink"] != "s3://cold/photos/a.jpg" {
		t.Fatalf("archiveLink = %v, want s3://cold/photos/a.jpg", with["archiveLink"])
	}
	if with["link"] != "https://cdn/photos/a.jpg" {
		t.Fatalf("the CDN link changed: %v", with["link"])
	}
}

// newArchivingUploadApp stores into a MinIO that accepts everything, with an
// archive on for every bucket and a mirror that queues every upload.
func newArchivingUploadApp(t *testing.T, queue *stubQueue) http.Handler {
	t.Helper()
	h := NewImage(bucketsExistMinio(t), locatingArchive{}, nil, queue, &service.ImageService{})
	return testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/upload", httpx.Handler(h.UploadImage))
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(h.BatchUpload))
	})
}

// With the archive on, the upload still answers 201 with its link, and adds
// where the queued copy goes.
func TestUploadWithTheArchiveOnReportsTheQueuedCopy(t *testing.T) {
	queue := &stubQueue{status: service.MirrorQueued}
	app := newArchivingUploadApp(t, queue)
	body, ct := multipartForm(t, map[string]string{"bucket": "photos", "path": "2024"}, "file", "contract.pdf", []byte("%PDF-1.4 unit test"))
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", ct)

	resp := serve(app, req)
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d, want 201: %s", resp.StatusCode, raw)
	}
	var out struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	object, _ := out.Data["objectName"].(string)
	if !out.Success || !strings.HasPrefix(object, "2024/") || out.Data["link"] == nil {
		t.Fatalf("not the usual upload answer: %s", raw)
	}
	if out.Data["awsUpload"] != "Archive Queued" || out.Data["awsResult"] != "Archive Queued" {
		t.Fatalf("archive status: %s", raw)
	}
	if out.Data["archiveLink"] != "s3://cold/photos/"+object {
		t.Fatalf("archiveLink = %v, want s3://cold/photos/%s", out.Data["archiveLink"], object)
	}
	if got := queue.enqueued(); len(got) != 1 || got[0] != "photos/"+object {
		t.Fatalf("enqueued %v, want [photos/%s]", got, object)
	}
}

// Each stored file of a batch carries its own archive status and link; a file
// that was refused carries neither.
func TestBatchUploadReportsTheArchiveLinkOfEachStoredFile(t *testing.T) {
	queue := &stubQueue{status: service.MirrorQueued}
	app := newArchivingUploadApp(t, queue)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("bucket", "photos")
	for name, data := range map[string]string{"contract.pdf": "%PDF-1.4 unit test", "script.exe": "unit test"} {
		fw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		_, _ = fw.Write([]byte(data))
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/batch/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp := serve(app, req)
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, raw)
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	byName := map[string]map[string]any{}
	for _, item := range out.Data {
		name, _ := item["filename"].(string)
		byName[name] = item
	}

	stored := byName["contract.pdf"]
	object, _ := stored["object_name"].(string)
	if stored["success"] != true || object == "" {
		t.Fatalf("contract.pdf was not stored: %s", raw)
	}
	if stored["archive"] != "Archive Queued" || stored["archive_link"] != "s3://cold/photos/"+object {
		t.Fatalf("contract.pdf archive fields: %v", stored)
	}

	refused := byName["script.exe"]
	if refused["success"] != false {
		t.Fatalf("script.exe was stored: %s", raw)
	}
	if _, ok := refused["archive"]; ok {
		t.Fatalf("a refused file reports an archive status: %v", refused)
	}
	if _, ok := refused["archive_link"]; ok {
		t.Fatalf("a refused file reports an archive link: %v", refused)
	}
	if got := queue.enqueued(); len(got) != 1 || got[0] != "photos/"+object {
		t.Fatalf("enqueued %v, want only [photos/%s]", got, object)
	}
}
