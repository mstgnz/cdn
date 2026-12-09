package main

import (
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// The range is half-open, so two runs that share a boundary date (pre-2026,
// then the first half of 2026) neither skip nor repeat an object.
func TestWindowIsHalfOpenInUTC(t *testing.T) {
	w, err := newWindow("2026-01-01", "2026-07-01")
	if err != nil {
		t.Fatalf("newWindow: %v", err)
	}

	cases := []struct {
		modified time.Time
		want     bool
	}{
		{day("2025-12-31").Add(23*time.Hour + 59*time.Minute), false},
		{day("2026-01-01"), true},
		{day("2026-06-30").Add(23 * time.Hour), true},
		{day("2026-07-01"), false},
		// 2026-07-01 00:30 in Istanbul is still June 30 in UTC.
		{time.Date(2026, 7, 1, 0, 30, 0, 0, time.FixedZone("TRT", 3*3600)), true},
	}
	for _, tc := range cases {
		if got := w.contains(tc.modified); got != tc.want {
			t.Errorf("contains(%s) = %v, want %v", tc.modified, got, tc.want)
		}
	}
}

func TestWindowOpenEnds(t *testing.T) {
	before, _ := newWindow("", "2026-01-01")
	if !before.contains(day("2025-05-28")) || before.contains(day("2026-01-01")) {
		t.Error("-before alone must take everything earlier and nothing from the date on")
	}

	since, _ := newWindow("2026-12-02", "")
	if since.contains(day("2026-12-01")) || !since.contains(day("2026-12-09")) {
		t.Error("-since alone must take the date and everything after")
	}

	all, _ := newWindow("", "")
	if !all.contains(time.Time{}) || !all.contains(day("2030-01-01")) {
		t.Error("no bounds must take everything")
	}
}

func TestWindowRejectsBadInput(t *testing.T) {
	for _, tc := range [][2]string{
		{"2026-07-01", "2026-01-01"}, // reversed
		{"2026-01-01", "2026-01-01"}, // empty
		{"01.01.2026", ""},
		{"", "2026-13-01"},
	} {
		if _, err := newWindow(tc[0], tc[1]); err == nil {
			t.Errorf("newWindow(%q, %q) accepted", tc[0], tc[1])
		}
	}
}
