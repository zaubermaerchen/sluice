package main

// This file verifies, on every platform, that non-EPIPE stdout write
// errors keep exiting 1 with a diagnostic.

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestStdoutOtherWriteErrorExitsOne(t *testing.T) {
	var stderr bytes.Buffer
	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	code := runWithIO(strings.NewReader("payload"), errWriter{errors.New("disk full")}, &stderr, args)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "disk full") {
		t.Fatalf("stderr = %q, want diagnostic", stderr.String())
	}
}

func TestMetaOutputOtherWriteErrorExitsOne(t *testing.T) {
	for _, arg := range []string{"--help", "--version", "--describe"} {
		t.Run(arg, func(t *testing.T) {
			var stderr bytes.Buffer
			code := runWithIO(strings.NewReader(""), errWriter{errors.New("disk full")}, &stderr, []string{arg})
			if code != 1 {
				t.Fatalf("code = %d, want 1", code)
			}
			if !strings.Contains(stderr.String(), "disk full") {
				t.Fatalf("stderr = %q, want diagnostic", stderr.String())
			}
		})
	}
}
