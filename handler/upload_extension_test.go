package handler

import (
	"bytes"
	"encoding/json"
	stdimage "image"
	_ "image/jpeg" // registers the decoder stdimage.DecodeConfig needs
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/service"
)

// e2eFixture reads the image make e2e uploads, so both suites send the same bytes.
func e2eFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "scripts", "e2e-fixtures", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return data
}

// .jfif is JPEG under the name Windows saves it with and .tif the short name of
// .tiff: both upload as images, and ImageMagick still checks their bytes.
func TestUploadAcceptsJfifAndTifAsImages(t *testing.T) {
	jpg, tif := e2eFixture(t, "photo.jpg"), e2eFixture(t, "photo.tiff")
	img := newTestImage(bucketsExistMinio(t), &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/upload", httpx.Handler(img.UploadImage))
	})

	cases := []struct {
		name, file string
		data       []byte
		wantStatus int
		wantCode   string
	}{
		{"jfif holding a jpeg", "photo.jfif", jpg, http.StatusCreated, ""},
		{"upper-case JFIF", "PHOTO.JFIF", jpg, http.StatusCreated, ""},
		{"tif holding a tiff", "scan.tif", tif, http.StatusCreated, ""},
		{"jfif holding an html page", "page.jfif", []byte("<html><body>gone</body></html>"), http.StatusBadRequest, "INVALID_IMAGE_CONTENT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := multipartForm(t, map[string]string{"bucket": "bucket-a"}, "file", tc.file, tc.data)
			req := httptest.NewRequest(http.MethodPost, "/upload", body)
			req.Header.Set("Content-Type", ct)

			resp := serve(app, req)
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.wantStatus, raw)
			}
			if tc.wantStatus == http.StatusCreated {
				// Width and Height come from the ImageMagick decode, so the upload
				// went down the image path rather than past it.
				if width, height := resp.Header.Get("Width"), resp.Header.Get("Height"); width != "120" || height != "80" {
					t.Fatalf("Width %q Height %q, want 120 and 80", width, height)
				}
				return
			}
			var out struct {
				Data struct {
					Code string `json:"code"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
			if out.Data.Code != tc.wantCode {
				t.Fatalf("code %q, want %q: %s", out.Data.Code, tc.wantCode, raw)
			}
		})
	}
}

// /batch/upload runs the same gates per file: .jfif and .tif are stored, and
// markup named .jfif is refused by the ImageMagick decode.
func TestBatchUploadAcceptsJfifAndTifAsImages(t *testing.T) {
	img := newTestImage(bucketsExistMinio(t), &service.ImageService{})
	app := testRouter(func(r chi.Router) {
		r.Method(http.MethodPost, "/batch/upload", httpx.Handler(img.BatchUpload))
	})

	files := []struct {
		name string
		data []byte
	}{
		{"photo.jfif", e2eFixture(t, "photo.jpg")},
		{"scan.tif", e2eFixture(t, "photo.tiff")},
		{"page.jfif", []byte("<html><body>gone</body></html>")},
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("bucket", "bucket-a"); err != nil {
		t.Fatalf("write field: %v", err)
	}
	for _, f := range files {
		fw, err := mw.CreateFormFile("files", f.name)
		if err != nil {
			t.Fatalf("form file %s: %v", f.name, err)
		}
		if _, err := fw.Write(f.data); err != nil {
			t.Fatalf("write %s: %v", f.name, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close form: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/batch/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp := serve(app, req)
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, raw)
	}
	var out struct {
		Data []struct {
			Filename string `json:"filename"`
			Success  bool   `json:"success"`
			Error    string `json:"error"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	type outcome struct {
		success bool
		err     string
	}
	want := map[string]outcome{
		"photo.jfif": {true, ""},
		"scan.tif":   {true, ""},
		"page.jfif":  {false, "invalid image content"},
	}
	if len(out.Data) != len(want) {
		t.Fatalf("%d results, want %d: %s", len(out.Data), len(want), raw)
	}
	for _, item := range out.Data {
		w, ok := want[item.Filename]
		if !ok {
			t.Fatalf("unexpected result for %q: %s", item.Filename, raw)
		}
		if got := (outcome{item.Success, item.Error}); got != w {
			t.Errorf("%s: success %v error %q, want success %v error %q", item.Filename, got.success, got.err, w.success, w.err)
		}
	}
}

// /resize resizes a .jfif like a .jpg. Before 1.14.1 IsImageFile did not know
// the extension, so the file came back unchanged.
func TestResizeResizesJfif(t *testing.T) {
	body, ct := multipartForm(t, map[string]string{"width": "30"}, "file", "photo.jfif", e2eFixture(t, "photo.jpg"))
	req := httptest.NewRequest(http.MethodPost, "/resize", body)
	req.Header.Set("Content-Type", ct)

	resp := serve(newImageApp(), req)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.StatusCode, got)
	}
	cfg, format, err := stdimage.DecodeConfig(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("response did not decode as an image: %v", err)
	}
	// The fixture is 120x80, so width 30 keeps the ratio at 30x20.
	if format != "jpeg" || cfg.Width != 30 || cfg.Height != 20 {
		t.Fatalf("got %s %dx%d, want jpeg 30x20", format, cfg.Width, cfg.Height)
	}
}
