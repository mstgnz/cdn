package service

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
)

// TestNewAwsService is a construction smoke test. NewAwsService builds the AWS
// config/credentials without making any network call, so it must return a
// non-nil service and not panic, even when AWS is unconfigured.
func TestNewAwsService(t *testing.T) {
	if NewAwsService() == nil {
		t.Fatal("NewAwsService() returned nil")
	}
}

// The upload mirror and the read fallback call S3 on contexts with no deadline,
// and the SDK's default transport waits for response headers forever. A stalled
// S3 would then hold uploads and reads open indefinitely, so the transport has to
// bound that wait itself.
func TestNewAwsServiceBoundsTheWaitForResponseHeaders(t *testing.T) {
	as, ok := NewAwsService().(*awsService)
	if !ok {
		t.Fatal("NewAwsService did not return *awsService")
	}
	// The S3 client's own options, not the config it was built from: the SDK
	// clones the transport when it builds a client, and that clone is what runs.
	httpClient := as.s3.Options().HTTPClient
	client, ok := httpClient.(*awshttp.BuildableClient)
	if !ok {
		t.Fatalf("HTTP client is %T, want *http.BuildableClient", httpClient)
	}
	if got := client.GetTransport().ResponseHeaderTimeout; got != awsResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", got, awsResponseHeaderTimeout)
	}
}

// A client per call means a transport per call, so every S3 request paid a new
// TCP and TLS handshake and left an idle connection behind for 90 s. At three
// calls per object over a backfill of millions, that is most of the run time.
func TestAwsServiceReusesOneConnectionAcrossCalls(t *testing.T) {
	var opened atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Buckets></Buckets></ListAllMyBucketsResult>`)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_REGION", "eu-central-1")
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)

	svc := NewAwsService()
	for i := 0; i < 3; i++ {
		if _, err := svc.ListBuckets(context.Background()); err != nil {
			t.Fatalf("ListBuckets call %d: %v", i+1, err)
		}
	}

	if got := opened.Load(); got != 1 {
		t.Fatalf("three calls opened %d connections, want 1", got)
	}
}

// A config that does not load used to be dropped silently, leaving every archive
// call to fail with no hint why. It is logged, and the archive stays on: off, a
// DELETE would leave the archived copy for GET to serve once it is back on.
func TestNewAwsServiceReportsAConfigThatDoesNotLoad(t *testing.T) {
	enableArchiveEnv(t)
	t.Setenv("AWS_MAX_ATTEMPTS", "not-a-number")
	var buf bytes.Buffer
	previous := zlog.Logger
	zlog.Logger = zerolog.New(&buf)
	t.Cleanup(func() { zlog.Logger = previous })

	svc := NewAwsService()

	if !strings.Contains(buf.String(), `"level":"error"`) || !strings.Contains(buf.String(), "AWS_MAX_ATTEMPTS") {
		t.Fatalf("no error line names the setting that broke the config: %s", buf.String())
	}
	if !NewArchive(svc).Enabled() {
		t.Fatal("the archive turned itself off")
	}
}

// TestAwsService_ListBuckets_Integration exercises a real (read-only) AWS call.
// It is skipped unless AWS_TEST_ENABLED=1 with valid credentials/region in the
// environment, so it never fails in CI or on machines without AWS access. The
// concrete awsService wraps the AWS SDK directly and cannot be mocked, so the
// live SDK path is the only meaningful coverage for these methods.
func TestAwsService_ListBuckets_Integration(t *testing.T) {
	if os.Getenv("AWS_TEST_ENABLED") != "1" {
		t.Skip("set AWS_TEST_ENABLED=1 with valid AWS credentials to run AWS integration tests")
	}
	svc := NewAwsService()
	if _, err := svc.ListBuckets(context.Background()); err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
}
