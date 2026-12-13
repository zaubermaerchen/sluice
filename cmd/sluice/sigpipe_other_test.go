//go:build !aix && !android && !darwin && !dragonfly && !freebsd && !illumos && !ios && !linux && !netbsd && !openbsd && !solaris

package main

// This file pins D-4 on platforms without SIGPIPE: a broken-pipe-like write
// error is not a downstream disconnect, so it exits 1 with a diagnostic.

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

var errBrokenPipe = errors.New("write |1: broken pipe")

func TestBrokenPipeWriteErrorExitsOneOnNonUnix(t *testing.T) {
	if isDownstreamDisconnect(errBrokenPipe) {
		t.Fatal("isDownstreamDisconnect = true, want false on non-Unix")
	}
	var stderr bytes.Buffer
	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	code := runWithIO(strings.NewReader("payload"), errWriter{errBrokenPipe}, &stderr, args)
	if code != 1 || !strings.Contains(stderr.String(), "broken pipe") {
		t.Fatalf("code = %d, stderr = %q, want 1 and a diagnostic", code, stderr.String())
	}
	for _, arg := range []string{"--help", "--version", "--describe"} {
		stderr.Reset()
		code := runWithIO(strings.NewReader(""), errWriter{errBrokenPipe}, &stderr, []string{arg})
		if code != 1 || !strings.Contains(stderr.String(), "broken pipe") {
			t.Fatalf("%s: code = %d, stderr = %q, want 1 and a diagnostic", arg, code, stderr.String())
		}
	}
}
