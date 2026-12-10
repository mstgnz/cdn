package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/minio/minio-go/v7"
	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// captureUploadLog sends the global log to a buffer and restarts the sampler,
// so earlier tests cannot have spent this minute's burst.
func captureUploadLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previousLogger, previousSampler := zlog.Logger, uploadRefusals
	zlog.Logger = zerolog.New(&buf)
	uploadRefusals = newUploadRefusalSampler()
	t.Cleanup(func() { zlog.Logger, uploadRefusals = previousLogger, previousSampler })
	return &buf
}

func refusalEntries(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var entries []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		var e map[string]any
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("log line is not JSON: %s", sc.Bytes())
		}
		if e["event"] == eventUploadRefused {
			entries = append(entries, e)
		}
	}
	return entries
}

func newRefusalApp(t *testing.T) http.Handler {
	t.Helper()
	h := NewImage(bucketsExistMinio(t), nil, nil, nil, &service.ImageService{})
	return testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/upload", httpx.Handler(h.UploadImage))
		r.Method(http.MethodPost, "/upload-url", httpx.Handler(h.UploadWithUrl))
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(h.BatchUpload))
	})
}

// Every refusal says why in the log, so a flood of 400s can be traced to its
// cause without asking the client. The file, its name and a fetched URL stay out.
func TestUploadRefusalsAreLoggedWithTheirReasonAndNoFileData(t *testing.T) {
	const fileName, fileBytes = "private-name", "unit test file bytes"

	multipartReq := func(path string, fields map[string]string, field, name string, data []byte) *http.Request {
		body, ct := multipartForm(t, fields, field, name, data)
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", ct)
		return req
	}
	jsonReq := func(body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/upload-url", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		return req
	}

	cases := []struct {
		reason string
		req    *http.Request
	}{
		{"no_file", multipartReq("/upload", map[string]string{"bucket": "unit-test-bucket"}, "", "", nil)},
		{"no_bucket", multipartReq("/upload", nil, "file", fileName+".pdf", []byte("%PDF-"+fileBytes))},
		{"invalid_file_format", multipartReq("/upload", map[string]string{"bucket": "unit-test-bucket"}, "file", fileName+".exe", []byte(fileBytes))},
		// Neither a known signature nor UTF-8 text.
		{"invalid_file_content", multipartReq("/upload", map[string]string{"bucket": "unit-test-bucket"}, "file", fileName+".pdf", []byte{0x00, 0x9f, 0x92, 0x96, 0xc3, 0x28})},
		{"invalid_body", jsonReq("{not json")},
		{"url_refused", jsonReq(`{"bucket":"unit-test-bucket","url":"http://127.0.0.1/` + fileName + `.png?token=unit-test"}`)},
		{"no_files", multipartReq("/batch/upload", map[string]string{"bucket": "unit-test-bucket"}, "", "", nil)},
		{"no_bucket", multipartReq("/batch/upload", nil, "files", fileName+".pdf", []byte("%PDF-"+fileBytes))},
	}
	app := newRefusalApp(t)

	for _, tc := range cases {
		t.Run(tc.req.URL.Path+" "+tc.reason, func(t *testing.T) {
			buf := captureUploadLog(t)
			tc.req.Header.Set("User-Agent", "unit-test-agent")

			resp := serve(app, tc.req)

			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
			entries := refusalEntries(t, buf)
			if len(entries) != 1 {
				t.Fatalf("got %d refusal lines, want 1: %s", len(entries), buf)
			}
			e := entries[0]
			if e["reason"] != tc.reason || e["path"] != tc.req.URL.Path || e["user_agent"] != "unit-test-agent" {
				t.Fatalf("entry %v, want reason %q, path %q and the User-Agent", e, tc.reason, tc.req.URL.Path)
			}
			for _, leak := range []string{fileName, fileBytes, "token=unit-test"} {
				if strings.Contains(buf.String(), leak) {
					t.Fatalf("the log carries %q: %s", leak, buf)
				}
			}
		})
	}
}

// A MinIO transport error quotes the request URL, and a batch upload's URL holds
// the client's file name, so the log names the failure by a code only.
func TestUploadRefusalLogsAStoreFailureWithoutItsURL(t *testing.T) {
	const fileName = "private-name"
	previousRetry := minio.MaxRetry
	minio.MaxRetry = 1
	t.Cleanup(func() { minio.MaxRetry = previousRetry })

	dropsPuts := minioAt(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusOK)
			return
		}
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	})
	h := NewImage(dropsPuts, nil, nil, nil, &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(h.BatchUpload))
	})
	buf := captureUploadLog(t)
	body, ct := multipartForm(t, map[string]string{"bucket": "unit-test-bucket"}, "files", fileName+".pdf", []byte("%PDF-unit test"))
	req := httptest.NewRequest(http.MethodPost, "/batch/upload", body)
	req.Header.Set("Content-Type", ct)

	serve(app, req)

	entries := refusalEntries(t, buf)
	if len(entries) != 1 || entries[0]["reason"] != "store_failed" || entries[0]["cause"] != "transport" {
		t.Fatalf("want one store_failed line with cause transport: %s", buf)
	}
	if strings.Contains(buf.String(), fileName) {
		t.Fatalf("the log carries the file name: %s", buf)
	}
}

func TestRefusalCauseNamesTheFailureNotItsText(t *testing.T) {
	const private = "http://minio:9000/unit-test-bucket/private-name.pdf"
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"MinIO error", minio.ErrorResponse{Code: "AccessDenied", Message: private, Key: private}, "AccessDenied"},
		{"wrapped MinIO error", fmt.Errorf("put: %w", minio.ErrorResponse{Code: "XMinioStorageFull"}), "XMinioStorageFull"},
		{"dropped connection", &url.Error{Op: "Put", URL: private, Err: errors.New("Connection closed by foreign host " + private)}, "transport"},
		{"deadline", &url.Error{Op: "Put", URL: private, Err: context.DeadlineExceeded}, "timeout"},
		{"anything else", errors.New(private), "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := refusalCause(tc.err); got != tc.want {
				t.Fatalf("refusalCause = %q, want %q", got, tc.want)
			}
		})
	}
}

// A client retrying a rejected upload sends over a hundred a minute; the log
// keeps the first ten and a sample of the rest.
func TestUploadRefusalLogIsSampled(t *testing.T) {
	buf := captureUploadLog(t)
	req := httptest.NewRequest(http.MethodPost, "/upload", nil)

	for n := 0; n < 1000; n++ {
		logUploadRefusal(req, "unit-test-bucket", "no_file", nil)
	}

	if got := len(refusalEntries(t, buf)); got < 11 || got > 25 {
		t.Fatalf("1000 refusals in a minute wrote %d lines, want the 10 burst plus about 10 sampled", got)
	}
}
