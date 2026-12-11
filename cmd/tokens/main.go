// Command tokens edits the bucket-scoped token file (config/tokens.json).
//
// The service reads that file once at boot and refuses to start when it is
// invalid, so a hand edit with a typo takes the CDN down at the next restart.
// This tool applies the same rules as boot (config.ValidateTokenFile) before
// and after every change, and never writes a file that would fail them.
//
// # Usage
//
//	tokens [-file path] add    -bucket name [-label text] [-expires RFC3339]
//	tokens [-file path] rotate -bucket name [-label text] [-expires RFC3339]
//	tokens [-file path] remove -bucket name
//	tokens [-file path] list
//	tokens [-file path] check
//
// add and rotate print the new credential once, on stdout, as
// "<bucket>:<secret>": the exact value a caller sends after "Bearer ". Nothing
// else goes to stdout, so it can be captured on its own. list never prints a
// secret. The service only sees a change after a restart.
//
// On rotate, -label and -expires keep the current values when omitted; passing
// -expires "" removes the expiry.
//
// Unknown top-level keys such as "_comment" are kept. Unknown keys inside an
// entry are not: the service ignores them, and so does this tool.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mstgnz/cdn/pkg/bucket"
	"github.com/mstgnz/cdn/pkg/config"
)

// secretBytes is the random length of a generated secret; hex doubles it to 64
// characters, well above config.MinBucketTokenLength.
const secretBytes = 32

// newFileMode is the mode of a token file this tool creates. An existing file
// keeps its own mode.
const newFileMode os.FileMode = 0o600

// errUsage marks a command-line mistake, answered with exit code 2.
var errUsage = errors.New("usage")

func main() {
	err := run(os.Args[1:], os.Stdout, os.Stderr, time.Now(), rand.Reader)
	switch {
	case err == nil:
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, "tokens:", err)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "tokens:", err)
		os.Exit(1)
	}
}

// run is main without the process: the clock and the random source are
// injected so tests can pin expiry and the generated secret.
func run(args []string, stdout, stderr io.Writer, now time.Time, random io.Reader) error {
	global := flag.NewFlagSet("tokens", flag.ContinueOnError)
	global.SetOutput(stderr)
	defaultFile := os.Getenv("TOKENS_FILE")
	if defaultFile == "" {
		defaultFile = "config/tokens.json"
	}
	file := global.String("file", defaultFile, "token file to edit (default: $TOKENS_FILE, else config/tokens.json)")
	if err := global.Parse(args); err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if global.NArg() == 0 {
		return fmt.Errorf("%w: a command is required: add, rotate, remove, list or check", errUsage)
	}

	cmd, rest := global.Arg(0), global.Args()[1:]
	switch cmd {
	case "add", "rotate", "remove":
		return runEdit(cmd, rest, *file, stdout, stderr, now, random)
	case "list":
		if len(rest) > 0 {
			return fmt.Errorf("%w: list takes no arguments", errUsage)
		}
		return runList(*file, stdout, now)
	case "check":
		if len(rest) > 0 {
			return fmt.Errorf("%w: check takes no arguments", errUsage)
		}
		return runCheck(*file, stderr)
	default:
		return fmt.Errorf("%w: unknown command %q: use add, rotate, remove, list or check", errUsage, cmd)
	}
}

// editFlags are the flags of add, rotate and remove. set records which were
// given, so rotate can tell "keep the label" from "clear the label".
type editFlags struct {
	bucket, label, expires string
	set                    map[string]bool
}

func parseEditFlags(cmd string, args []string, stderr io.Writer) (editFlags, error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var f editFlags
	fs.StringVar(&f.bucket, "bucket", "", "bucket the token is scoped to")
	if cmd != "remove" {
		fs.StringVar(&f.label, "label", "", "free-text note on who uses the token")
		fs.StringVar(&f.expires, "expires", "", "RFC 3339 expiry such as 2027-06-30T00:00:00Z; empty means never")
	}
	if err := fs.Parse(args); err != nil {
		return f, fmt.Errorf("%w: %v", errUsage, err)
	}
	if fs.NArg() > 0 {
		return f, fmt.Errorf("%w: unexpected argument %q", errUsage, fs.Arg(0))
	}
	f.set = map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })

	// Validated as given, the way pkg/bucket wants it: a padded name is a typo.
	if err := bucket.Validate(f.bucket); err != nil {
		return f, fmt.Errorf("%w: -bucket: %v", errUsage, err)
	}
	return f, nil
}

func runEdit(cmd string, args []string, path string, stdout, stderr io.Writer, now time.Time, random io.Reader) error {
	f, err := parseEditFlags(cmd, args, stderr)
	if err != nil {
		return err
	}
	if f.set["expires"] && f.expires != "" {
		at, parseErr := time.Parse(time.RFC3339, f.expires)
		if parseErr != nil {
			return fmt.Errorf("%w: -expires must be an RFC 3339 timestamp such as 2027-06-30T00:00:00Z", errUsage)
		}
		if !now.Before(at) {
			return fmt.Errorf("%w: -expires %s is not in the future", errUsage, f.expires)
		}
	}

	unlock, err := lockDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer unlock()

	doc, err := readDoc(path)
	if err != nil {
		return err
	}

	idx := doc.find(f.bucket)
	var secret string
	switch cmd {
	case "add":
		if idx >= 0 {
			return fmt.Errorf("bucket %q already has a token; use rotate to replace it", f.bucket)
		}
		if secret, err = newSecret(random); err != nil {
			return err
		}
		doc.buckets = append(doc.buckets, config.BucketToken{
			Bucket: f.bucket, Token: secret, Label: f.label, ExpiresAt: f.expires,
		})
	case "rotate":
		if idx < 0 {
			return fmt.Errorf("bucket %q has no token; use add to create one", f.bucket)
		}
		entry := &doc.buckets[idx]
		if f.set["label"] {
			entry.Label = f.label
		}
		if f.set["expires"] {
			entry.ExpiresAt = f.expires
		} else if expired(entry.ExpiresAt, now) {
			// A rotated token that is dead on arrival would look like a fix and
			// still fail every caller.
			return fmt.Errorf("the token for bucket %q expired at %s; pass a new -expires, or -expires \"\" for none", f.bucket, entry.ExpiresAt)
		}
		if secret, err = newSecret(random); err != nil {
			return err
		}
		entry.Token = secret
	case "remove":
		if idx < 0 {
			return fmt.Errorf("bucket %q has no token", f.bucket)
		}
		doc.buckets = append(doc.buckets[:idx], doc.buckets[idx+1:]...)
	}

	err = writeDoc(path, doc)
	if err != nil && !errors.Is(err, errNotDurable) {
		return err
	}
	if err != nil {
		fmt.Fprintf(stderr, "warning: %v; the change is in place, check the file after a crash\n", err)
	}

	if secret != "" {
		fmt.Fprintf(stdout, "%s:%s\n", f.bucket, secret)
		fmt.Fprintln(stderr, "Shown once: store it in the caller's secret store now.")
	}
	fmt.Fprintf(stderr, "%s: bucket %q in %s. Restart the service to apply it; the file is read at boot.\n", pastTense(cmd), f.bucket, path)
	return nil
}

func pastTense(cmd string) string {
	switch cmd {
	case "add":
		return "added"
	case "rotate":
		return "rotated"
	default:
		return "removed"
	}
}

func runList(path string, stdout io.Writer, now time.Time) error {
	doc, err := readDoc(path)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "BUCKET\tLABEL\tEXPIRES\tSTATUS")
	for _, e := range doc.buckets {
		expires, status := "never", "active"
		if strings.TrimSpace(e.ExpiresAt) != "" {
			expires = strings.TrimSpace(e.ExpiresAt)
		}
		if expired(e.ExpiresAt, now) {
			status = "expired"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", strings.TrimSpace(e.Bucket), e.Label, expires, status)
	}
	return w.Flush()
}

func runCheck(path string, stderr io.Writer) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "ok: %s does not exist; the service boots with the general TOKEN only\n", path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	n, err := config.ValidateTokenFile(path, raw)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "ok: %s defines %d bucket token(s)\n", path, n)
	return nil
}

// expired reports whether a stored expires_at has passed. Only called on a
// file that already validated, so an unparseable value cannot reach it.
func expired(expiresAt string, now time.Time) bool {
	raw := strings.TrimSpace(expiresAt)
	if raw == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339, raw)
	return err == nil && !now.Before(at)
}

func newSecret(random io.Reader) (string, error) {
	b := make([]byte, secretBytes)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// tokenDoc is the token file split into its entries and every other top-level
// key, which is written back unchanged.
type tokenDoc struct {
	exists  bool
	raw     []byte
	info    os.FileInfo
	extra   map[string]json.RawMessage
	buckets []config.BucketToken
}

func (d *tokenDoc) find(name string) int {
	for i, e := range d.buckets {
		if strings.TrimSpace(e.Bucket) == name {
			return i
		}
	}
	return -1
}

// readDoc loads the file and refuses one the service would refuse: editing an
// invalid file would hide the original mistake under a new one.
func readDoc(path string) (*tokenDoc, error) {
	doc := &tokenDoc{extra: map[string]json.RawMessage{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if doc.info, err = os.Stat(path); err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	doc.exists, doc.raw = true, raw

	if _, err := config.ValidateTokenFile(path, raw); err != nil {
		return nil, fmt.Errorf("%w; fix it by hand first (run check to see it again)", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc.extra); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	// Boot matches "buckets" case-insensitively. A "Buckets" key kept as an
	// unknown key would be written next to a new "buckets" and one of the two
	// lists silently dropped at boot.
	for k := range doc.extra {
		if k != "buckets" && strings.EqualFold(k, "buckets") {
			return nil, fmt.Errorf("%s: rename the key %q to \"buckets\" by hand first", path, k)
		}
	}
	if list, ok := doc.extra["buckets"]; ok {
		if err := json.Unmarshal(list, &doc.buckets); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		delete(doc.extra, "buckets")
	}
	return doc, nil
}

// writeDoc validates the new content, keeps the previous file as a backup, and
// replaces the file atomically: a crash leaves either the old or the new file,
// never half of one.
func writeDoc(path string, doc *tokenDoc) error {
	buckets := doc.buckets
	if buckets == nil {
		buckets = []config.BucketToken{}
	}
	list, err := json.Marshal(buckets)
	if err != nil {
		return fmt.Errorf("encode entries: %w", err)
	}
	out := make(map[string]json.RawMessage, len(doc.extra)+1)
	maps.Copy(out, doc.extra)
	out["buckets"] = list
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode token file: %w", err)
	}
	body = append(body, '\n')

	n, err := config.ValidateTokenFile(path, body)
	if err != nil {
		return fmt.Errorf("refusing to write a file the service would reject: %w", err)
	}
	// Valid is not enough: boot must also see every entry this tool meant to write.
	if n != len(buckets) {
		return fmt.Errorf("refusing to write: boot would load %d entries, the edit has %d", n, len(buckets))
	}

	dir := filepath.Dir(path)
	mode, uid, gid, err := targetOwnership(dir, doc)
	if err != nil {
		return err
	}

	if doc.exists {
		if err := writeFileSynced(backupPath(path), doc.raw, newFileMode, uid, gid); err != nil {
			return fmt.Errorf("write backup: %w", err)
		}
	}

	// The name matches the config/tokens-*.json ignore rules, so a temp file left
	// by a killed run is never committed or copied into an image.
	tmp, err := os.CreateTemp(dir, "tokens-tmp-*.json")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := fillAndClose(tmp, body, mode, uid, gid); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	committed = true
	// The new file is live from the rename on; a failure after it must not read
	// as "nothing changed", or a rotated secret would never be shown.
	if err := syncDirFn(dir); err != nil {
		return fmt.Errorf("%w: %v", errNotDurable, err)
	}
	return nil
}

// errNotDurable means the file was replaced but its directory entry may not
// survive a crash. The change is in place, so the caller still reports it.
var errNotDurable = errors.New("file replaced, but syncing its directory failed")

// syncDirFn is syncDir, replaceable in tests.
var syncDirFn = syncDir

// backupPath is tokens.json -> tokens-backup.json, which the existing
// config/tokens-*.json rules keep out of git and of the image.
func backupPath(path string) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "-backup" + ext
}

// targetOwnership keeps an existing file's mode and owner. A new file is 0600;
// created as root (the container case) it goes to the directory's owner, so the
// operator on the host can still read it without sudo.
func targetOwnership(dir string, doc *tokenDoc) (os.FileMode, int, int, error) {
	if doc.exists {
		st, ok := doc.info.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, -1, -1, errors.New("cannot read the token file's owner on this platform")
		}
		return doc.info.Mode().Perm(), int(st.Uid), int(st.Gid), nil
	}
	if os.Geteuid() != 0 {
		return newFileMode, -1, -1, nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return 0, -1, -1, fmt.Errorf("stat %s: %w", dir, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, -1, -1, errors.New("cannot read the directory's owner on this platform")
	}
	return newFileMode, int(st.Uid), int(st.Gid), nil
}

func writeFileSynced(path string, body []byte, mode os.FileMode, uid, gid int) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	return fillAndClose(f, body, mode, uid, gid)
}

// fillAndClose writes body, sets mode and owner, and syncs before closing. The
// mode is set explicitly because the create mode passes through the umask and
// does not apply to a file that already existed.
func fillAndClose(f *os.File, body []byte, mode os.FileMode, uid, gid int) error {
	name := f.Name()
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	if err := chownIfNeeded(f, uid, gid); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	return nil
}

// chownIfNeeded only calls chown when the owner differs, so a non-root operator
// editing their own file never needs the privilege.
func chownIfNeeded(f *os.File, uid, gid int) error {
	if uid < 0 {
		return nil
	}
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", f.Name(), err)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid && int(st.Gid) == gid {
		return nil
	}
	if err := f.Chown(uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", f.Name(), err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// lockDir takes an exclusive flock on the directory that holds the token file,
// so two operators editing at once cannot lose each other's change. The
// directory, not the file, is locked because the file is replaced by rename.
func lockDir(dir string) (func(), error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return func() {
		_ = syscall.Flock(int(d.Fd()), syscall.LOCK_UN)
		_ = d.Close()
	}, nil
}
