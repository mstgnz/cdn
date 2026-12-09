package main

import (
	"errors"
	"fmt"
	"time"
)

// dayLayout is the only date format the flags accept; dates are UTC days.
const dayLayout = "2006-01-02"

// window selects objects by LastModified: since <= modified < before, either end
// open. Half-open, so consecutive ranges share a boundary without overlap.
type window struct {
	since, before time.Time
}

func newWindow(since, before string) (window, error) {
	var w window
	var err error
	if since != "" {
		if w.since, err = time.Parse(dayLayout, since); err != nil {
			return window{}, fmt.Errorf("-since %q: want YYYY-MM-DD: %w", since, err)
		}
	}
	if before != "" {
		if w.before, err = time.Parse(dayLayout, before); err != nil {
			return window{}, fmt.Errorf("-before %q: want YYYY-MM-DD: %w", before, err)
		}
	}
	if !w.since.IsZero() && !w.before.IsZero() && !w.since.Before(w.before) {
		return window{}, errors.New("-since must be earlier than -before")
	}
	return w, nil
}

func (w window) contains(modified time.Time) bool {
	if !w.since.IsZero() && modified.Before(w.since) {
		return false
	}
	if !w.before.IsZero() && !modified.Before(w.before) {
		return false
	}
	return true
}

func (w window) String() string {
	switch {
	case w.since.IsZero() && w.before.IsZero():
		return "all dates"
	case w.since.IsZero():
		return "modified before " + w.before.Format(dayLayout) + " UTC"
	case w.before.IsZero():
		return "modified on or after " + w.since.Format(dayLayout) + " UTC"
	default:
		return "modified from " + w.since.Format(dayLayout) + " up to " + w.before.Format(dayLayout) + " UTC (exclusive)"
	}
}
