package audit

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
)

// capture runs fn on a request with the global logger redirected to a buffer,
// and returns the single decoded log entry it produced.
func capture(t *testing.T, headers map[string]string, fn func(r *http.Request)) map[string]any {
	t.Helper()

	var buf bytes.Buffer
	previous := zlog.Logger
	zlog.Logger = zerolog.New(&buf)
	t.Cleanup(func() { zlog.Logger = previous })

	req := httptest.NewRequest("POST", "/upload", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	fn(req)

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("no log entry was written")
	}
	if strings.Count(line, "\n") > 0 {
		t.Fatalf("expected exactly one log entry, got:\n%s", line)
	}

	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("log entry is not valid JSON (%v): %s", err, line)
	}
	return entry
}

func assertField(t *testing.T, entry map[string]any, key, want string) {
	t.Helper()
	got, ok := entry[key].(string)
	if !ok {
		t.Fatalf("field %q missing from entry %v", key, entry)
	}
	if got != want {
		t.Errorf("field %q = %q, want %q", key, got, want)
	}
}

func TestAuthFailure(t *testing.T) {
	entry := capture(t, map[string]string{"CF-Connecting-IP": "203.0.113.7"}, func(c *http.Request) {
		AuthFailure(c, "invalid token")
	})

	assertField(t, entry, "event", EventAuthFailure)
	assertField(t, entry, "reason", "invalid token")
	assertField(t, entry, "method", "POST")
	assertField(t, entry, "path", "/upload")
	assertField(t, entry, "ip", "203.0.113.7")
	assertField(t, entry, "level", "warn")
}

func TestScopedTokenOnOperatorRoute(t *testing.T) {
	entry := capture(t, map[string]string{"CF-Connecting-IP": "203.0.113.7"}, func(c *http.Request) {
		ScopedTokenOnOperatorRoute(c, "bucket-a")
	})

	assertField(t, entry, "event", EventScopedTokenOnAdmin)
	assertField(t, entry, "token_bucket", "bucket-a")
	assertField(t, entry, "ip", "203.0.113.7")
}

func TestBucketAccessDenied(t *testing.T) {
	entry := capture(t, map[string]string{"CF-Connecting-IP": "203.0.113.7"}, func(c *http.Request) {
		BucketAccessDenied(c, "bucket-a", "bucket-b")
	})

	assertField(t, entry, "event", EventBucketAccessDenied)
	assertField(t, entry, "token_bucket", "bucket-a")
	assertField(t, entry, "requested_bucket", "bucket-b")
}

// TestUsesTrustedClientIP guards the field that makes these entries actionable:
// a browser-supplied X-Forwarded-For must never win over the Cloudflare header,
// otherwise every entry can be attributed to an address of the caller's choosing.
func TestUsesTrustedClientIP(t *testing.T) {
	entry := capture(t, map[string]string{
		"CF-Connecting-IP": "203.0.113.7",
		"X-Forwarded-For":  "1.2.3.4",
	}, func(c *http.Request) {
		AuthFailure(c, "invalid token")
	})

	assertField(t, entry, "ip", "203.0.113.7")
}

// TestNeverLogsCredentials is the load-bearing guard of this package. The
// Authorization header is present on every one of these requests and must not
// reach the log through any field, including the ones the caller controls.
func TestNeverLogsCredentials(t *testing.T) {
	const (
		generalToken = "general-token-that-must-not-be-logged"
		bucketSecret = "bucket-secret-that-must-not-be-logged"
	)

	cases := []struct {
		name   string
		header string
		emit   func(c *http.Request)
	}{
		{"general token", "Bearer " + generalToken, func(c *http.Request) {
			AuthFailure(c, "invalid token")
		}},
		{"bucket token", "Bearer bucket-a:" + bucketSecret, func(c *http.Request) {
			ScopedTokenOnOperatorRoute(c, "bucket-a")
		}},
		{"bucket denied", "Bearer bucket-a:" + bucketSecret, func(c *http.Request) {
			BucketAccessDenied(c, "bucket-a", "bucket-b")
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			previous := zlog.Logger
			zlog.Logger = zerolog.New(&buf)
			t.Cleanup(func() { zlog.Logger = previous })

			req := httptest.NewRequest("POST", "/upload", nil)
			req.Header.Set("Authorization", tc.header)
			tc.emit(req)

			out := buf.String()
			for _, secret := range []string{generalToken, bucketSecret, tc.header} {
				if strings.Contains(out, secret) {
					t.Fatalf("log entry leaks credential material: %s", out)
				}
			}
		})
	}
}
