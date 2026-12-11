// Package handler /*
/*
## License
This project is licensed under the APACHE Licence. Refer to https://github.com/mstgnz/go-minio-cdn/blob/main/LICENSE for more information.
*/
package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	bucketname "github.com/mstgnz/cdn/pkg/bucket"
	"github.com/mstgnz/cdn/pkg/config"
	"github.com/mstgnz/cdn/pkg/filetype"
	"github.com/mstgnz/cdn/pkg/httpx"
	"github.com/mstgnz/cdn/pkg/observability"
	"github.com/mstgnz/cdn/pkg/validator"
	"github.com/mstgnz/cdn/pkg/worker"
	"github.com/mstgnz/cdn/service"
)

type Image interface {
	GetImage(w http.ResponseWriter, r *http.Request) error
	UploadImage(w http.ResponseWriter, r *http.Request) error
	DeleteImage(w http.ResponseWriter, r *http.Request) error
	ResizeImage(w http.ResponseWriter, r *http.Request) error
	UploadWithUrl(w http.ResponseWriter, r *http.Request) error
	BatchUpload(w http.ResponseWriter, r *http.Request) error
	BatchDelete(w http.ResponseWriter, r *http.Request) error
}

type image struct {
	minioClient  *minio.Client
	archive      service.Archive
	deleter      objectDeleter
	mirror       archiveQueue
	imageService *service.ImageService
	workerPool   *worker.Pool
}

// objectDeleter removes an object from MinIO and from the archive.
type objectDeleter interface {
	Delete(ctx context.Context, bucket, key string) error
}

// archiveQueue hands a stored upload to the archive mirror without waiting.
type archiveQueue interface {
	Enqueue(bucket, key string) service.MirrorStatus
}

// ImageProcessRequest represents an image processing request
type ImageProcessRequest struct {
	File        []byte
	Width       uint
	Height      uint
	ContentType string
	Filename    string

	// Result holds the resized bytes once processImage has run. It is written by
	// the worker goroutine and read by whoever submitted the job, which is safe
	// only because the submitter waits on the job's response channel first.
	Result []byte
}

// UploadUrlRequest represents the request body for URL-based uploads.
//
// Bucket carries no "required" tag: a bucket-scoped token already names its
// bucket, so the field is optional for those callers. Emptiness is enforced
// after the token and the request have been reconciled by resolveBucket.
type UploadUrlRequest struct {
	Path   string `json:"path"`
	Bucket string `json:"bucket"`
	URL    string `json:"url" validate:"required,url"`

	// AWSUpload is accepted and ignored.
	//
	// Archiving used to be requested per upload through this field. It is now a
	// property of the deployment: on when AWS credentials are configured, off
	// when they are not. The field stays so that clients still sending it keep
	// working rather than failing validation; it will be removed in a later
	// major version.
	//
	// Deprecated: has no effect.
	AWSUpload bool `json:"aws_upload"`

	Optimize bool `json:"optimize"`
}

// optimizeSem bounds the number of concurrent ImageMagick optimizations
// independently of the per-endpoint upload concurrency, since a re-encode is
// CPU/memory heavy. Initialized lazily so OPTIMIZE_MAX_CONCURRENT is read after
// .env is loaded.
var (
	optimizeSemOnce sync.Once
	optimizeSem     chan struct{}
)

func acquireOptimizeSlot() func() {
	optimizeSemOnce.Do(func() {
		n := config.GetEnvAsIntOrDefault("OPTIMIZE_MAX_CONCURRENT", 4)
		if n < 1 {
			n = 1
		}
		optimizeSem = make(chan struct{}, n)
	})
	optimizeSem <- struct{}{}
	return func() { <-optimizeSem }
}

// queueArchive hands a stored upload to the archive mirror and reports it for
// the upload response: a status, and the s3:// location of the archived copy.
// Both are empty when the archive is off or the bucket is out of scope, so a
// MinIO-only deployment answers exactly as before.
//
// Every in-scope upload is archived; it is not opt-in (`aws_upload` is ignored).
// The copy runs after the response and reads the object back from MinIO, so the
// archive gets exactly the stored bytes, resized or optimized ones included. A
// copy that never happens (full queue, crash) leaves the object in MinIO only,
// which is safe: nothing removes a local copy without a verified archived one,
// and `backfill -since` copies it.
func (i image) queueArchive(bucket, objectName string) (status, link string) {
	if i.mirror == nil {
		return "", ""
	}

	switch i.mirror.Enqueue(bucket, objectName) {
	case service.MirrorQueued:
		status = "Archive Queued"
	case service.MirrorQueueFull:
		status = "Archive Failed queue full"
	case service.MirrorClosed:
		status = "Archive Failed shutting down"
	default:
		return "", ""
	}
	if i.archive != nil {
		link = i.archive.Location(bucket, objectName)
	}
	return status, link
}

// uploadResponse is the body of a successful single-file upload. archiveLink is
// added only when there is one, so the response is unchanged without an archive.
func uploadResponse(fields map[string]any, archiveLink string) map[string]any {
	if archiveLink != "" {
		fields["archiveLink"] = archiveLink
	}
	return fields
}

// resizeSem bounds concurrent ImageMagick decodes on the *read* path.
// acquireOptimizeSlot covers uploads only, which left GET wide open: a gallery
// page requesting twenty thumbnails produced twenty simultaneous full decodes,
// each holding the whole raster in memory, and that is what repeatedly drove
// production into the host OOM-killer. The cap is deliberately separate from the
// upload one because the two have different traffic shapes and the read path is
// the hot one.
var (
	resizeSemOnce sync.Once
	resizeSem     chan struct{}
)

// acquireResizeSlot waits for a decode slot and reports whether it got one.
//
// The wait is generous on purpose. The goal is to serialise decodes, not to shed
// load: queueing behind a slot costs a caller some latency, whereas failing it
// costs a visibly wrong image. With the slot count low and each decode bounded by
// the ImageMagick time limit, the timeout should effectively never be reached,
// and if it is, that is a real signal the host is out of headroom.
func acquireResizeSlot() (release func(), ok bool) {
	return acquireResizeSlotWithin(
		time.Duration(config.GetEnvAsIntOrDefault("RESIZE_QUEUE_TIMEOUT_SEC", 10)) * time.Second,
	)
}

// acquireResizeSlotWithin is the testable half: the wait is a parameter so a
// test does not have to spend the production timeout to observe what happens
// when the slots are all taken.
func acquireResizeSlotWithin(wait time.Duration) (release func(), ok bool) {
	initResizeSem()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case resizeSem <- struct{}{}:
		return func() { <-resizeSem }, true
	case <-timer.C:
		return func() {}, false
	}
}

// initResizeSem sizes the semaphore on first use, after .env has been loaded.
func initResizeSem() {
	resizeSemOnce.Do(func() {
		n := config.GetEnvAsIntOrDefault("RESIZE_MAX_CONCURRENT", 4)
		if n < 1 {
			n = 1
		}
		resizeSem = make(chan struct{}, n)
	})
}

// resizeSlotCapacity reports the configured number of decode slots. Only used by
// tests, which need to know how many to take before the next one must fail.
func resizeSlotCapacity() int {
	initResizeSem()
	return cap(resizeSem)
}

// validateImageContent enforces that a file whose extension marks it an image
// actually is a valid image. Raster formats must decode via ImageMagick; SVG is
// validated structurally (it is XML/text, not a raster the decoder reliably
// reads). Non-image extensions return (0,0,nil) and upload unchanged. Honors the
// VALIDATE_FILE toggle: when validation is disabled it never rejects. On success
// it returns the decoded dimensions (0,0 for SVG).
func (i image) validateImageContent(filename string, content []byte) (uint, uint, error) {
	if !service.IsImageFile(filename) {
		return 0, 0, nil
	}
	validate := config.GetEnvAsBoolOrDefault("VALIDATE_FILE", true)

	if strings.HasSuffix(strings.ToLower(filename), ".svg") {
		if !isValidSVG(content) && validate {
			return 0, 0, fmt.Errorf("invalid image content")
		}
		return 0, 0, nil
	}

	w, h, _, err := i.imageService.GetImageInfo(content)
	if err != nil {
		if validate {
			return 0, 0, fmt.Errorf("invalid image content")
		}
		return 0, 0, nil
	}
	return w, h, nil
}

// isValidSVG does a lightweight structural check: a valid SVG must contain an
// <svg root element near the top. Rejects e.g. a PDF or script renamed to .svg.
func isValidSVG(content []byte) bool {
	head := content
	if len(head) > 2048 {
		head = head[:2048]
	}
	return bytes.Contains(bytes.ToLower(head), []byte("<svg"))
}

// maybeOptimize re-encodes content per opts, bounding ImageMagick concurrency.
// It never fails the upload: on any optimization error it logs and returns the
// original bytes with zero dimensions (caller keeps whatever dims it had).
func (i image) maybeOptimize(content []byte, opts service.OptimizeOptions) ([]byte, uint, uint) {
	release := acquireOptimizeSlot()
	defer release()

	out, w, h, err := i.imageService.OptimizeImage(content, opts)
	if err != nil {
		log.Printf("Warning: image optimization failed, storing original: %v", err)
		return content, 0, 0
	}
	return out, w, h
}

// BatchUploadRequest represents the request body for batch uploads
type BatchUploadRequest struct {
	Bucket string   `json:"bucket" validate:"required"`
	Path   string   `json:"path"`
	Files  []string `json:"files" validate:"required,min=1"`

	// Deprecated: has no effect. See UploadUrlRequest.AWSUpload.
	AWSUpload bool `json:"aws_upload"`
}

// BatchDeleteRequest represents the request body for batch deletions. Bucket is
// optional for the same reason as UploadUrlRequest.Bucket.
type BatchDeleteRequest struct {
	Bucket string   `json:"bucket"`
	Files  []string `json:"files" validate:"required,min=1"`

	// AWSDelete is accepted and ignored: a delete always removes the archived
	// copy too, because GET would otherwise keep serving it.
	//
	// Deprecated: has no effect.
	AWSDelete bool `json:"aws_delete"`
}

func NewImage(minioClient *minio.Client, archive service.Archive, deleter objectDeleter, mirror archiveQueue, imageService *service.ImageService) Image {
	// Initialize worker pool with 5 workers
	workerConfig := worker.DefaultConfig()
	workerConfig.Workers = 5
	wp := worker.NewPool(workerConfig)
	wp.Start()

	return &image{
		minioClient:  minioClient,
		archive:      archive,
		deleter:      deleter,
		mirror:       mirror,
		imageService: imageService,
		workerPool:   wp,
	}
}

func (i image) GetImage(w http.ResponseWriter, r *http.Request) error {
	ctx := context.Background()
	bucket := httpx.Param(r, "bucket")
	objectName := httpx.Param(r, "*")

	// Reject traversal-like keys instead of forwarding them verbatim to MinIO.
	if service.HasUnsafeObjectKey(objectName) {
		return sendPlaceholder(w, r)
	}

	var width uint
	var height uint
	var resize bool

	if service.IsImageFile(objectName) {
		// Both forms are documented and routed, so both have to be read here: the
		// path form (/:bucket/w:100/h:100/*, and the width- or height-only
		// variants) and the query form (?width=100&height=100).
		//
		// Reading only the query form silently served the original for every path
		// request, because those routes still matched and this branch then found
		// no dimensions. The path form is checked first since it is the more
		// specific route; a request that carries neither falls through unresized.
		resize, width, height = service.GetWidthAndHeight(r, service.ParamsType)
		if !resize {
			resize, width, height = service.GetWidthAndHeight(r, service.QueryType)
		}
	}

	found, err := bucketExists(ctx, i.minioClient, bucket)
	if err != nil {
		return sendUnavailablePlaceholder(w, r)
	}
	if !found {
		return sendPlaceholder(w, r)
	}

	// MinIO holds the recent window, the archive holds everything. An object the
	// retention job has already removed locally is still served from here.
	body, size, err := i.openObject(ctx, bucket, objectName)
	if errors.Is(err, errObjectMissing) {
		return sendPlaceholder(w, r)
	}
	if err != nil {
		return sendUnavailablePlaceholder(w, r)
	}

	// SVG needs its type declared rather than sniffed. http.DetectContentType
	// cannot recognise SVG and answers text/plain, which combined with the global
	// nosniff header meant browsers refused to render it at all: <img src=x.svg>
	// showed nothing. Declaring image/svg+xml restores that.
	//
	// The safety of doing so rests on the CSP below, not on the type being wrong.
	// SVG can carry inline <script>, and `sandbox` with no allow- flags blocks
	// script execution on direct navigation, while `default-src 'none'` stops the
	// document reaching anything external. In an <img> context scripts never run
	// regardless. nosniff stays on and now means "this really is SVG", which is
	// the guarantee it is meant to give.
	isSVG := strings.HasSuffix(strings.ToLower(objectName), ".svg")
	if isSVG {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}

	// contentTypeFor keeps the sniffed type for everything else. That is what
	// makes a valid image carrying an appended payload serve as image/*, so it
	// cannot be reinterpreted as script.
	contentTypeFor := func(head []byte) string {
		if isSVG {
			return "image/svg+xml"
		}
		return inertContentType(http.DetectContentType(head))
	}

	// Resize path: ImageMagick must decode the whole image, so the object is
	// fully buffered here. Width/Height headers come from the decode we are
	// already doing for the resize.
	if resize {
		defer body.Close()

		getByte, readErr := io.ReadAll(body)
		if readErr != nil {
			return sendUnavailablePlaceholder(w, r)
		}
		if len(getByte) == 0 {
			return sendPlaceholder(w, r)
		}

		// Both calls below decode the image, so the slot has to cover the pair
		// rather than the resize alone.
		release, gotSlot := acquireResizeSlot()
		if !gotSlot {
			// Every decode slot is busy. Serving the original keeps the caller's
			// <img> working, which a 503 would not, and matches what the resize
			// paths already do when ImageMagick itself fails.
			//
			// no-store is load-bearing here, not decoration: a CDN in front of
			// this keys its cache on the full request URI, so without it the
			// unresized body would be stored under the ?width=... URL and served
			// for the whole cache lifetime. A momentary overload would otherwise
			// turn into days of full-size images. Note that an upstream cache
			// configured with `proxy_ignore_headers Cache-Control` overrides
			// this; see nginx.conf, which deliberately does not.
			w.Header().Set("Cache-Control", "no-store")
			httpx.Bytes(w, http.StatusOK, contentTypeFor(getByte), getByte)
			return nil
		}
		defer release()

		if err, orjWidth, orjHeight := i.imageService.ImagickGetWidthHeight(getByte); err == nil {
			w.Header().Set("Width", strconv.Itoa(int(orjWidth)))
			w.Header().Set("Height", strconv.Itoa(int(orjHeight)))
		}

		httpx.Bytes(w, http.StatusOK, contentTypeFor(getByte), i.imageService.ImagickResize(getByte, width, height))
		return nil
	}

	// Direct (non-resize) path: stream the object straight to the client with
	// constant memory, whatever its type or size (original images served
	// as-is, PDFs, videos, large files). This avoids buffering whole objects
	// into RAM and the per-request ImageMagick decode. SendStream closes the
	// stream (and therefore the underlying object) once the response is written.
	// The size came from openObject, which has already established that the
	// object exists and is non-empty in whichever tier answered.

	// Sniff the content type from the first bytes, then replay them in front of
	// the remaining stream so nothing is lost.
	head := make([]byte, 512)
	n, readErr := io.ReadFull(body, head)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		_ = body.Close()
		return sendUnavailablePlaceholder(w, r)
	}
	head = head[:n]

	w.Header().Set("Content-Type", contentTypeFor(head))
	httpx.SendStream(w, r, streamCloser{
		Reader: io.MultiReader(bytes.NewReader(head), body),
		closer: body,
	}, size)
	return nil
}

// sendPlaceholder answers a missing or unreadable object with the placeholder
// image and 200, never a 404: a public read endpoint must not tell "never
// existed" from "gone".
func sendPlaceholder(w http.ResponseWriter, r *http.Request) error {
	httpx.SendFile(w, r, "./public/notfound.png")
	return nil
}

// sendUnavailablePlaceholder answers a read storage could not complete: the same
// placeholder, but no-store. Cached, it would stand in for a file that exists,
// for days in nginx and a month in browsers (cdn.conf honours no-store).
func sendUnavailablePlaceholder(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	return sendPlaceholder(w, r)
}

// openObject returns the object's contents from whichever tier still holds it.
//
// MinIO is tried first and answers almost every request; the archive is the
// fallback for objects the retention job has already removed locally. Nothing is
// copied back into MinIO on the way out. Re-warming would make a single crawl of
// old content silently refill the disk this design exists to keep empty, and it
// would mean the retention job could no longer reason about age alone.
//
// The bucket-existence check in the caller still applies, so this never reaches
// for the archive on behalf of a bucket MinIO does not have. Requests for keys
// that never existed do cost one failed archive lookup each; caching the
// placeholder for a definite miss (cdn.conf) is what keeps a scanner from
// turning that into a bill. errObjectUnavailable answers are never cached.
func (i image) openObject(ctx context.Context, bucket, objectName string) (io.ReadCloser, int64, error) {
	// GetObject fails only on its own argument checks, a definite answer; the
	// request itself waits for Stat.
	localMissing := true
	object, err := i.minioClient.GetObject(ctx, bucket, objectName, minio.GetObjectOptions{})
	if err == nil {
		// minio-go defers the request until the object is first used, so a
		// missing key surfaces at Stat rather than at GetObject.
		stat, statErr := object.Stat()
		if statErr == nil && stat.Size > 0 {
			return object, stat.Size, nil
		}
		_ = object.Close()
		// An empty object counts as missing, as before; any other error leaves it open.
		localMissing = statErr == nil || service.IsNoSuchKey(statErr)
	}

	if i.archive == nil || !i.archive.Enabled() {
		if localMissing {
			return nil, 0, errObjectMissing
		}
		return nil, 0, errObjectUnavailable
	}

	// Asked even when MinIO did not answer: the archive may still serve the file.
	rc, size, archiveErr := i.archive.Open(ctx, bucket, objectName)
	switch {
	case archiveErr == nil:
		return rc, size, nil
	case localMissing && errors.Is(archiveErr, service.ErrArchiveNotFound):
		return nil, 0, errObjectMissing
	default:
		return nil, 0, errObjectUnavailable
	}
}

// inertContentType downgrades any sniffed type a browser would execute.
//
// This closes a stored-XSS hole. Content validation accepts a file whose bytes
// are valid UTF-8 text, which is what lets .csv and .sql through, and
// http.DetectContentType reports text/html for anything that opens with markup.
// The two together meant an attacker could upload `<script>…</script>` named
// evil.csv and have this service serve it as text/html on its own origin.
// nosniff does not help: the browser is not sniffing, it is being told.
//
// The extension allowlist has no HTML in it, so a sniffed HTML or XML type is
// never something a caller legitimately stored. Serving it as text/plain leaves
// the bytes byte-identical and renders them harmless. SVG is handled before this
// is reached: it is declared as itself and defended by a sandbox CSP, because
// unlike these it is a format the service means to serve.
func inertContentType(sniffed string) string {
	// DetectContentType returns e.g. "text/html; charset=utf-8"; compare on the
	// media type alone.
	mediaType := sniffed
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}

	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "text/html", "application/xhtml+xml", "text/xml", "application/xml":
		return "text/plain; charset=utf-8"
	}
	return sniffed
}

// errObjectMissing means neither tier has the object. The handler turns this
// into the notfound placeholder; the distinction between "never existed" and
// "gone from both" is not one a public read endpoint should expose.
var errObjectMissing = errors.New("object not found in storage or archive")

// errObjectUnavailable means a tier gave no definite answer, so the object may
// exist; the handler answers it with a placeholder nothing may cache.
var errObjectUnavailable = errors.New("object storage did not answer")

// streamCloser couples the reader handed to SendStream with the underlying
// closer, so closing the response stream also closes the MinIO object.
// io.MultiReader is not an io.Closer, so without this the object would leak.
type streamCloser struct {
	io.Reader
	closer io.Closer
}

func (s streamCloser) Close() error { return s.closer.Close() }

func (i image) UploadImage(w http.ResponseWriter, r *http.Request) error {
	ctx := context.Background()

	path := httpx.FormValue(r, "path")
	file, err := httpx.FormFile(r, "file")

	if file == nil || err != nil {
		return refuseUpload(w, r, httpx.FormValue(r, "bucket"), "no_file", nil, "File Not Found!", nil)
	}

	// The bucket a scoped token owns wins over whatever the form says; a scoped
	// token naming someone else's bucket is refused outright. Deliberately after
	// the file check so a non-multipart body still reports "File Not Found!"
	// rather than a bucket complaint.
	bucket, err := resolveBucket(r, httpx.FormValue(r, "bucket"))
	if err != nil {
		return bucketForbidden(w)
	}
	if bucket == "" {
		return refuseUpload(w, r, bucket, "no_bucket", nil, "Bucket is required", nil)
	}

	// Check to see if the bucket already exists. BucketExists returns
	// (false, nil) for a genuinely missing bucket, so create when !exists (the
	// previous `err != nil && !exists` never created a missing bucket and the
	// later PutObject failed with "bucket does not exist").
	exists, err := bucketExists(ctx, i.minioClient, bucket)
	if err != nil {
		return refuseUpload(w, r, bucket, "bucket_check_failed", err, errBucketCheckFailed, nil)
	}
	if !exists {
		// Only a genuinely new bucket is name-checked. Buckets that already exist
		// predate this rule and must keep working whatever they are called, so the
		// check sits here rather than on the upload path as a whole.
		if err := bucketname.Validate(bucket); err != nil {
			return refuseUpload(w, r, bucket, "invalid_bucket_name", nil, err.Error(), nil)
		}
		if err := i.minioClient.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
			return refuseUpload(w, r, bucket, "bucket_create_failed", err, "Bucket Not Found And Not Created!", nil)
		}
	}

	// Validate file
	if err := validator.ValidateFile(file); err != nil {
		return refuseInvalidFile(w, r, bucket, err)
	}

	// No archive-side bucket check here any more. It used to reject the upload
	// when the S3 bucket was missing, which is the wrong trade now that archiving
	// is automatic: the object belongs in MinIO whether or not the cold tier is
	// reachable, and refusing it would turn an archive misconfiguration into a
	// total upload outage. A failed archive is reported in the response and
	// leaves the object undeletable by the retention job, which is the safe end.

	// Get the file buffer
	fileBuffer, err := file.Open()
	defer func(fileBuffer multipart.File) {
		_ = fileBuffer.Close()
	}(fileBuffer)

	if err != nil {
		return refuseUpload(w, r, bucket, "file_open_failed", nil, err.Error(), nil)
	}

	// Parse the file name and extension
	parseFileName := strings.Split(file.Filename, ".")
	if len(parseFileName) < 2 {
		return refuseUpload(w, r, bucket, "no_extension", nil, "File extension not found!", nil)
	}

	// Generate random name and construct object name
	randomName := uuid.New().String()
	// Sanitize file extension
	fileExtension := service.SanitizeObjectName(parseFileName[len(parseFileName)-1])
	imageName := randomName + "." + fileExtension
	objectName := imageName
	if path != "" {
		// Sanitize path as well
		path = strings.Trim(path, "/")
		sanitizedPath := service.SanitizeObjectName(path)
		objectName = sanitizedPath + "/" + imageName
	}
	// Use Header.Get: a multipart part may omit Content-Type, and indexing the
	// raw header slice ([0]) would panic on a nil/empty slice.
	contentType := file.Header.Get("Content-Type")
	fileSize := file.Size

	// size
	if fileContent, err := io.ReadAll(fileBuffer); err == nil {
		// Validate file content
		if err := validator.ValidateFileContent(fileContent); err != nil {
			return refuseInvalidFile(w, r, bucket, err)
		}

		_, _ = fileBuffer.Seek(0, 0)
		fileSize = int64(len(fileContent))
		contentType = http.DetectContentType(fileContent)

		// A file with an image extension must actually be a valid image; this
		// also yields the original dimensions in a single decode. Non-image
		// files pass through untouched.
		orjWidth, orjHeight, verr := i.validateImageContent(file.Filename, fileContent)
		if verr != nil {
			return refuseUpload(w, r, bucket, "invalid_image_content", nil, "invalid image content", map[string]string{
				"code": "INVALID_IMAGE_CONTENT",
			})
		}
		if orjWidth > 0 && orjHeight > 0 {
			w.Header().Set("Width", strconv.Itoa(int(orjWidth)))
			w.Header().Set("Height", strconv.Itoa(int(orjHeight)))
		}

		// resize / optimize
		resize, width, height := service.GetWidthAndHeight(r, service.FormsType)
		optimize := httpx.FormValue(r, "optimize") == "true"

		switch {
		case optimize && service.IsImageFile(file.Filename):
			// Opt-in visually-lossless optimization. Explicit width/height win
			// over the max-dimension cap, and quality/strip apply in one pass.
			opts := service.DefaultOptimizeOptions()
			if resize {
				opts.TargetWidth = width
				opts.TargetHeight = height
			}
			optimized, ow, oh := i.maybeOptimize(fileContent, opts)
			fileContent = optimized
			if tempFile, err := service.CreateFile(fileContent); err == nil {
				defer func() {
					_ = tempFile.Close()
				}()
				fileSize = int64(len(fileContent))
				if ow > 0 && oh > 0 {
					w.Header().Set("Width", strconv.Itoa(int(ow)))
					w.Header().Set("Height", strconv.Itoa(int(oh)))
				}
				fileBuffer = tempFile
			}
		case resize && orjWidth > 0 && orjHeight > 0:
			width, height = service.RatioWidthHeight(orjWidth, orjHeight, width, height)
			fileContent = i.imageService.ImagickResize(fileContent, width, height)
			if tempFile, err := service.CreateFile(fileContent); err == nil {
				defer func() {
					_ = tempFile.Close()
				}()
				fileSize = int64(len(fileContent))
				w.Header().Set("Width", strconv.Itoa(int(width)))
				w.Header().Set("Height", strconv.Itoa(int(height)))
				fileBuffer = tempFile
			}
		}
	}

	// Minio Upload
	_, err = i.minioClient.PutObject(ctx, bucket, objectName, fileBuffer, fileSize, minio.PutObjectOptions{ContentType: contentType})
	minioResult := "Minio Successfully Uploaded"

	if err != nil {
		return refuseUpload(w, r, bucket, "store_failed", err, err.Error(), nil)
	}

	url := config.GetEnvOrDefault("APP_URL", "http://localhost:9090")
	url = strings.TrimSuffix(url, "/")
	link := url + "/" + bucket + "/" + objectName

	archiveResult, archiveLink := i.queueArchive(bucket, objectName)

	return service.Response(w, http.StatusCreated, true, "success", uploadResponse(map[string]any{
		"minioUpload": fmt.Sprintf("Minio Successfully Uploaded size %d", fileSize),
		"minioResult": minioResult,
		"awsUpload":   archiveResult,
		"awsResult":   archiveResult,
		"imageName":   imageName,
		"objectName":  objectName,
		"link":        link,
	}, archiveLink))
}

func (i image) UploadWithUrl(w http.ResponseWriter, r *http.Request) error {
	ctx := context.Background()

	// Parse request body
	var req UploadUrlRequest
	if err := httpx.BindBody(r, &req); err != nil {
		return refuseUpload(w, r, "", "invalid_body", nil, "Invalid request body", nil)
	}

	// Validate request
	if err := validator.ValidateStruct(req); err != nil {
		return refuseUpload(w, r, req.Bucket, "invalid_request", nil, err.Error(), nil)
	}

	// Reconcile the body with the token before anything acts on req.Bucket.
	bucketName, err := resolveBucket(r, req.Bucket)
	if err != nil {
		return bucketForbidden(w)
	}
	if bucketName == "" {
		return refuseUpload(w, r, bucketName, "no_bucket", nil, "Bucket is required", nil)
	}
	req.Bucket = bucketName

	// SSRF guard: reject non-http(s) schemes and literal private/loopback/
	// metadata targets before any request is made. Ordered before the MinIO
	// call so it is exercised without a live storage backend.
	if err := validator.ValidateUploadURL(req.URL); err != nil {
		return refuseUpload(w, r, req.Bucket, "url_refused", nil, err.Error(), nil)
	}

	// Check to see if the bucket already exists (create when genuinely missing;
	// BucketExists returns (false, nil) in that case).
	exists, err := bucketExists(ctx, i.minioClient, req.Bucket)
	if err != nil {
		return refuseUpload(w, r, req.Bucket, "bucket_check_failed", err, errBucketCheckFailed, nil)
	}
	if !exists {
		// See UploadImage: the name rule applies to bucket creation only.
		if err := bucketname.Validate(req.Bucket); err != nil {
			return refuseUpload(w, r, req.Bucket, "invalid_bucket_name", nil, err.Error(), nil)
		}
		if err := i.minioClient.MakeBucket(ctx, req.Bucket, minio.MakeBucketOptions{}); err != nil {
			return refuseUpload(w, r, req.Bucket, "bucket_create_failed", err, "Bucket Not Found And Not Created!", nil)
		}
	}

	// See UploadImage: a missing or unreachable archive bucket must not stop an
	// upload that MinIO can serve perfectly well.

	httpClient := validator.NewSafeHTTPClient(30 * time.Second)
	res, err := httpClient.Get(req.URL)
	if err != nil {
		// No cause logged: the error quotes the URL, which can carry a token.
		return refuseUpload(w, r, req.Bucket, "url_fetch_failed", nil, err.Error(), nil)
	}
	defer res.Body.Close()

	// Read content from URL, capped at the configured max file size
	maxSize := config.GetEnvAsIntOrDefault("MAX_FILE_SIZE", int(validator.DefaultMaxFileSize))
	content, err := io.ReadAll(io.LimitReader(res.Body, int64(maxSize)))
	if err != nil {
		return refuseUpload(w, r, req.Bucket, "url_read_failed", nil, "Failed to read content from URL", nil)
	}

	// Automatically detect content type
	contentType := http.DetectContentType(content)

	// Opt-in optimization. Non-image / non-resizable content passes through
	// unchanged, so this runs safely before the file-type checks below. Format
	// is preserved, so the content type is re-detected to keep the invariant.
	if req.Optimize {
		optimized, ow, oh := i.maybeOptimize(content, service.DefaultOptimizeOptions())
		content = optimized
		contentType = http.DetectContentType(content)
		if ow > 0 && oh > 0 {
			w.Header().Set("Width", strconv.Itoa(int(ow)))
			w.Header().Set("Height", strconv.Itoa(int(oh)))
		}
	}

	// Determine file extension from content type
	extension := filetype.GetExtensionFromContentType(contentType)
	if extension == "" {
		// Try to extract extension from URL if content type is not recognized
		extension = filetype.GetExtensionFromURL(req.URL)
		if !filetype.IsValidExtension(extension) {
			return refuseUpload(w, r, req.Bucket, "unsupported_type", nil, "Unsupported or unrecognized file type", nil)
		}
	}

	// If the resolved type is an image, the downloaded bytes must be a valid
	// image; non-image content uploads unchanged.
	if _, _, verr := i.validateImageContent("f."+extension, content); verr != nil {
		return refuseUpload(w, r, req.Bucket, "invalid_image_content", nil, "invalid image content", map[string]string{
			"code": "INVALID_IMAGE_CONTENT",
		})
	}

	randomName := uuid.New().String()
	// Sanitize extension
	sanitizedExtension := service.SanitizeObjectName(extension)
	objectName := randomName + "." + sanitizedExtension
	if req.Path != "" {
		// Sanitize path as well
		req.Path = strings.Trim(req.Path, "/")
		sanitizedPath := service.SanitizeObjectName(req.Path)
		objectName = sanitizedPath + "/" + randomName + "." + sanitizedExtension
	}

	// Prepare content as a new reader
	contentReader := bytes.NewReader(content)

	// Upload with PutObject
	minioResult, err := i.minioClient.PutObject(ctx, req.Bucket, objectName, contentReader, int64(len(content)), minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return refuseUpload(w, r, req.Bucket, "store_failed", err, err.Error(), nil)
	}

	url := config.GetEnvOrDefault("APP_URL", "http://localhost:9090")
	url = strings.TrimSuffix(url, "/")
	link := url + "/" + req.Bucket + "/" + objectName

	archiveResult, archiveLink := i.queueArchive(req.Bucket, objectName)

	return service.Response(w, http.StatusCreated, true, "success", uploadResponse(map[string]any{
		"minioUpload": fmt.Sprintf("Minio Successfully Uploaded size %d", minioResult.Size),
		"minioResult": minioResult,
		"awsUpload":   archiveResult,
		"awsResult":   archiveResult,
		"imageName":   randomName + "." + extension,
		"objectName":  objectName,
		"link":        link,
	}, archiveLink))
}

// DeleteImage handles image deletion
func (i image) DeleteImage(w http.ResponseWriter, r *http.Request) error {
	ctx := context.Background()

	// This is the one write route with the bucket in the URL path, so a scoped
	// token deleting from another bucket is refused here.
	bucket, err := resolveBucket(r, httpx.Param(r, "bucket"))
	if err != nil {
		return bucketForbidden(w)
	}
	object := httpx.Param(r, "*")

	if len(bucket) == 0 || len(object) == 0 {
		return service.Response(w, http.StatusBadRequest, false, "invalid path or bucket or file.", nil)
	}

	// Reject traversal-like keys instead of forwarding them verbatim to MinIO.
	if service.HasUnsafeObjectKey(object) {
		return service.Response(w, http.StatusBadRequest, false, "invalid object key", nil)
	}

	found, err := bucketExists(ctx, i.minioClient, bucket)
	if err != nil {
		log.Printf("delete in %q: bucket check: %v", bucket, err)
		return storageUnavailable(w)
	}
	if !found {
		return service.Response(w, http.StatusBadRequest, false, "Bucket Not Found On Minio!", "")
	}

	// Both tiers, archive first: a file deleted only from MinIO would keep being
	// served from the archive.
	if err := i.deleter.Delete(ctx, bucket, object); err != nil {
		log.Printf("delete %q in %q: %v", object, bucket, err)
		return service.Response(w, http.StatusInternalServerError, false, errDeleteFailed, "")
	}

	return service.Response(w, http.StatusOK, true, "File Successfully Deleted", "")
}

// errDeleteFailed is what a client sees when a delete fails; the cause, which
// can name the archive bucket and key, goes to the log only.
const errDeleteFailed = "File could not be deleted"

// ResizeImage handles image resizing using worker pool
func (i *image) ResizeImage(w http.ResponseWriter, r *http.Request) error {
	resize, width, height := service.GetWidthAndHeight(r, service.FormsType)
	file, err := httpx.FormFile(r, "file")

	if file == nil || err != nil {
		return service.Response(w, http.StatusBadRequest, false, "File Not Found!", nil)
	}

	fileBuffer, err := file.Open()
	if err != nil {
		return service.Response(w, http.StatusBadRequest, false, err.Error(), nil)
	}
	defer fileBuffer.Close()

	fileContent, err := io.ReadAll(fileBuffer)
	if err != nil {
		return service.Response(w, http.StatusInternalServerError, false, "Error reading file content", nil)
	}

	// Magic-number gate before the bytes reach ImageMagick, matching the upload
	// endpoints. Without it, /resize would decode arbitrary content (a crafted
	// file with a dangerous ImageMagick coder/delegate) with no content check.
	if err := validator.ValidateFileContent(fileContent); err != nil {
		if valErr, ok := err.(*validator.FileValidationError); ok {
			return service.Response(w, http.StatusBadRequest, false, valErr.Message, map[string]string{
				"code": valErr.Code,
			})
		}
		return service.Response(w, http.StatusBadRequest, false, err.Error(), nil)
	}

	if !resize || !service.IsImageFile(file.Filename) {
		// Same downgrade as the read path: this echoes the caller's bytes back, so
		// markup uploaded here would otherwise come out as text/html on this
		// origin. Harder to abuse than the stored case, since it needs an
		// authenticated multipart POST, but it is the identical mistake.
		httpx.Bytes(w, http.StatusOK, inertContentType(http.DetectContentType(fileContent)), fileContent)
		return nil
	}

	// Create response channel
	respChan := make(chan error, 1)

	// Built outside the task so the resized bytes survive it. The task writes
	// req.Result and this goroutine reads it only after receiving on respChan,
	// which is what orders the two accesses.
	req := &ImageProcessRequest{
		File:        fileContent,
		Width:       uint(width),
		Height:      uint(height),
		ContentType: file.Header.Get("Content-Type"),
		Filename:    file.Filename,
	}

	// Create and submit job
	job := worker.Job{
		ID:       uuid.New().String(),
		Task:     func() error { return processImage(req, i) },
		Response: respChan,
	}

	if err := i.workerPool.Submit(job); err != nil {
		return service.Response(w, http.StatusServiceUnavailable, false, "Image processing queue is full", nil)
	}

	// Wait for response
	if err := <-respChan; err != nil {
		return service.Response(w, http.StatusInternalServerError, false, "Image processing failed", nil)
	}

	if len(req.Result) == 0 {
		return service.Response(w, http.StatusInternalServerError, false, "Image processing produced no output", nil)
	}

	// Answer with the image, which is what a caller posting a file and a target
	// size is asking for. This endpoint used to return a JSON success and no
	// bytes, so the work was done and thrown away.
	httpx.Bytes(w, http.StatusOK, inertContentType(http.DetectContentType(req.Result)), req.Result)
	return nil
}

// processImage resizes req.File and stores the output in req.Result.
//
// Keeping the result was the whole point and it used to be dropped: the resized
// bytes were assigned to a local, checked for nil, and discarded, so /resize
// spent the CPU and then answered with a JSON "success" and no image. Callers
// that do not want the bytes can ignore Result; callers that do would otherwise
// have no way to get them.
func processImage(req *ImageProcessRequest, i *image) error {
	if !service.IsImageFile(req.Filename) {
		req.Result = req.File
		return nil
	}

	resized := i.imageService.ImagickResize(req.File, req.Width, req.Height)
	if resized == nil {
		return fmt.Errorf("image processing failed")
	}
	req.Result = resized
	return nil
}

// BatchUpload handles multiple file uploads
func (i *image) BatchUpload(w http.ResponseWriter, r *http.Request) error {
	form, err := httpx.MultipartForm(r)
	if err != nil {
		return refuseUpload(w, r, "", "invalid_form", nil, "Invalid form data", nil)
	}

	requestedBucket := ""
	if v := form.Value["bucket"]; len(v) > 0 {
		requestedBucket = v[0]
	}
	bucketName, err := resolveBucket(r, requestedBucket)
	if err != nil {
		return bucketForbidden(w)
	}
	if bucketName == "" {
		return refuseUpload(w, r, bucketName, "no_bucket", nil, "Bucket is required", nil)
	}

	path := form.Value["path"]
	pathPrefix := ""
	if len(path) > 0 {
		pathPrefix = path[0]
	}

	optimize := form.Value["optimize"] != nil && form.Value["optimize"][0] == "true"

	// Check bucket existence
	exists, err := bucketExists(context.Background(), i.minioClient, bucketName)
	if err != nil {
		return refuseUpload(w, r, bucketName, "bucket_check_failed", err, errBucketCheckFailed, nil)
	}
	if !exists {
		return refuseUpload(w, r, bucketName, "bucket_not_found", nil, "Bucket not found", nil)
	}

	// See UploadImage on why the archive bucket is no longer a precondition.

	files := form.File["files"]
	if len(files) == 0 {
		return refuseUpload(w, r, bucketName, "no_files", nil, "No files provided", nil)
	}

	// Cap the batch size so a huge multipart request cannot pre-allocate an
	// unbounded result channel / slice (memory DoS).
	maxBatch := config.GetEnvAsIntOrDefault("MAX_BATCH_FILES", 100)
	if maxBatch > 0 && len(files) > maxBatch {
		return refuseUpload(w, r, bucketName, "too_many_files", nil, fmt.Sprintf("Too many files in one batch (max %d)", maxBatch), nil)
	}

	results := make([]map[string]any, 0)
	var wg sync.WaitGroup
	resultChan := make(chan map[string]any, len(files))
	sem := make(chan struct{}, 10)

	for _, file := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(file *multipart.FileHeader) {
			defer func() { <-sem; wg.Done() }()
			// Outside the HTTP recoverer: a panic here would end the process.
			defer func() {
				if rec := recover(); rec != nil {
					observability.LogPanic("batch upload", rec)
					resultChan <- map[string]any{"filename": file.Filename, "success": false, "error": "internal error"}
				}
			}()

			result := make(map[string]any)
			result["filename"] = file.Filename

			// Validate file
			if err := validator.ValidateFile(file); err != nil {
				logUploadRefusal(r, bucketName, invalidFileReason(err), nil)
				result["success"] = false
				result["error"] = err.Error()
				resultChan <- result
				return
			}

			// Process and upload file
			fileContent, err := file.Open()
			if err != nil {
				logUploadRefusal(r, bucketName, "file_open_failed", nil)
				result["success"] = false
				result["error"] = err.Error()
				resultChan <- result
				return
			}
			defer fileContent.Close()

			// Generate object name
			randomName := uuid.New().String()
			// Sanitize filename
			sanitizedFilename := service.SanitizeObjectName(file.Filename)
			objectName := randomName + "_" + sanitizedFilename
			if pathPrefix != "" {
				// Sanitize path prefix as well
				sanitizedPath := service.SanitizeObjectName(pathPrefix)
				objectName = sanitizedPath + "/" + objectName
			}

			// Determine the bytes to store. Image-extension files are buffered so
			// their content can be validated as a real image (and optionally
			// optimized); non-images stream straight through, byte-identical to
			// the pre-feature behavior.
			contentType := file.Header.Get("Content-Type")
			uploadSize := file.Size
			var payload []byte
			optimized := false
			if service.IsImageFile(file.Filename) {
				raw, readErr := io.ReadAll(fileContent)
				if readErr != nil {
					logUploadRefusal(r, bucketName, "file_read_failed", nil)
					result["success"] = false
					result["error"] = readErr.Error()
					resultChan <- result
					return
				}
				if _, _, verr := i.validateImageContent(file.Filename, raw); verr != nil {
					logUploadRefusal(r, bucketName, "invalid_image_content", nil)
					result["success"] = false
					result["error"] = "invalid image content"
					resultChan <- result
					return
				}
				if optimize {
					raw, _, _ = i.maybeOptimize(raw, service.DefaultOptimizeOptions())
					optimized = true
				}
				payload = raw
				uploadSize = int64(len(payload))
				contentType = http.DetectContentType(payload)
			}

			var minioReader io.Reader = fileContent
			if payload != nil {
				minioReader = bytes.NewReader(payload)
			}

			// Upload to MinIO
			_, err = i.minioClient.PutObject(
				context.Background(),
				bucketName,
				objectName,
				minioReader,
				uploadSize,
				minio.PutObjectOptions{ContentType: contentType},
			)

			if err != nil {
				logUploadRefusal(r, bucketName, "store_failed", err)
				result["success"] = false
				result["error"] = err.Error()
				resultChan <- result
				return
			}

			if msg, archiveLink := i.queueArchive(bucketName, objectName); msg != "" {
				result["archive"] = msg
				if archiveLink != "" {
					result["archive_link"] = archiveLink
				}
			}

			result["success"] = true
			result["object_name"] = objectName
			if optimized {
				result["size"] = uploadSize
			}
			resultChan <- result
		}(file)
	}

	// Wait for all uploads to complete
	go func() {
		wg.Wait()
		close(resultChan)
	}()

	// Collect results
	for result := range resultChan {
		results = append(results, result)
	}

	return service.Response(w, http.StatusOK, true, "Batch upload completed", results)
}

// BatchDelete handles multiple file deletions
func (i *image) BatchDelete(w http.ResponseWriter, r *http.Request) error {
	var req BatchDeleteRequest
	if err := httpx.BindBody(r, &req); err != nil {
		return service.Response(w, http.StatusBadRequest, false, "Invalid request body", nil)
	}

	if err := validator.ValidateStruct(req); err != nil {
		return service.Response(w, http.StatusBadRequest, false, err.Error(), nil)
	}

	// Reconcile the body with the token before anything acts on req.Bucket.
	bucketName, err := resolveBucket(r, req.Bucket)
	if err != nil {
		return bucketForbidden(w)
	}
	if bucketName == "" {
		return service.Response(w, http.StatusBadRequest, false, "Bucket is required", nil)
	}
	req.Bucket = bucketName

	// Cap the batch size so a huge JSON array cannot pre-allocate an unbounded
	// result channel / slice (memory DoS).
	maxBatch := config.GetEnvAsIntOrDefault("MAX_BATCH_FILES", 100)
	if maxBatch > 0 && len(req.Files) > maxBatch {
		return service.Response(w, http.StatusBadRequest, false, fmt.Sprintf("Too many files in one batch (max %d)", maxBatch), nil)
	}

	exists, err := bucketExists(context.Background(), i.minioClient, req.Bucket)
	if err != nil {
		log.Printf("batch delete in %q: bucket check: %v", req.Bucket, err)
		return storageUnavailable(w)
	}
	if !exists {
		return service.Response(w, http.StatusBadRequest, false, "Bucket not found", nil)
	}

	results := make([]map[string]any, 0)
	var wg sync.WaitGroup
	resultChan := make(chan map[string]any, len(req.Files))
	sem := make(chan struct{}, 10)

	for _, file := range req.Files {
		wg.Add(1)
		sem <- struct{}{}
		go func(filename string) {
			defer func() { <-sem; wg.Done() }()
			// Outside the HTTP recoverer: a panic here would end the process.
			defer func() {
				if rec := recover(); rec != nil {
					observability.LogPanic("batch delete", rec)
					resultChan <- map[string]any{"filename": filename, "success": false, "error": errDeleteFailed}
				}
			}()

			result := make(map[string]any)
			result["filename"] = filename

			// Both tiers, archive first, exactly as the single delete does.
			if err := i.deleter.Delete(context.Background(), req.Bucket, filename); err != nil {
				result["success"] = false
				if errors.Is(err, service.ErrUnsafeObjectKey) {
					result["error"] = "invalid object key"
				} else {
					log.Printf("batch delete %q in %q: %v", filename, req.Bucket, err)
					result["error"] = errDeleteFailed
				}
				resultChan <- result
				return
			}

			result["success"] = true
			resultChan <- result
		}(file)
	}

	// Wait for all deletions to complete
	go func() {
		wg.Wait()
		close(resultChan)
	}()

	// Collect results
	for result := range resultChan {
		results = append(results, result)
	}

	return service.Response(w, http.StatusOK, true, "Batch delete completed", results)
}
