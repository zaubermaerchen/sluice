package main

// This file verifies that diagnostics on exit paths are written with a bound
// when stderr is an arbitrary writer that can block (SPEC §9, §10.2, §11.2
// Q-6; shared spec C3, C6, G3).

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// failureDeadline only decides failure. A blocked diagnostic is abandoned
// after diagnosticWaitLimit (200ms), so a deadline of a few times that catches
// a regression to an unbounded wait while leaving room for CI scheduling.
const failureDeadline = time.Second

// runWithin runs fn and fails the test if it does not return in time.
func runWithin(t *testing.T, fn func() int) int {
	t.Helper()
	result := make(chan int, 1)
	go func() { result <- fn() }()
	select {
	case code := <-result:
		return code
	case <-time.After(failureDeadline):
		t.Fatal("run did not return: the diagnostic write blocked the exit")
		return -1
	}
}

// blockedWriter returns a writer that is not an *os.File and whose writes block
// until the test ends, like a full stderr pipe wrapped by another writer.
func blockedWriter(t *testing.T) io.Writer {
	t.Helper()
	reader, writer := io.Pipe()
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})
	return writer
}

func TestPreStartDiagnosticsDoNotBlockOnStderr(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"parse error", []string{"--no-such-option"}},
		{"missing open", []string{"--close", "duration:1h", "open"}},
		{"invalid event", []string{"--open", "bogus", "--close", "duration:1h", "open"}},
		{"invalid initial state", []string{"--open", "duration:1h", "--close", "duration:1h", "half"}},
		{"argument order", []string{"--open", "duration:1h", "--close", "duration:1h", "open", "--mode", "discard"}},
		{"describe with extra argument", []string{"--describe", "extra"}},
		{"version with extra argument", []string{"--version", "extra"}},
		{"events-fd below minimum", []string{"--events-fd", "2", "--open", "duration:1h", "--close", "duration:1h", "open"}},
		{"events-fd above maximum", []string{"--events-fd", "2147483648", "--open", "duration:1h", "--close", "duration:1h", "open"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdin := &trackingReader{}
			var stdout strings.Builder
			stderr := blockedWriter(t)
			code := runWithin(t, func() int {
				return runWithIO(stdin, &stdout, stderr, tt.args)
			})
			if code != 2 {
				t.Fatalf("exit code = %d, want 2", code)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if stdin.read {
				t.Fatal("pre-start validation error read stdin")
			}
		})
	}
}

func TestRuntimeDiagnosticsDoNotBlockOnStderr(t *testing.T) {
	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	t.Run("stdout write error", func(t *testing.T) {
		code := runWithin(t, func() int {
			return runWithIO(strings.NewReader("input"), errorWriter{err: errors.New("write failed")}, blockedWriter(t), args)
		})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})
	t.Run("stdin read error", func(t *testing.T) {
		code := runWithin(t, func() int {
			return runWithIO(errorReader{err: errors.New("read failed")}, io.Discard, blockedWriter(t), args)
		})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})
	cfg := config{mode: modeBlock, initial: stateOpen, open: event{kind: eventDuration, duration: time.Hour}, close: event{kind: eventDuration, duration: time.Hour}}
	t.Run("arm failure at startup", func(t *testing.T) {
		code := runWithin(t, func() int {
			return runStateMachineWithArmer(strings.NewReader(""), io.Discard, blockedWriter(t), cfg,
				func(event) (armedEvent, error) { return armedEvent{}, errors.New("arm failed") })
		})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})
	t.Run("arm failure on a transition", func(t *testing.T) {
		fire := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		var fireOnce sync.Once
		// The first read starts after the startup readiness check, so firing
		// the event here makes the main loop re-arm and fail.
		stdin := readFunc(func([]byte) (int, error) {
			fireOnce.Do(func() { close(fire) })
			<-release
			return 0, io.EOF
		})
		calls := 0
		code := runWithin(t, func() int {
			return runStateMachineWithArmer(stdin, io.Discard, blockedWriter(t), cfg,
				func(event) (armedEvent, error) {
					calls++
					if calls == 1 {
						return armedEvent{ch: fire, stop: func() {}}, nil
					}
					return armedEvent{}, errors.New("arm failed")
				})
		})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestMetadataWriteErrorDiagnosticsDoNotBlockOnStderr(t *testing.T) {
	for _, arg := range []string{"--help", "--version", "--describe"} {
		t.Run(arg, func(t *testing.T) {
			code := runWithin(t, func() int {
				return runWithIO(strings.NewReader(""), errorWriter{err: errors.New("write failed")}, blockedWriter(t), []string{arg})
			})
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
		})
	}
}

// Known non-blocking writers are written synchronously, so the diagnostic is
// complete when run returns.
func TestDiagnosticsAreWrittenSynchronouslyToInMemoryWriters(t *testing.T) {
	var builder strings.Builder
	if code := runWithIO(strings.NewReader(""), io.Discard, &builder, []string{"--no-such-option"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.HasPrefix(builder.String(), "sluice: ") || strings.Count(builder.String(), "\n") != 2 {
		t.Fatalf("diagnostic = %q, want a sluice: message with a --help hint", builder.String())
	}
}

// notifyWriter reports each write on a channel. It is not on the synchronous
// allowlist, so it takes the bounded path.
type notifyWriter struct {
	mu      sync.Mutex
	data    strings.Builder
	written chan struct{}
}

func newNotifyWriter() *notifyWriter { return &notifyWriter{written: make(chan struct{}, 8)} }

func (w *notifyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.data.Write(p)
	w.mu.Unlock()
	w.written <- struct{}{}
	return len(p), nil
}

func (w *notifyWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.String()
}

// A writer that is not on the allowlist takes the bounded path, and a diagnostic
// that it accepts promptly is written in one piece.
func TestDiagnosticsReachUnknownWriters(t *testing.T) {
	writer := newNotifyWriter()
	if code := runWithIO(strings.NewReader(""), io.Discard, writer, []string{"--no-such-option"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	select {
	case <-writer.written:
	case <-time.After(failureDeadline):
		t.Fatal("diagnostic was not written")
	}
	if got := writer.String(); !strings.HasPrefix(got, "sluice: ") || strings.Count(got, "\n") != 2 {
		t.Fatalf("diagnostic = %q, want one write holding the message and the --help hint", got)
	}
	select {
	case <-writer.written:
		t.Fatal("diagnostic was split into more than one write")
	default:
	}
}

func TestNeverBlocksIsAnAllowlist(t *testing.T) {
	for _, w := range []io.Writer{new(strings.Builder), new(bytes.Buffer), io.Discard} {
		if !neverBlocks(w) {
			t.Errorf("neverBlocks(%T) = false, want true", w)
		}
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	for _, w := range []io.Writer{writer, newLockedBuffer(), os.Stderr} {
		if neverBlocks(w) {
			t.Errorf("neverBlocks(%T) = true, want false", w)
		}
	}
	// serialWriter is unwrapped one level: it blocks only if its writer does.
	if !neverBlocks(&serialWriter{w: new(bytes.Buffer)}) {
		t.Error("neverBlocks(serialWriter over bytes.Buffer) = false, want true")
	}
	for _, w := range []io.Writer{writer, os.Stderr} {
		if neverBlocks(&serialWriter{w: w}) {
			t.Errorf("neverBlocks(serialWriter over %T) = true, want false", w)
		}
	}
}
