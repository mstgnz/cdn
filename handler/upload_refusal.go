package handler

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/rs/zerolog"

	"github.com/mstgnz/cdn/pkg/observability"
	"github.com/mstgnz/cdn/pkg/validator"
	"github.com/mstgnz/cdn/service"
)

// eventUploadRefused is the stable name log queries key on.
const eventUploadRefused = "upload.refused"

// uploadRefusals caps refusal lines per replica: ten a minute in full, then one
// in a hundred. One client retrying a rejected upload sends over a hundred a
// minute, and a line for each would rotate every other log line out.
var uploadRefusals = newUploadRefusalSampler()

func newUploadRefusalSampler() zerolog.Sampler {
	return &zerolog.BurstSampler{Burst: 10, Period: time.Minute, NextSampler: &zerolog.BasicSampler{N: 100}}
}

// logUploadRefusal records why an upload was refused: a stable reason code, the
// bucket, the route and the User-Agent. Never the file, its name or a fetched
// URL, which can carry personal data or a token. A cause is logged as a code.
func logUploadRefusal(r *http.Request, bucket, reason string, cause error) {
	logger := observability.Logger().Sample(uploadRefusals)
	event := logger.Info()
	if cause != nil {
		event = event.Str("cause", refusalCause(cause))
	}
	event.Str("event", eventUploadRefused).
		Str("reason", reason).
		Str("bucket", bucket).
		Str("path", r.URL.Path).
		Str("user_agent", r.UserAgent()).
		Msg("upload refused")
}

// refusalCause names what failed without its text: a MinIO transport error
// quotes the request URL, and an upload's URL holds the file name.
func refusalCause(err error) string {
	var resp minio.ErrorResponse
	if errors.As(err, &resp) && resp.Code != "" {
		return resp.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "timeout"
		}
		return "transport"
	}
	return "other"
}

// refuseUpload logs the refusal and answers it with the same 400 as before.
func refuseUpload(w http.ResponseWriter, r *http.Request, bucket, reason string, cause error, message string, data any) error {
	logUploadRefusal(r, bucket, reason, cause)
	return service.Response(w, http.StatusBadRequest, false, message, data)
}

// refuseInvalidFile answers a validator refusal: its code goes in the body and,
// in lower case, in the log as the reason.
func refuseInvalidFile(w http.ResponseWriter, r *http.Request, bucket string, err error) error {
	var valErr *validator.FileValidationError
	if errors.As(err, &valErr) {
		return refuseUpload(w, r, bucket, invalidFileReason(err), nil, valErr.Message, map[string]string{
			"code": valErr.Code,
		})
	}
	return refuseUpload(w, r, bucket, invalidFileReason(err), nil, err.Error(), nil)
}

// invalidFileReason is the logged reason for a validator refusal.
func invalidFileReason(err error) string {
	var valErr *validator.FileValidationError
	if errors.As(err, &valErr) {
		return strings.ToLower(valErr.Code)
	}
	return "invalid_file"
}
