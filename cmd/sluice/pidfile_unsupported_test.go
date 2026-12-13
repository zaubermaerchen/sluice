//go:build !(aix || android || darwin || dragonfly || freebsd || illumos || ios || linux || netbsd || openbsd || solaris)

package main

// This file verifies that platforms where lapid cannot create PID files reject
// --pidfile before start and report no pidfile capability (SPEC §2, §7, §8).

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPidfileIsRejectedWhereUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.pid")
	var output, diagnostics bytes.Buffer
	args := []string{"--pidfile", path, "--open", "duration:1h", "--close", "duration:1h", "open"}
	if status := runWithIO(untouchedStdin{t}, &output, &diagnostics, args); status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if output.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", output.String())
	}
	if !strings.Contains(diagnostics.String(), "--pidfile is not supported on this platform") {
		t.Fatalf("diagnostics = %q, want an unsupported-platform message", diagnostics.String())
	}
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("PID file was created on an unsupported platform")
	}
}

func TestPidfileCapabilityIsAbsentWhereUnsupported(t *testing.T) {
	if pidfileSupported || newCapabilities().Pidfile {
		t.Fatal("pidfile is reported as supported on an unsupported platform")
	}
}
