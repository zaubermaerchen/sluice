package main

// This file writes diagnostics so that a closed or stalled stderr cannot keep
// the process from exiting with its status (SPEC §9, §10.2, §11.2 Q-6; shared
// spec C3, C6, G3).

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// diagnosticWaitLimit bounds how long a diagnostic may delay the exit.
const diagnosticWaitLimit = 200 * time.Millisecond

// writeDiagnostic formats one message, writes it with a single write, and
// waits for that write for at most diagnosticWaitLimit. sluice exits right
// after reporting an error, so a write still blocked at the bound (a full
// stderr pipe) is abandoned instead of holding the process, and the diagnostic
// may be lost. A closed reader surfaces as an ignored EPIPE error; SIGPIPE is
// already subscribed by main (SPEC §10.1 step 1).
//
// Only writers known never to block are written synchronously. Any other
// writer, including ones that merely wrap a pipe, can block, so it gets the
// bounded path.
func writeDiagnostic(w io.Writer, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if neverBlocks(w) {
		_, _ = io.WriteString(w, message)
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.WriteString(w, message)
	}()
	timer := time.NewTimer(diagnosticWaitLimit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// serialWriter makes the diagnostic writer of one run safe for the two
// concurrent writers it has: primary diagnostics and the asynchronous one-time
// events warning. Without it, a writer that is not safe for concurrent use
// (a buffer, for instance) would race. Each message stays a single Write.
//
// The lock is taken inside Write, so writeDiagnostic acquires it in the
// goroutine its bounded wait covers. A warning stuck on a stalled stderr then
// holds the lock, and the primary diagnostic gives up at diagnosticWaitLimit
// like any other blocked write instead of waiting for the lock unbounded.
type serialWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *serialWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// neverBlocks reports whether a write to w is known to return without waiting
// for another party. It is an allowlist: an unknown writer is assumed to block.
func neverBlocks(w io.Writer) bool {
	if s, ok := w.(*serialWriter); ok {
		// The lock holder is the only other party, and it is a writer of the
		// same wrapped writer, so the wrapper blocks only if w does.
		w = s.w
	}
	switch w.(type) {
	case *bytes.Buffer, *strings.Builder:
		return true
	}
	return w == io.Discard
}
