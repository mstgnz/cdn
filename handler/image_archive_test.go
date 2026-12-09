package handler

import (
	"testing"

	"github.com/mstgnz/cdn/service"
)

type stubQueue struct {
	status service.MirrorStatus
	got    []string
}

func (q *stubQueue) Enqueue(bucket, key string) service.MirrorStatus {
	q.got = append(q.got, bucket+"/"+key)
	return q.status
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
			if len(q.got) != 1 || q.got[0] != "photos/a.jpg" {
				t.Fatalf("enqueued %v, want [photos/a.jpg]", q.got)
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
