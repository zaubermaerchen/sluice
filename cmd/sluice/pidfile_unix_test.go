//go:build aix || android || darwin || dragonfly || freebsd || illumos || ios || linux || netbsd || openbsd || solaris

package main

// This file verifies the in-process side of --pidfile: creation, content and
// removal on every status-returning exit, startup order, the removal warning,
// and which signals are subscribed. Termination itself needs a real process
// and is covered in pidfile_process_unix_test.go. These tests change
// process-wide test hooks and never run in parallel.

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func pidfileTestPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "sluice.pid")
}

// funcReader lets a test observe when stdin is read.
type funcReader func(p []byte) (int, error)

func (f funcReader) Read(p []byte) (int, error) { return f(p) }

// pfErrWriter fails every write with err.
type pfErrWriter struct{ err error }

func (w pfErrWriter) Write([]byte) (int, error) { return 0, w.err }

// pfInspectWriter records, at each write, whether the PID file still exists.
type pfInspectWriter struct {
	path    string
	mu      sync.Mutex
	exists  []bool
	written bytes.Buffer
}

func (w *pfInspectWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.exists = append(w.exists, pathExists(w.path))
	return w.written.Write(p)
}

func TestPidfileContainsPidAndIsRemovedOnEveryStatusReturningExit(t *testing.T) {
	tests := []struct {
		name       string
		stdout     func(*testing.T) io.Writer
		stdinError error
		want       int
	}{
		{name: "EOF", want: 0},
		{name: "downstream disconnect", stdout: func(t *testing.T) io.Writer { return closedPipeWriter(t) }, want: 0},
		{name: "write error", stdout: func(*testing.T) io.Writer { return pfErrWriter{errors.New("boom")} }, want: 1},
		{name: "read error", stdinError: errors.New("read boom"), want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := pidfileTestPath(t)
			var seen string
			reads := 0
			stdin := funcReader(func(p []byte) (int, error) {
				reads++
				if reads == 1 {
					// The file exists, with our PID, before stdin is first read.
					data, err := os.ReadFile(path)
					if err != nil {
						t.Errorf("PID file missing at the first read: %v", err)
					}
					seen = string(data)
					if tt.stdinError != nil {
						return 0, tt.stdinError
					}
					return copy(p, "payload"), nil
				}
				return 0, io.EOF
			})
			var stdout io.Writer = io.Discard
			if tt.stdout != nil {
				stdout = tt.stdout(t)
			}
			var stderr bytes.Buffer
			status := runWithIO(stdin, stdout, &stderr, pfArgs(path, "signal:USR1", "signal:USR2", "open"))
			if status != tt.want {
				t.Fatalf("status = %d, want %d; stderr = %q", status, tt.want, stderr.String())
			}
			if want := strconv.Itoa(os.Getpid()) + "\n"; seen != want {
				t.Fatalf("PID file content = %q, want %q", seen, want)
			}
			if pathExists(path) {
				t.Fatal("PID file was not removed")
			}
		})
	}
}

func TestPidfileIsRemovedBeforeRuntimeDiagnostic(t *testing.T) {
	path := pidfileTestPath(t)
	stdin := funcReader(func([]byte) (int, error) { return 0, errors.New("read boom") })
	stderr := &pfInspectWriter{path: path}
	if status := runWithIO(stdin, io.Discard, stderr, pfArgs(path, "signal:USR1", "signal:USR2", "open")); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(stderr.exists) != 1 || stderr.exists[0] {
		t.Fatalf("PID file existence at the diagnostic writes = %v, want one write after removal", stderr.exists)
	}
}

func TestPidfileRemovalFailureWarnsWithoutChangingStatus(t *testing.T) {
	for name, replace := range map[string]func(path string) error{
		"missing": os.Remove,
		"replaced": func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.WriteFile(path, []byte("someone else\n"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := pidfileTestPath(t)
			reads := 0
			stdin := funcReader(func(p []byte) (int, error) {
				reads++
				if reads == 1 {
					if err := replace(path); err != nil {
						t.Error(err)
					}
					return copy(p, "payload"), nil
				}
				return 0, io.EOF
			})
			var stdout, diagnostics bytes.Buffer
			status := runWithIO(stdin, &stdout, &diagnostics, pfArgs(path, "signal:USR1", "signal:USR2", "open"))
			if status != 0 || stdout.String() != "payload" {
				t.Fatalf("status = %d, stdout = %q; want 0 and payload", status, stdout.String())
			}
			if !strings.Contains(diagnostics.String(), "cannot remove pidfile") {
				t.Fatalf("diagnostics = %q, want a PID file removal warning", diagnostics.String())
			}
			if name == "replaced" {
				if data, _ := os.ReadFile(path); string(data) != "someone else\n" {
					t.Fatalf("a file that is not ours was removed or changed: %q", data)
				}
			}
		})
	}
}

func TestExistingPidfileIsPreStartErrorAndLeftUntouched(t *testing.T) {
	for name, open := range map[string]string{"waiting": "duration:1h", "startup transition": "duration:0s"} {
		t.Run(name, func(t *testing.T) {
			path := pidfileTestPath(t)
			if err := os.WriteFile(path, []byte("existing\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			events := newTestEventSink(t)
			read := false
			stdin := funcReader(func([]byte) (int, error) { read = true; return 0, io.EOF })
			var stdout, diagnostics bytes.Buffer
			args := pfArgs(path, open, "duration:1h", "closed", "--events-fd="+formatEventFD(events.fd))
			if status := runWithIO(stdin, &stdout, &diagnostics, args); status != 2 {
				t.Fatalf("status = %d, want 2; diagnostics = %q", status, diagnostics.String())
			}
			if stdout.Len() != 0 || read {
				t.Fatalf("stdout = %q, read = %v; want nothing written and stdin untouched", stdout.String(), read)
			}
			if !strings.Contains(diagnostics.String(), path) {
				t.Fatalf("diagnostics = %q, want the PID file path", diagnostics.String())
			}
			if data, _ := os.ReadFile(path); string(data) != "existing\n" {
				t.Fatalf("existing file changed: %q", data)
			}
			// No side effect: no lifecycle event even when the initial event is
			// already due (SPEC §7).
			assertTestLifecycleEvents(t, readTestLifecycleEvents(t, events), nil)
		})
	}
}

func TestPidfileInMissingDirectoryIsPreStartError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "sluice.pid")
	read := false
	stdin := funcReader(func([]byte) (int, error) { read = true; return 0, io.EOF })
	var stdout, diagnostics bytes.Buffer
	if status := runWithIO(stdin, &stdout, &diagnostics, pfArgs(path, "duration:1h", "duration:1h", "open")); status != 2 {
		t.Fatalf("status = %d, want 2; diagnostics = %q", status, diagnostics.String())
	}
	if stdout.Len() != 0 || read {
		t.Fatalf("stdout = %q, read = %v", stdout.String(), read)
	}
	if !strings.Contains(diagnostics.String(), "cannot create pidfile") {
		t.Fatalf("diagnostics = %q", diagnostics.String())
	}
}

// The PID file means the initial event is armed (SPEC §7, Q-5): the event is
// armed before the file exists and the file exists before stdin is read.
func TestPidfileStartupOrder(t *testing.T) {
	path := pidfileTestPath(t)
	var order []string
	arm := func(e event) (armedEvent, error) {
		order = append(order, "arm:exists="+strconv.FormatBool(pathExists(path)))
		return armedEvent{ch: make(chan struct{}), stop: func() {}}, nil
	}
	stdin := funcReader(func([]byte) (int, error) {
		order = append(order, "read:exists="+strconv.FormatBool(pathExists(path)))
		return 0, io.EOF
	})
	cfg := config{open: event{kind: eventDuration, duration: 1}, close: event{kind: eventDuration, duration: 1}, initial: stateOpen, pidfile: path}
	if status := runStateMachineWithArmer(stdin, io.Discard, io.Discard, cfg, arm); status != 0 {
		t.Fatalf("status = %d", status)
	}
	if want := []string{"arm:exists=false", "read:exists=true"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestPidfileIsNotCreatedWhenInitialArmingFails(t *testing.T) {
	path := pidfileTestPath(t)
	arm := func(event) (armedEvent, error) { return armedEvent{}, errors.New("arm boom") }
	cfg := config{open: event{kind: eventDuration, duration: 1}, close: event{kind: eventDuration, duration: 1}, initial: stateOpen, pidfile: path}
	var stderr bytes.Buffer
	if status := runStateMachineWithArmer(strings.NewReader(""), io.Discard, &stderr, cfg, arm); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if pathExists(path) {
		t.Fatal("PID file exists after the initial arming failed")
	}
}

// The PID file is created once the initial event is armed. A later arm that
// fails must remove it, and the diagnostic must be written only after removal.
func TestPidfileIsRemovedWhenLaterArmingFails(t *testing.T) {
	path := pidfileTestPath(t)
	var published bool
	hookPublishReturned = func() { published = pathExists(path) }
	t.Cleanup(func() { hookPublishReturned = nil })

	calls := 0
	arm := func(event) (armedEvent, error) {
		calls++
		if calls == 1 {
			// Already closed: the startup transition is due at once, so the
			// loop arms the next event right after the file is published.
			ready := make(chan struct{})
			close(ready)
			return armedEvent{ch: ready, stop: func() {}}, nil
		}
		return armedEvent{}, errors.New("arm boom")
	}
	cfg := config{open: event{kind: eventDuration, duration: 1}, close: event{kind: eventDuration, duration: 1}, initial: stateOpen, pidfile: path}
	stderr := &pfInspectWriter{path: path}
	if status := runStateMachineWithArmer(strings.NewReader(""), io.Discard, stderr, cfg, arm); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !published {
		t.Fatal("PID file was not created before the later arming failed")
	}
	if pathExists(path) {
		t.Fatal("PID file exists after a later arming failure")
	}
	if !strings.Contains(stderr.written.String(), "cannot arm event") {
		t.Fatalf("diagnostics = %q", stderr.written.String())
	}
	for i, exists := range stderr.exists {
		if exists {
			t.Fatalf("PID file still existed at diagnostic write %d", i)
		}
	}
}

func TestTerminationSignalsAreSubscribedOnlyWithPidfile(t *testing.T) {
	var subscribed [][]os.Signal
	subscribeTermination = func(c chan<- os.Signal, sigs ...os.Signal) { subscribed = append(subscribed, sigs) }
	t.Cleanup(func() { subscribeTermination = signal.Notify })
	// The expected set must not depend on the dispositions this test process
	// inherited from its parent (for example SIG_IGN for HUP), so report none
	// as ignored here. TestTerminationSignalsSkipSignalsIgnoredAtStartup covers
	// the ignored cases.
	signalIgnored = func(os.Signal) bool { return false }
	t.Cleanup(func() { signalIgnored = signal.Ignored })

	args := []string{"--open", "duration:1h", "--close", "duration:1h", "open"}
	if status := runWithIO(strings.NewReader(""), io.Discard, io.Discard, args); status != 0 {
		t.Fatalf("status = %d", status)
	}
	if len(subscribed) != 0 {
		t.Fatalf("termination signals subscribed without --pidfile: %v", subscribed)
	}

	path := pidfileTestPath(t)
	if status := runWithIO(strings.NewReader(""), io.Discard, io.Discard, pfArgs(path, "duration:1h", "duration:1h", "open")); status != 0 {
		t.Fatalf("status = %d", status)
	}
	want := []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP}
	if len(subscribed) != 1 || !slices.Equal(subscribed[0], want) {
		t.Fatalf("subscribed = %v, want one subscription of %v", subscribed, want)
	}
}

func TestTerminationSignalsSkipSignalsIgnoredAtStartup(t *testing.T) {
	for name, tc := range map[string]struct {
		ignored []os.Signal
		want    []os.Signal
	}{
		"none ignored": {nil, []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP}},
		"HUP ignored":  {[]os.Signal{syscall.SIGHUP}, []os.Signal{syscall.SIGTERM, syscall.SIGINT}},
		"INT ignored":  {[]os.Signal{syscall.SIGINT}, []os.Signal{syscall.SIGTERM, syscall.SIGHUP}},
		// The list must never be empty: signal.Notify with no signals would
		// subscribe to every signal (shared spec G2).
		"both ignored": {[]os.Signal{syscall.SIGINT, syscall.SIGHUP}, []os.Signal{syscall.SIGTERM}},
	} {
		t.Run(name, func(t *testing.T) {
			got := terminationSignals(func(s os.Signal) bool { return slices.Contains(tc.ignored, s) })
			if !slices.Equal(got, tc.want) {
				t.Fatalf("terminationSignals = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPidfileLifecycleEmitIsRefusedOnceTerminationBegan(t *testing.T) {
	var lc pidLifecycle
	ran := 0
	if !lc.emit(func() { ran++ }) || ran != 1 {
		t.Fatalf("emit before termination: ran = %d", ran)
	}
	lc.stop(nil)
	if lc.emit(func() { ran++ }) || ran != 1 {
		t.Fatalf("emit after termination began ran the write (ran = %d)", ran)
	}
	if created, err := lc.publish(pidfileTestPath(t)); created || err != nil {
		t.Fatalf("publish after termination began = %v, %v; want false, nil", created, err)
	}
}

func TestPidfileRuntimeWithoutPidfileIsInert(t *testing.T) {
	rt := newPidfileRuntime("", io.Discard)
	if rt != nil {
		t.Fatal("a runtime was created without --pidfile")
	}
	ran := false
	if !rt.emit(func() { ran = true }) || !ran {
		t.Fatal("emit on a nil runtime must run the write")
	}
	if rt.ending() {
		t.Fatal("a nil runtime reports ending")
	}
	if created, err := rt.publish(); !created || err != nil {
		t.Fatalf("publish = %v, %v", created, err)
	}
}
