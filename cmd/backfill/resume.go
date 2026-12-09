package main

import (
	"errors"
	"strings"
	"sync"
)

// progressMark tracks how far one bucket's listing is done without a gap.
// Keys are fed in listing order (lexical, which is what StartAfter resumes from)
// and finish in any order across workers. The position is the last key such
// that it and every key fed before it finished successfully.
type progressMark struct {
	// mu guards every field below: workers finish keys while the feeder and the
	// progress printer read the position.
	mu sync.Mutex

	fed  int64 // sequence number the next fed key gets
	next int64 // lowest sequence the position has not passed

	pending map[int64]string // fed, not yet passed
	done    map[int64]bool   // finished, waiting for an earlier key

	pos    string
	halted bool // a failure: the position never moves again in this run
}

func newProgressMark(startAfter string) *progressMark {
	return &progressMark{
		pending: map[int64]string{},
		done:    map[int64]bool{},
		pos:     startAfter,
	}
}

func (m *progressMark) feed(key string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	seq := m.fed
	m.fed++
	if !m.halted {
		m.pending[seq] = key
	}
	return seq
}

// finish records one key. A failure freezes the position before it, so the
// next run retries it, and drops all tracking so the rest of a long run cannot
// grow memory.
func (m *progressMark) finish(seq int64, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.halted {
		return
	}
	if !ok {
		m.haltLocked()
		return
	}
	m.done[seq] = true
	for m.done[m.next] {
		m.pos = m.pending[m.next]
		delete(m.done, m.next)
		delete(m.pending, m.next)
		m.next++
	}
}

// stall freezes the position for a failure that has no single key (a listing
// error).
func (m *progressMark) stall() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.haltLocked()
}

func (m *progressMark) haltLocked() {
	m.halted = true
	m.pending = nil
	m.done = nil
}

func (m *progressMark) position() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pos
}

func (m *progressMark) stalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.halted
}

func (m *progressMark) tracked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending) + len(m.done)
}

// resumeState is where the next run continues: the first bucket of this run
// that did not complete, at its mark. Buckets run one after another; once one
// ends incomplete, later buckets cannot move the token.
type resumeState struct {
	// mu guards the fields below against the progress printer.
	mu       sync.Mutex
	bucket   string
	mark     *progressMark
	frozen   bool
	complete bool
}

func (r *resumeState) begin(bucket string, mark *progressMark) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frozen {
		return
	}
	r.bucket, r.mark = bucket, mark
}

func (r *resumeState) end(complete bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !complete {
		r.frozen = true
	}
}

// finishAll marks the run complete when no bucket was left incomplete.
func (r *resumeState) finishAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.frozen {
		r.complete = true
	}
}

// token is the -resume value for the next run; empty when there is nothing
// left to resume.
func (r *resumeState) token() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.complete || r.mark == nil {
		return ""
	}
	return r.bucket + "/" + r.mark.position()
}

// parseResume splits "<bucket>/<key>". An empty key means the start of the
// bucket.
func parseResume(s string) (bucket, key string, err error) {
	bucket, key, found := strings.Cut(s, "/")
	if !found || bucket == "" {
		return "", "", errors.New("-resume wants <bucket>/<key> as printed by an earlier run")
	}
	return bucket, key, nil
}

// shellQuote makes a value safe to paste into a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
