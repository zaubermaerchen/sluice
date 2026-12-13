//go:build aix || android || darwin || dragonfly || freebsd || illumos || ios || linux || netbsd || openbsd || solaris

package main

// This file exercises the production main boundary with a closed and a
// stalled stderr on exit-2 and exit-1 paths (SPEC §9, §10.2; shared spec C3,
// C6, G3). Children are re-executions of the test binary.

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// fullBlockingPipe returns a pipe write end whose buffer is full and which is
// back in blocking mode, so the next write blocks until a reader drains it.
// The read end stays open and unread.
func fullBlockingPipe(t *testing.T) *os.File {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})
	fd := int(writer.Fd()) // Fd switches the descriptor to blocking mode.
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 4096)
	for {
		if _, err := unix.Write(fd, chunk); err != nil {
			if err == unix.EAGAIN {
				break
			}
			t.Fatal(err)
		}
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	return writer
}

func TestPreStartErrorsExitTwoWithUnavailableStderr(t *testing.T) {
	stderrs := []struct {
		name string
		new  func(*testing.T) *os.File
	}{
		{"closed reader", closedPipeWriter},
		{"full blocking pipe", fullBlockingPipe},
	}
	cases := []struct {
		name  string
		args  string
		extra bool
	}{
		{"parse error", "--no-such-option", false},
		{"missing close", "--open duration:1h open", false},
		{"invalid event", "--open bogus --close duration:1h open", false},
		{"describe with extra argument", "--describe extra", false},
		// A regular file as inherited descriptor 3 fails validation without
		// assuming that any descriptor number is unopened.
		{"events-fd validation", "--events-fd 3 --open duration:1h --close duration:1h open", true},
		{"events-fd above maximum", "--events-fd 2147483648 --open duration:1h --close duration:1h open", false},
	}
	for _, stderr := range stderrs {
		for _, tt := range cases {
			t.Run(stderr.name+"/"+tt.name, func(t *testing.T) {
				stdout := stderrFile(t)
				var extra []*os.File
				if tt.extra {
					extra = append(extra, stderrFile(t))
				}
				status := runDownstreamHelper(t, tt.args, "payload\n", stdout, stderr.new(t), extra...)
				assertExitStatus(t, status, 2)
				assertEmptyFile(t, stdout)
			})
		}
	}
}

func TestExitOnePathsWithStalledStderr(t *testing.T) {
	tests := []struct {
		name  string
		args  string
		stdin string
	}{
		{"runtime-write-error", "--open duration:1h --close duration:1h open", "payload\n"},
		{"version-write-error", "--version", ""},
		{"help-write-error", "--help", ""},
		{"describe-write-error", "--describe", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A read-only stdout fails with EBADF, not EPIPE, so this is an
			// exit-1 write error rather than a downstream disconnect.
			status := runDownstreamHelper(t, tt.args, tt.stdin, readOnlyFile(t), fullBlockingPipe(t))
			assertExitStatus(t, status, 1)
		})
	}
}
