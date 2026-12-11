package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mstgnz/cdn/pkg/config"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// fixedSecret is an invented 32-character secret, never a real credential.
const fixedSecret = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type result struct {
	stdout, stderr string
	err            error
}

func runIn(t *testing.T, path string, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(append([]string{"-file", path}, args...), &out, &errOut, now, rand.Reader)
	return result{out.String(), errOut.String(), err}
}

func tokenPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "tokens.json")
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readEntries(t *testing.T, path string) []config.BucketToken {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg config.TokenConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return cfg.Buckets
}

// credential splits the stdout of add or rotate into bucket and secret.
func credential(t *testing.T, stdout string) (string, string) {
	t.Helper()
	name, secret, ok := strings.Cut(strings.TrimSpace(stdout), ":")
	if !ok || strings.Contains(stdout, "\n\n") || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("stdout must be exactly one <bucket>:<secret> line, got %q", stdout)
	}
	return name, secret
}

func TestAddCreatesAFileTheServiceAccepts(t *testing.T) {
	path := tokenPath(t)

	r := runIn(t, path, "add", "-bucket", "tedarik", "-label", "supply app", "-expires", "2027-06-30T00:00:00Z")
	if r.err != nil {
		t.Fatalf("add: %v (stderr %q)", r.err, r.stderr)
	}
	name, secret := credential(t, r.stdout)
	if name != "tedarik" || len(secret) != 2*secretBytes {
		t.Fatalf("credential = %q with a %d-char secret, want tedarik with %d", name, len(secret), 2*secretBytes)
	}

	n, err := config.LoadBucketTokens(path)
	t.Cleanup(func() { _, _ = config.LoadBucketTokens(filepath.Join(t.TempDir(), "none.json")) })
	if err != nil || n != 1 {
		t.Fatalf("LoadBucketTokens = %d, %v; want 1, nil", n, err)
	}
	if !config.BucketTokenMatchesAt("tedarik", secret, now) {
		t.Fatal("the service does not accept the secret the tool printed")
	}

	entries := readEntries(t, path)
	if entries[0].Label != "supply app" || entries[0].ExpiresAt != "2027-06-30T00:00:00Z" {
		t.Fatalf("entry = %+v", entries[0])
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != newFileMode {
		t.Fatalf("new file mode = %v, want %v", info.Mode().Perm(), newFileMode)
	}
	if _, err := os.Stat(backupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a new file has nothing to back up, but a backup exists (err %v)", err)
	}
}

func TestAddRefusesAnExistingBucket(t *testing.T) {
	path := tokenPath(t)
	if r := runIn(t, path, "add", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	before, _ := os.ReadFile(path)

	r := runIn(t, path, "add", "-bucket", "tedarik")
	if r.err == nil || !strings.Contains(r.err.Error(), "use rotate") {
		t.Fatalf("second add err = %v, want a pointer to rotate", r.err)
	}
	if r.stdout != "" {
		t.Fatalf("a refused add printed a credential: %q", r.stdout)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("a refused add changed the file")
	}
}

func TestRotateReplacesOnlyTheSecret(t *testing.T) {
	path := tokenPath(t)
	first := runIn(t, path, "add", "-bucket", "tedarik", "-label", "supply app", "-expires", "2027-06-30T00:00:00Z")
	if first.err != nil {
		t.Fatal(first.err)
	}
	_, oldSecret := credential(t, first.stdout)
	if r := runIn(t, path, "add", "-bucket", "tramer"); r.err != nil {
		t.Fatal(r.err)
	}
	otherBefore := readEntries(t, path)[1]

	r := runIn(t, path, "rotate", "-bucket", "tedarik")
	if r.err != nil {
		t.Fatal(r.err)
	}
	_, newSecret := credential(t, r.stdout)
	if newSecret == oldSecret {
		t.Fatal("rotate kept the old secret")
	}

	entries := readEntries(t, path)
	if entries[0].Token != newSecret || entries[0].Label != "supply app" || entries[0].ExpiresAt != "2027-06-30T00:00:00Z" {
		t.Fatalf("rotated entry = %+v; label and expiry must be kept", entries[0])
	}
	if entries[1] != otherBefore {
		t.Fatalf("rotate touched another bucket: %+v -> %+v", otherBefore, entries[1])
	}

	backup := readEntries(t, backupPath(path))
	if backup[0].Token != oldSecret {
		t.Fatal("the backup does not hold the file as it was before the rotate")
	}
}

func TestRotateCanChangeOrClearLabelAndExpiry(t *testing.T) {
	path := tokenPath(t)
	if r := runIn(t, path, "add", "-bucket", "tedarik", "-label", "old", "-expires", "2027-06-30T00:00:00Z"); r.err != nil {
		t.Fatal(r.err)
	}
	if r := runIn(t, path, "rotate", "-bucket", "tedarik", "-label", "", "-expires", ""); r.err != nil {
		t.Fatal(r.err)
	}
	e := readEntries(t, path)[0]
	if e.Label != "" || e.ExpiresAt != "" {
		t.Fatalf("entry = %+v; -label \"\" and -expires \"\" must clear both", e)
	}
}

func TestRotateRefusesAnExpiredTokenWithoutANewExpiry(t *testing.T) {
	path := tokenPath(t)
	writeFile(t, path, fmt.Sprintf(`{"buckets":[{"bucket":"tedarik","token":%q,"expires_at":"2026-01-01T00:00:00Z"}]}`, fixedSecret))

	r := runIn(t, path, "rotate", "-bucket", "tedarik")
	if r.err == nil || !strings.Contains(r.err.Error(), "expired") {
		t.Fatalf("err = %v, want an expired refusal", r.err)
	}
	if r.stdout != "" {
		t.Fatalf("a refused rotate printed a credential: %q", r.stdout)
	}

	if r := runIn(t, path, "rotate", "-bucket", "tedarik", "-expires", "2027-06-30T00:00:00Z"); r.err != nil {
		t.Fatalf("rotate with a new expiry: %v", r.err)
	}
}

func TestRemove(t *testing.T) {
	path := tokenPath(t)
	for _, b := range []string{"tedarik", "tramer"} {
		if r := runIn(t, path, "add", "-bucket", b); r.err != nil {
			t.Fatal(r.err)
		}
	}
	if r := runIn(t, path, "remove", "-bucket", "tedarik"); r.err != nil || r.stdout != "" {
		t.Fatalf("remove: err %v, stdout %q", r.err, r.stdout)
	}
	entries := readEntries(t, path)
	if len(entries) != 1 || entries[0].Bucket != "tramer" {
		t.Fatalf("entries = %+v, want only tramer", entries)
	}
	if r := runIn(t, path, "remove", "-bucket", "tedarik"); r.err == nil {
		t.Fatal("removing an absent bucket must fail")
	}
	if r := runIn(t, path, "remove", "-bucket", "tramer"); r.err != nil {
		t.Fatal(r.err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"buckets": []`) {
		t.Fatalf("an emptied file must keep an empty list, got %s", raw)
	}
}

func TestListNeverPrintsASecret(t *testing.T) {
	path := tokenPath(t)
	writeFile(t, path, fmt.Sprintf(`{"buckets":[
		{"bucket":"tedarik","token":%q,"label":"supply app"},
		{"bucket":"tramer","token":%q,"expires_at":"2026-01-01T00:00:00Z"}]}`, fixedSecret, strings.Repeat("b", 40)))

	r := runIn(t, path, "list")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if strings.Contains(r.stdout, fixedSecret) || strings.Contains(r.stdout, strings.Repeat("b", 40)) {
		t.Fatalf("list printed a secret:\n%s", r.stdout)
	}
	for _, want := range []string{"tedarik", "supply app", "never", "active", "tramer", "2026-01-01T00:00:00Z", "expired"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("list output lacks %q:\n%s", want, r.stdout)
		}
	}
}

func TestEditKeepsUnknownTopLevelKeys(t *testing.T) {
	path := tokenPath(t)
	writeFile(t, path, `{"_comment":["kept as written"],"buckets":[]}`)

	if r := runIn(t, path, "add", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	var doc struct {
		Comment []string `json:"_comment"`
	}
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Comment) != 1 || doc.Comment[0] != "kept as written" {
		t.Fatalf("_comment = %q", doc.Comment)
	}
}

func TestEditRefusesAFileTheServiceWouldReject(t *testing.T) {
	cases := map[string]string{
		"bad json":    `{"buckets":[`,
		"short token": `{"buckets":[{"bucket":"tedarik","token":"short"}]}`,
		"template":    `{"buckets":[{"bucket":"example-bucket","token":"REPLACE_ME"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := tokenPath(t)
			writeFile(t, path, body)

			for _, args := range [][]string{{"add", "-bucket", "tramer"}, {"list"}, {"check"}} {
				if r := runIn(t, path, args...); r.err == nil {
					t.Fatalf("%v accepted an invalid file", args)
				}
			}
			raw, _ := os.ReadFile(path)
			if string(raw) != body {
				t.Fatal("the invalid file was changed")
			}
			if _, err := os.Stat(backupPath(path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused edit wrote a backup")
			}
		})
	}
}

func TestEditKeepsTheExistingMode(t *testing.T) {
	path := tokenPath(t)
	writeFile(t, path, `{"buckets":[]}`)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if r := runIn(t, path, "add", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, want the original 0640", info.Mode().Perm())
	}
	backup, err := os.Stat(backupPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if backup.Mode().Perm() != newFileMode {
		t.Fatalf("backup mode = %v, want %v: it holds secrets", backup.Mode().Perm(), newFileMode)
	}
}

func TestEditLeavesNoTempFiles(t *testing.T) {
	path := tokenPath(t)
	if r := runIn(t, path, "add", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	if r := runIn(t, path, "rotate", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	names, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n.Name() != "tokens.json" && n.Name() != "tokens-backup.json" {
			t.Fatalf("unexpected file left behind: %s", n.Name())
		}
	}
}

// Every add holds the directory lock across read, change and write, so N
// concurrent adds of different buckets must all survive.
func TestConcurrentAddsLoseNothing(t *testing.T) {
	path := tokenPath(t)
	const n = 16

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out, errOut bytes.Buffer
			if err := run([]string{"-file", path, "add", "-bucket", fmt.Sprintf("bucket-%02d", i)}, &out, &errOut, now, rand.Reader); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent add: %v", err)
	}

	if got := len(readEntries(t, path)); got != n {
		t.Fatalf("file holds %d entries after %d concurrent adds", got, n)
	}
}

func TestUsageErrors(t *testing.T) {
	path := tokenPath(t)
	cases := [][]string{
		{},
		{"nope"},
		{"add"},
		{"add", "-bucket", "Bad_Name"},
		{"add", "-bucket", " tedarik"},
		{"add", "-bucket", "tedarik", "-expires", "2027-06-30"},
		{"add", "-bucket", "tedarik", "-expires", "2026-01-01T00:00:00Z"},
		{"add", "-bucket", "tedarik", "extra"},
		{"remove", "-bucket", "tedarik", "-label", "x"},
		{"list", "extra"},
	}
	for _, args := range cases {
		r := runIn(t, path, args...)
		if !errors.Is(r.err, errUsage) {
			t.Errorf("%v: err = %v, want a usage error", args, r.err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a usage error created the file")
	}
}

func TestCheck(t *testing.T) {
	path := tokenPath(t)
	if r := runIn(t, path, "check"); r.err != nil || !strings.Contains(r.stderr, "does not exist") {
		t.Fatalf("missing file: err %v, stderr %q", r.err, r.stderr)
	}
	writeFile(t, path, fmt.Sprintf(`{"buckets":[{"bucket":"tedarik","token":%q}]}`, fixedSecret))
	r := runIn(t, path, "check")
	if r.err != nil || !strings.Contains(r.stderr, "1 bucket token") {
		t.Fatalf("valid file: err %v, stderr %q", r.err, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, fixedSecret) {
		t.Fatal("check printed a secret")
	}
}

func TestDefaultFileComesFromTOKENS_FILE(t *testing.T) {
	path := tokenPath(t)
	t.Setenv("TOKENS_FILE", path)
	var out, errOut bytes.Buffer
	if err := run([]string{"add", "-bucket", "tedarik"}, &out, &errOut, now, rand.Reader); err != nil {
		t.Fatal(err)
	}
	if len(readEntries(t, path)) != 1 {
		t.Fatal("TOKENS_FILE was not used as the default file")
	}
}

// Once the rename lands the new secret is live; a failure after it must still
// show the credential, or nobody would hold the token now in force.
func TestFailureAfterRenameStillPrintsTheCredential(t *testing.T) {
	path := tokenPath(t)
	if r := runIn(t, path, "add", "-bucket", "tedarik"); r.err != nil {
		t.Fatal(r.err)
	}
	syncDirFn = func(string) error { return errors.New("injected dir sync failure") }
	t.Cleanup(func() { syncDirFn = syncDir })

	r := runIn(t, path, "rotate", "-bucket", "tedarik")
	if r.err != nil {
		t.Fatalf("rotate err = %v; the change is in place, so it must succeed with a warning", r.err)
	}
	_, secret := credential(t, r.stdout)
	if readEntries(t, path)[0].Token != secret {
		t.Fatal("the printed secret is not the one in the file")
	}
	if !strings.Contains(r.stderr, "warning") || !strings.Contains(r.stderr, "injected dir sync failure") {
		t.Fatalf("stderr = %q, want the sync failure as a warning", r.stderr)
	}
}

func TestSecretOnlyOnStdout(t *testing.T) {
	path := tokenPath(t)
	for _, args := range [][]string{{"add", "-bucket", "tedarik"}, {"rotate", "-bucket", "tedarik"}} {
		r := runIn(t, path, args...)
		if r.err != nil {
			t.Fatal(r.err)
		}
		_, secret := credential(t, r.stdout)
		if strings.Contains(r.stderr, secret) {
			t.Fatalf("%v printed the secret on stderr", args)
		}
	}
}

// Boot reads "Buckets" as "buckets"; editing such a file would write both keys
// and lose one list at boot, so the tool refuses it.
func TestEditRefusesACaseVariantBucketsKey(t *testing.T) {
	path := tokenPath(t)
	body := fmt.Sprintf(`{"Buckets":[{"bucket":"tedarik","token":%q}]}`, fixedSecret)
	writeFile(t, path, body)
	if n, err := config.ValidateTokenFile(path, []byte(body)); err != nil || n != 1 {
		t.Fatalf("precondition: boot must accept the file, got %d, %v", n, err)
	}

	r := runIn(t, path, "add", "-bucket", "tramer")
	if r.err == nil || !strings.Contains(r.err.Error(), `"Buckets"`) {
		t.Fatalf("err = %v, want a refusal naming the key", r.err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != body {
		t.Fatal("the file was changed")
	}
}

func TestBackupPath(t *testing.T) {
	if got := backupPath("config/tokens.json"); got != "config/tokens-backup.json" {
		t.Fatalf("backupPath = %q", got)
	}
}
