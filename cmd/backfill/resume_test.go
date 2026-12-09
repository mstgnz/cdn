package main

import (
	"fmt"
	"math/rand"
	"sync"
	"testing"
)

// Keys finish out of order across workers. The mark may only pass a key once
// it and every key listed before it are done, or a resume would skip one.
func TestProgressMarkOnlyPassesAContiguousPrefix(t *testing.T) {
	m := newProgressMark("")
	a := m.feed("a")
	b := m.feed("b")
	c := m.feed("c")

	m.finish(c, true)
	if got := m.position(); got != "" {
		t.Fatalf("passed %q while a and b were still running", got)
	}
	m.finish(a, true)
	if got := m.position(); got != "a" {
		t.Fatalf("position = %q, want a", got)
	}
	m.finish(b, true)
	if got := m.position(); got != "c" {
		t.Fatalf("position = %q, want c", got)
	}
}

// A failed object must be retried by the next run, so the mark stops before it
// for good, and stops recording so a long run after it cannot grow memory.
func TestProgressMarkStopsBeforeAFailure(t *testing.T) {
	m := newProgressMark("")
	a := m.feed("a")
	b := m.feed("b")
	c := m.feed("c")

	m.finish(a, true)
	m.finish(b, false)
	m.finish(c, true)
	for i := 0; i < 1000; i++ {
		m.finish(m.feed(fmt.Sprintf("z%04d", i)), true)
	}

	if got := m.position(); got != "a" {
		t.Fatalf("position = %q, want a (the last key before the failure)", got)
	}
	if !m.stalled() {
		t.Fatal("a failure did not stall the mark")
	}
	if n := m.tracked(); n != 0 {
		t.Fatalf("still tracking %d keys after stalling", n)
	}
}

// A resumed run starts after the key it was given; until something new
// finishes, that key is still the answer, never the start of the bucket.
func TestProgressMarkStartsFromTheResumedKey(t *testing.T) {
	m := newProgressMark("2024/05/x.pdf")
	if got := m.position(); got != "2024/05/x.pdf" {
		t.Fatalf("position = %q, want the resumed key", got)
	}
	m.finish(m.feed("2024/05/y.pdf"), true)
	if got := m.position(); got != "2024/05/y.pdf" {
		t.Fatalf("position = %q, want 2024/05/y.pdf", got)
	}
}

func TestProgressMarkUnderConcurrentWorkers(t *testing.T) {
	m := newProgressMark("")
	const n = 2000
	seqs := make([]int64, n)
	for i := range seqs {
		seqs[i] = m.feed(fmt.Sprintf("k%05d", i))
	}
	rand.Shuffle(n, func(i, j int) { seqs[i], seqs[j] = seqs[j], seqs[i] })

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < n; i += 8 {
				m.finish(seqs[i], true)
			}
		}(w)
	}
	wg.Wait()

	if got := m.position(); got != fmt.Sprintf("k%05d", n-1) {
		t.Fatalf("position = %q after every key finished", got)
	}
	if n := m.tracked(); n != 0 {
		t.Fatalf("%d keys left tracked after all finished", n)
	}
}

func TestParseResume(t *testing.T) {
	cases := []struct {
		in, bucket, key string
	}{
		{"bucket-a/docs/2024/1/a.jpg", "bucket-a", "docs/2024/1/a.jpg"},
		{"bucket-b/", "bucket-b", ""},
	}
	for _, tc := range cases {
		b, k, err := parseResume(tc.in)
		if err != nil || b != tc.bucket || k != tc.key {
			t.Errorf("parseResume(%q) = (%q, %q, %v), want (%q, %q)", tc.in, b, k, err, tc.bucket, tc.key)
		}
	}
	for _, bad := range []string{"", "bucket-b", "/key"} {
		if _, _, err := parseResume(bad); err == nil {
			t.Errorf("parseResume(%q) accepted", bad)
		}
	}
}

// The printed resume command is pasted into a shell, and migrated keys carry
// spaces, quotes and Turkish letters.
func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"bucket-b/a b.pdf":      `'bucket-b/a b.pdf'`,
		"bucket-b/o'neil.pdf":   `'bucket-b/o'\''neil.pdf'`,
		"bucket-b/şirket$x.pdf": `'bucket-b/şirket$x.pdf'`,
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// The token a run prints is what the next run resumes from, across buckets.
func TestResumeStateAcrossBuckets(t *testing.T) {
	var r resumeState

	first := newProgressMark("")
	r.begin("bucket-a", first)
	first.finish(first.feed("a.pdf"), true)
	if got := r.token(); got != "bucket-a/a.pdf" {
		t.Fatalf("token = %q", got)
	}
	r.end(true)

	second := newProgressMark("")
	r.begin("bucket-b", second)
	if got := r.token(); got != "bucket-b/" {
		t.Fatalf("token at the start of the next bucket = %q, want bucket-b/", got)
	}
	second.finish(second.feed("x.pdf"), true)
	r.end(false) // stopped or failed: later buckets must not move the token

	third := newProgressMark("")
	r.begin("bucket-c", third)
	third.finish(third.feed("y.jpg"), true)
	if got := r.token(); got != "bucket-b/x.pdf" {
		t.Fatalf("token = %q, want it frozen at bucket-b/x.pdf", got)
	}
}

// An unreachable bucket is begun and ended at once, with nothing fed: the
// token must stay at its start, and later buckets must not move it.
func TestResumeStateStopsAtAnUnreachableBucket(t *testing.T) {
	var r resumeState
	first := newProgressMark("")
	r.begin("bucket-a", first)
	first.finish(first.feed("a.pdf"), true)
	r.end(true)

	r.begin("bucket-b", newProgressMark(""))
	r.end(false)

	third := newProgressMark("")
	r.begin("bucket-c", third)
	third.finish(third.feed("y.jpg"), true)
	r.end(true)
	r.finishAll()

	if got := r.token(); got != "bucket-b/" {
		t.Fatalf("token = %q, want bucket-b/ so the next run starts the unreachable bucket from its beginning", got)
	}
}

func TestResumeStateCompleteHasNoToken(t *testing.T) {
	var r resumeState
	m := newProgressMark("")
	r.begin("bucket-b", m)
	m.finish(m.feed("x.pdf"), true)
	r.end(true)
	r.finishAll()
	if got := r.token(); got != "" {
		t.Fatalf("a complete run printed a resume token %q", got)
	}
}
