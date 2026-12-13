//go:build aix || android || darwin || dragonfly || freebsd || illumos || ios || linux || netbsd || openbsd || solaris

package main

// This file checks that the one-time events warning and primary diagnostics
// may share a diagnostic writer that is not safe for concurrent use.

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"
)

// unsyncedDiagnostics is deliberately not safe for concurrent use. It is not
// on the neverBlocks allowlist, so writeDiagnostic writes to it from a bounded
// goroutine, concurrently with the warning goroutine. It closes done after the
// want-th write, which orders the test's later read after both writes.
type unsyncedDiagnostics struct {
	buf  bytes.Buffer
	want int
	n    int
	done chan struct{}
}

func newUnsyncedDiagnostics(want int) *unsyncedDiagnostics {
	return &unsyncedDiagnostics{want: want, done: make(chan struct{})}
}

func (d *unsyncedDiagnostics) Write(p []byte) (int, error) {
	n, err := d.buf.Write(p)
	d.n++
	if d.n == d.want {
		close(d.done)
	}
	return n, err
}

// The warning is written from its own goroutine, so a synchronous buffer
// would race with the primary diagnostic unless both go through one lock.
// Run with -race.
func TestRunEventsFDWarningAndPrimaryDiagnosticShareNonThreadSafeWriter(t *testing.T) {
	events := newTestEventSink(t)
	diagnostics := newUnsyncedDiagnostics(2)
	ready := make(chan struct{})
	close(ready)
	calls := 0
	arm := func(event) (armedEvent, error) {
		calls++
		if calls == 1 {
			_ = events.reader.Close()
			return armedEvent{ch: ready, stop: func() {}}, nil
		}
		return armedEvent{ch: make(chan struct{}), stop: func() {}}, nil
	}
	status := runStateMachineWithArmer(errReader{syscall.EIO}, io.Discard, diagnostics, config{
		mode: modeBlock, initial: stateClosed,
		open: event{kind: eventDuration}, close: event{kind: eventDuration},
		eventsFD: events.fd, eventsFDSet: true,
	}, arm)
	if status != 1 {
		t.Fatalf("run status = %d, want 1", status)
	}
	// The warning is not waited for, so wait until both writes have landed
	// before reading the buffer.
	select {
	case <-diagnostics.done:
	case <-time.After(failureDeadline):
		t.Fatal("events warning was not written")
	}
	text := diagnostics.buf.String()
	if !strings.Contains(text, "events disabled:") || !strings.Contains(text, "I/O error:") {
		t.Fatalf("diagnostics = %q, want the events warning and the I/O error", text)
	}
}

// With a plain bytes.Buffer behind the wrapper, both messages take the
// synchronous path, so the lock inside Write is the only thing ordering them.
// Run with -race.
func TestSerialWriterOrdersWarningAndPrimaryDiagnostic(t *testing.T) {
	var buf bytes.Buffer
	sw := &serialWriter{w: &buf}
	go reportEventFailure(sw, errors.New("boom"))
	go writeDiagnostic(sw, "sluice: I/O error: %v\n", "EIO")

	deadline := time.After(failureDeadline)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		sw.mu.Lock()
		text := buf.String()
		sw.mu.Unlock()
		if strings.Contains(text, "events disabled: boom") && strings.Contains(text, "I/O error: EIO") {
			return
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("diagnostics = %q, want the events warning and the I/O error", text)
		}
	}
}
