//go:build windows

package main

// This file pins D-4 on Windows, where a write to a closed pipe returns
// ERROR_BROKEN_PIPE rather than EPIPE. It must not be treated as a downstream
// disconnect: Windows has no SIGPIPE, so the error exits 1 with a diagnostic.

import (
	"bytes"
	"os"
	"strings"
	"syscall"
	"testing"
)

var winBrokenPipe = &os.PathError{Op: "write", Path: "/dev/stdout", Err: syscall.ERROR_BROKEN_PIPE}

func TestWindowsBrokenPipeIsNotDownstreamDisconnect(t *testing.T) {
	if isDownstreamDisconnect(winBrokenPipe) {
		t.Fatal("isDownstreamDisconnect = true for ERROR_BROKEN_PIPE, want false on Windows")
	}
}

func TestWindowsBrokenPipeRuntimeWriteExitsOne(t *testing.T) {
	var stderr bytes.Buffer
	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	code := runWithIO(strings.NewReader("payload"), errWriter{winBrokenPipe}, &stderr, args)
	if code != 1 || !strings.Contains(stderr.String(), winBrokenPipe.Err.Error()) {
		t.Fatalf("code = %d, stderr = %q, want 1 and a diagnostic", code, stderr.String())
	}
}

func TestWindowsBrokenPipeMetaOutputExitsOne(t *testing.T) {
	for _, arg := range []string{"--help", "--version", "--describe"} {
		t.Run(arg, func(t *testing.T) {
			var stderr bytes.Buffer
			code := runWithIO(strings.NewReader(""), errWriter{winBrokenPipe}, &stderr, []string{arg})
			if code != 1 || !strings.Contains(stderr.String(), winBrokenPipe.Err.Error()) {
				t.Fatalf("code = %d, stderr = %q, want 1 and a diagnostic", code, stderr.String())
			}
		})
	}
}
