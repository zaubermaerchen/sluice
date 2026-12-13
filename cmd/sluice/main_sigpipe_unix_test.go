//go:build aix || android || darwin || dragonfly || freebsd || illumos || ios || linux || netbsd || openbsd || solaris

package main

// This file exercises the production main boundary when the reader of stdout
// or stderr is already closed (SPEC §10.2, shared spec C5/G3). It re-executes
// the test binary so SIGPIPE behavior is observed from the parent, and uses
// in-process fakes for the paths that cannot be reached deterministically from
// outside (in-flight writes after CLOSED, meta output write errors).

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDownstreamHelperProcess(t *testing.T) {
	args := os.Getenv("SLUICE_DOWNSTREAM_HELPER_ARGS")
	if args == "" {
		return
	}
	os.Args = append([]string{"sluice"}, strings.Fields(args)...)
	main()
}

// closedPipeWriter returns a pipe write end whose read end is already closed,
// so any write to it fails with EPIPE.
func closedPipeWriter(t *testing.T) *os.File {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	return writer
}

// extra files become descriptors 3 and up in the child.
func runDownstreamHelper(t *testing.T, args, stdin string, stdout, stderr *os.File, extra ...*os.File) syscall.WaitStatus {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDownstreamHelperProcess$")
	// GORACE avoids the ~1s sleep a race-enabled binary adds at exit.
	cmd.Env = append(os.Environ(), "SLUICE_DOWNSTREAM_HELPER_ARGS="+args, "GORACE=atexit_sleep_ms=0")
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.ExtraFiles = extra
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("helper did not exit")
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatal(err)
	}
	return cmd.ProcessState.Sys().(syscall.WaitStatus)
}

func nullFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// stderrFile returns a file under t.TempDir() to capture the child's stderr.
func stderrFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func assertEmptyFile(t *testing.T, f *os.File) {
	t.Helper()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("stderr = %q, want empty", data)
	}
}

func assertExitStatus(t *testing.T, status syscall.WaitStatus, want int) {
	t.Helper()
	if status.Signaled() {
		t.Fatalf("killed by signal %v, want exit %d", status.Signal(), want)
	}
	if !status.Exited() || status.ExitStatus() != want {
		t.Fatalf("status = %v, want exit %d", status, want)
	}
}

func TestDownstreamDisconnectExitsZero(t *testing.T) {
	tests := []struct {
		name  string
		args  string
		stdin string
	}{
		{"open-block", "--open duration:1h --close duration:1h open", "payload\n"},
		{"open-discard", "--mode discard --open duration:1h --close duration:1h open", "payload\n"},
		// Zero-duration open transitions at startup, so the data is written
		// right after the transition rather than from the initial state.
		{"opened-at-startup", "--open duration:0s --close duration:1h closed", "payload\n"},
		{"help", "--help", ""},
		{"version", "--version", ""},
		{"describe", "--describe", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stderr := stderrFile(t)
			status := runDownstreamHelper(t, tt.args, tt.stdin, closedPipeWriter(t), stderr)
			assertExitStatus(t, status, 0)
			assertEmptyFile(t, stderr)
		})
	}
}

func TestClosedStderrDoesNotKillOnArgumentError(t *testing.T) {
	status := runDownstreamHelper(t, "--open duration:1h", "", nullFile(t), closedPipeWriter(t))
	assertExitStatus(t, status, 2)
}

// readOnlyFile returns a file opened read-only under t.TempDir(), so any write
// to it fails with EBADF rather than EPIPE.
func readOnlyFile(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "readonly")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// A closed stderr must not turn an exit-1 path into death by SIGPIPE.
func TestClosedStderrDoesNotKillOnExitOnePaths(t *testing.T) {
	tests := []struct {
		name  string
		args  string
		stdin string
	}{
		{"version", "--version", ""},
		{"runtime-write-error", "--open duration:1h --close duration:1h open", "payload\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := runDownstreamHelper(t, tt.args, tt.stdin, readOnlyFile(t), closedPipeWriter(t))
			assertExitStatus(t, status, 1)
		})
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestMetaOutputWriteErrors(t *testing.T) {
	for _, arg := range []string{"--help", "--version", "--describe"} {
		t.Run(arg+"/epipe", func(t *testing.T) {
			var stderr bytes.Buffer
			code := runWithIO(strings.NewReader(""), failingWriter{syscall.EPIPE}, &stderr, []string{arg})
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("code = %d, stderr = %q, want 0 and empty", code, stderr.String())
			}
		})
	}
}

// blockingDestination blocks inside Write until released, then fails with
// EPIPE, modelling an in-flight write whose reader disappears meanwhile.
type blockingDestination struct {
	entered chan struct{}
	release chan struct{}
}

func (d *blockingDestination) Write([]byte) (int, error) {
	close(d.entered)
	<-d.release
	return 0, syscall.EPIPE
}

func TestStateWriterInFlightWriteFailsAfterClosed(t *testing.T) {
	dest := &blockingDestination{entered: make(chan struct{}), release: make(chan struct{})}
	s := newStream(strings.NewReader(""), dest, modeBlock)
	s.setState(stateOpen)
	result := make(chan error, 1)
	go func() {
		_, err := s.writer.Write([]byte("payload"))
		result <- err
	}()
	<-dest.entered
	s.setState(stateClosed)
	close(dest.release)
	select {
	case err := <-result:
		if !errors.Is(err, syscall.EPIPE) {
			t.Fatalf("err = %v, want EPIPE", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("in-flight write did not return")
	}
}

func TestRunStateMachineInFlightEPIPEAfterClosedExitsZero(t *testing.T) {
	dest := &blockingDestination{entered: make(chan struct{}), release: make(chan struct{})}
	stdin := &onceReader{data: []byte("payload"), block: make(chan struct{})}
	defer close(stdin.block)
	fire := make(chan struct{}, 1)
	secondArm := make(chan struct{})
	arms := 0
	arm := func(event) (armedEvent, error) {
		arms++
		if arms == 1 {
			return armedEvent{ch: fire, stop: func() {}}, nil
		}
		if arms == 2 {
			close(secondArm)
		}
		return armedEvent{ch: make(chan struct{}), stop: func() {}}, nil
	}
	cfg := config{mode: modeBlock, initial: stateOpen}
	var stderr bytes.Buffer
	result := make(chan int, 1)
	go func() { result <- runStateMachineWithArmer(stdin, dest, &stderr, cfg, arm) }()
	<-dest.entered
	fire <- struct{}{}
	// The write failure may land before or after the CLOSED publication; either
	// way the run exits 0. TestStateWriterInFlightWriteFailsAfterClosed covers
	// the after-CLOSED path deterministically.
	<-secondArm
	close(dest.release)
	select {
	case code := <-result:
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code = %d, stderr = %q, want 0 and empty", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not finish")
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestStdinEPIPEIsNotDownstreamDisconnect(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	code := runWithIO(errReader{syscall.EPIPE}, &stdout, &stderr, args)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "I/O error") {
		t.Fatalf("stderr = %q, want I/O error diagnostic", stderr.String())
	}
}

// onceReader returns data once, then blocks until block is closed.
type onceReader struct {
	data  []byte
	block chan struct{}
}

func (r *onceReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	<-r.block
	return 0, io.EOF
}
