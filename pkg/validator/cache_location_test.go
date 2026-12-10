package validator

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// cachedReadLocation matches the cached read path of the example host nginx in
// cdn.conf: one case-insensitive location over a list of extensions.
var cachedReadLocation = regexp.MustCompile(`(?m)^\s*location ~\* \\\.\(([a-z0-9|]+)\)\$ \{`)

// An uploadable extension missing from that list falls through to `location /`,
// which has no proxy_cache and no expires: every view of the file reaches the
// API, and once it is archived, S3.
func TestEveryUploadableExtensionIsCachedByTheExampleNginx(t *testing.T) {
	conf, err := os.ReadFile(filepath.Join("..", "..", "cdn.conf"))
	if err != nil {
		t.Fatalf("read cdn.conf: %v", err)
	}
	matches := cachedReadLocation.FindAllSubmatch(conf, -1)
	if len(matches) != 1 {
		t.Fatalf("cdn.conf has %d cached read locations, want exactly 1", len(matches))
	}
	cached := map[string]bool{}
	for ext := range strings.SplitSeq(string(matches[0][1]), "|") {
		cached["."+ext] = true
	}

	if len(AllowedFileFormats) < 25 {
		t.Fatalf("walked %d allowed extensions, want at least 25", len(AllowedFileFormats))
	}
	for ext := range AllowedFileFormats {
		if !cached[ext] {
			t.Errorf("%s is uploadable but cdn.conf does not cache it", ext)
		}
	}
}
