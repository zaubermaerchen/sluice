package main

// This file owns CLI parsing and the state machine that gates stdin and stdout.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "dev"

type eventKind uint8

const (
	eventSignal eventKind = iota
	eventDuration
)

type event struct {
	kind     eventKind
	signal   string
	duration time.Duration
}

type streamMode uint8

const (
	modeBlock streamMode = iota
	modeDiscard
)

type streamState uint8

const (
	stateOpen streamState = iota
	stateClosed
)

type config struct {
	mode        streamMode
	open        event
	close       event
	initial     streamState
	eventsFD    uintptr
	eventsFDSet bool
	pidfile     string
}

type singleValue struct {
	value string
	set   bool
}

func (v *singleValue) Set(value string) error {
	if v.set {
		return errors.New("flag specified more than once")
	}
	v.value = value
	v.set = true
	return nil
}

func (v *singleValue) String() string {
	return v.value
}

type armedEvent struct {
	ch   <-chan struct{}
	stop func()
}

func main() {
	// Before anything is written to stdout or stderr (SPEC §10.1 step 1).
	subscribeSIGPIPE()
	// The release function is not called: until the process exits, a
	// termination signal must still reach the PID file watcher, or the default
	// action would end the process whichever exit cause was claimed first
	// (SPEC §10.2).
	status, _ := execute(os.Stdin, os.Stdout, os.Stderr, os.Args[1:])
	os.Exit(status)
}

func run(stdout, stderr io.Writer, args []string) int {
	return runWithIO(os.Stdin, stdout, stderr, args)
}

// runWithIO is execute for in-process callers: it also undoes the
// process-wide subscriptions that --pidfile made, so they leave none behind.
func runWithIO(stdin io.Reader, stdout, stderr io.Writer, args []string) int {
	status, release := execute(stdin, stdout, stderr, args)
	release()
	return status
}

// execute runs sluice and returns the exit status together with a release
// function that undoes the termination-signal subscription made for --pidfile.
// Only in-process callers call it (see main).
func execute(stdin io.Reader, stdout, stderr io.Writer, args []string) (int, func()) {
	release := func() {}
	status := parseAndRun(stdin, stdout, stderr, args, &release)
	return status, release
}

// parseAndRun parses the command line and runs it. Every path before the state
// machine leaves *release alone: nothing process-wide has been subscribed yet.
func parseAndRun(stdin io.Reader, stdout, stderr io.Writer, args []string, release *func()) int {
	fs := flag.NewFlagSet("sluice", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	showDescription := fs.Bool("describe", false, "show machine-readable self-description")
	showVersion := fs.Bool("version", false, "show version")
	var modeValue = singleValue{value: "block"}
	var openValue singleValue
	var closeValue singleValue
	var eventsFDValue singleValue
	var pidfileValue singleValue
	fs.Var(&modeValue, "mode", "stream mode `MODE` (block|discard)")
	fs.Var(&openValue, "open", "open on `EVENT`")
	fs.Var(&closeValue, "close", "close on `EVENT`")
	fs.Var(&eventsFDValue, "events-fd", "`N` is the Unix file descriptor or inherited Windows HANDLE for JSONL lifecycle events")
	fs.Var(&pidfileValue, "pidfile", "write the process ID to `PATH` and remove it on exit (Unix-like systems only)")
	// printHelp builds the text first and writes it once so a write failure
	// can be classified like the other meta outputs.
	printHelp := func() int {
		var help strings.Builder
		fs.SetOutput(&help)
		fmt.Fprintf(fs.Output(), "Usage of %s:\n", fs.Name())
		fmt.Fprintln(fs.Output(), "  sluice [--mode block|discard] [--events-fd N] [--pidfile PATH] --open EVENT --close EVENT open|closed")
		fmt.Fprintln(fs.Output(), "")
		fmt.Fprintln(fs.Output(), "open|closed is the initial stream state: open forwards stdin; closed starts closed.")
		fmt.Fprintln(fs.Output(), "Events:")
		fmt.Fprintln(fs.Output(), "  signal event forms and examples are POSIX-only.")
		fmt.Fprintln(fs.Output(), "  signal:USR1 / signal:SIGUSR1")
		fmt.Fprintln(fs.Output(), "  signal:USR2 / signal:SIGUSR2")
		fmt.Fprintln(fs.Output(), "  duration:DURATION")
		fmt.Fprintln(fs.Output(), "Modes:")
		fmt.Fprintln(fs.Output(), "  block: do not read stdin while closed; propagates backpressure upstream")
		fmt.Fprintln(fs.Output(), "  discard: read and discard stdin while closed")
		fmt.Fprintln(fs.Output(), "Lifecycle events:")
		fmt.Fprintln(fs.Output(), "  --events-fd N writes committed stream transitions as JSONL; N must be 3 to 2147483647")
		fmt.Fprintln(fs.Output(), "  Delivery is best-effort: a failed write disables further event output.")
		fmt.Fprintln(fs.Output(), "PID file:")
		fmt.Fprintln(fs.Output(), "  --pidfile PATH writes the process ID to PATH once sluice has armed the event that leaves the")
		fmt.Fprintln(fs.Output(), "  initial state, and removes it on exit. PATH must not exist yet: an existing file or a")
		fmt.Fprintln(fs.Output(), "  creation failure exits with status 2. The parent directory is not created and must be")
		fmt.Fprintln(fs.Output(), "  writable only by the current user (and root), such as a systemd RuntimeDirectory, /run,")
		fmt.Fprintln(fs.Output(), "  or $XDG_RUNTIME_DIR. With --pidfile, SIGTERM, SIGINT, and SIGHUP remove the file and then")
		fmt.Fprintln(fs.Output(), "  end sluice by that same signal. Unix-like systems only.")
		fmt.Fprintln(fs.Output(), "Diagnostics:")
		fmt.Fprintln(fs.Output(), "  each diagnostic written before exit is one write to stderr that sluice waits for at most 200ms,")
		fmt.Fprintln(fs.Output(), "  so a closed or stalled stderr does not change the exit status;")
		fmt.Fprintln(fs.Output(), "  the one-time --events-fd warning is not waited for")
		fmt.Fprintln(fs.Output(), "Examples:")
		fmt.Fprintln(fs.Output(), "  sluice --open signal:USR1 --close signal:USR2 closed")
		fmt.Fprintln(fs.Output(), "  sluice --open signal:USR1 --close signal:USR1 closed")
		fmt.Fprintln(fs.Output(), "  sluice --open duration:5s --close duration:10s closed")
		fmt.Fprintln(fs.Output(), "")
		var defaults strings.Builder
		fs.SetOutput(&defaults)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
		help.WriteString(strings.TrimPrefix(strings.ReplaceAll("\n"+defaults.String(), "\n  -", "\n  --"), "\n"))
		help.WriteString("  --help\n    \tshow help (alias -h)\n")
		_, err := io.WriteString(stdout, help.String())
		return metaOutputStatus(stderr, "help", err)
	}

	// Help must win even when parsing would stop at a state or an earlier error.
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if name == "--help" || name == "-h" || name == "-help" || name == "--h" {
			return printHelp()
		}
	}
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return printHelp()
		}
		writeDiagnostic(stderr, "sluice: %s\nTry 'sluice --help' for more information.\n", longOptionDiagnostic(err.Error()))
		return 2
	}

	for _, arg := range fs.Args()[min(1, len(fs.Args())):] {
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			writeDiagnostic(stderr, "sluice: argument order: option --%s must precede the initial state\n", name)
			return 2
		}
	}

	// Keep standalone meta commands as short circuits so they remain usable without
	// normal-operation arguments or event setup.
	describeSpecified := false
	versionSpecified := false
	fs.Visit(func(f *flag.Flag) {
		describeSpecified = describeSpecified || f.Name == "describe"
		versionSpecified = versionSpecified || f.Name == "version"
	})
	if describeSpecified {
		if !*showDescription || len(args) != 1 || len(fs.Args()) != 0 {
			writeDiagnostic(stderr, "sluice: --describe must be used alone and set to true\n")
			return 2
		}
		return metaOutputStatus(stderr, "description", printDescription(stdout))
	}
	if versionSpecified {
		if !*showVersion || len(args) != 1 || len(fs.Args()) != 0 {
			writeDiagnostic(stderr, "sluice: --version must be used alone and set to true\n")
			return 2
		}
		_, err := fmt.Fprintf(stdout, "sluice %s\n", currentVersion())
		return metaOutputStatus(stderr, "version", err)
	}

	cfg, err := parseConfigWithEventsFD(modeValue, openValue, closeValue, eventsFDValue, pidfileValue, fs.Args())
	if err != nil {
		writeDiagnostic(stderr, "sluice: %v\n", err)
		return 2
	}
	status, undo := runStateMachineRelease(stdin, stdout, stderr, cfg, armEvent)
	*release = undo
	return status
}

// metaOutputStatus maps the write result of --help, --version or --describe to
// an exit status. A downstream disconnect is a normal end (exit 0, no
// diagnostic; interface spec C1, SPEC D-3); any other write error exits 1.
func metaOutputStatus(stderr io.Writer, what string, err error) int {
	if err == nil || isDownstreamDisconnect(err) {
		return 0
	}
	writeDiagnostic(stderr, "sluice: cannot write %s: %v\n", what, err)
	return 1
}

// Go's parser accepts either dash spelling; diagnostics use the documented one.
func longOptionDiagnostic(message string) string {
	for _, prefix := range []string{"flag provided but not defined: -", "flag needs an argument: -"} {
		if strings.HasPrefix(message, prefix) {
			return strings.Replace(message, prefix, prefix+"-", 1)
		}
	}
	for _, marker := range []string{" for flag -", " for -"} {
		if index := strings.LastIndex(message, marker); index >= 0 {
			return message[:index] + strings.Replace(message[index:], marker, marker+"-", 1)
		}
	}
	return message
}

func parseConfigWithEventsFD(modeValue, openValue, closeValue, eventsFDValue, pidfileValue singleValue, args []string) (config, error) {
	if !openValue.set {
		return config{}, errors.New("--open is required")
	}
	if !closeValue.set {
		return config{}, errors.New("--close is required")
	}

	var cfg config
	if eventsFDValue.set {
		fd, err := parseEventsFD(eventsFDValue.value)
		if err != nil {
			return config{}, err
		}
		cfg.eventsFD = fd
		cfg.eventsFDSet = true
	}
	if pidfileValue.set {
		if pidfileValue.value == "" {
			return config{}, errors.New("--pidfile requires a non-empty path")
		}
		if !pidfileSupported {
			return config{}, errors.New("--pidfile is not supported on this platform")
		}
		// Resolved now so that a later change of the working directory cannot
		// move the file (SPEC §7).
		path, err := filepath.Abs(pidfileValue.value)
		if err != nil {
			return config{}, fmt.Errorf("invalid --pidfile path %q: %w", pidfileValue.value, err)
		}
		cfg.pidfile = path
	}
	switch modeValue.value {
	case "block":
		cfg.mode = modeBlock
	case "discard":
		cfg.mode = modeDiscard
	default:
		return config{}, fmt.Errorf("invalid --mode %q: want block or discard", modeValue.value)
	}

	var err error
	if cfg.open, err = parseEvent(openValue.value); err != nil {
		return config{}, fmt.Errorf("invalid --open event: %w", err)
	}
	if cfg.close, err = parseEvent(closeValue.value); err != nil {
		return config{}, fmt.Errorf("invalid --close event: %w", err)
	}
	if cfg.open.kind == eventDuration && cfg.open.duration == 0 &&
		cfg.close.kind == eventDuration && cfg.close.duration == 0 {
		return config{}, errors.New("--open and --close cannot both be zero-duration events")
	}
	if err := validateEventPlatform(cfg.open); err != nil {
		return config{}, fmt.Errorf("invalid --open event: %w", err)
	}
	if err := validateEventPlatform(cfg.close); err != nil {
		return config{}, fmt.Errorf("invalid --close event: %w", err)
	}

	if len(args) != 1 {
		return config{}, errors.New("exactly one initial state (open or closed) is required")
	}
	switch args[0] {
	case "open":
		cfg.initial = stateOpen
	case "closed":
		cfg.initial = stateClosed
	default:
		return config{}, fmt.Errorf("invalid initial state %q: want open or closed", args[0])
	}
	return cfg, nil
}

const maxEventsFD = 1<<31 - 1

func parseEventsFD(value string) (uintptr, error) {
	parsedValue := strings.TrimPrefix(value, "+")
	// Parse with 64 bits on every GOARCH so that the range check below reports
	// the maximum on 32-bit targets too, rather than a ParseUint range error.
	fd, err := strconv.ParseUint(parsedValue, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid file descriptor for --events-fd: %w", err)
	}
	if fd < 3 {
		return 0, errors.New("--events-fd must be at least 3")
	}
	// The same limit on every OS: Unix descriptors are signed 32-bit values, and
	// checking it here keeps Windows from failing later (SPEC §6.2, Q-3).
	if fd > maxEventsFD {
		return 0, fmt.Errorf("--events-fd must be at most %d", maxEventsFD)
	}
	return uintptr(fd), nil
}

func parseEvent(value string) (event, error) {
	prefix, detail, ok := strings.Cut(value, ":")
	if !ok || detail == "" {
		return event{}, errors.New("event must be signal:USR1, signal:USR2, or duration:DURATION")
	}

	switch prefix {
	case "signal":
		switch detail {
		case "USR1", "SIGUSR1":
			return event{kind: eventSignal, signal: "USR1"}, nil
		case "USR2", "SIGUSR2":
			return event{kind: eventSignal, signal: "USR2"}, nil
		default:
			return event{}, fmt.Errorf("unsupported signal %q", detail)
		}
	case "duration":
		duration, err := time.ParseDuration(detail)
		if err != nil {
			return event{}, fmt.Errorf("invalid duration %q: %w", detail, err)
		}
		if duration < 0 {
			return event{}, errors.New("duration must not be negative")
		}
		return event{kind: eventDuration, duration: duration}, nil
	default:
		return event{}, fmt.Errorf("unsupported event type %q", prefix)
	}
}

func armEvent(e event) (armedEvent, error) {
	if e.kind == eventDuration {
		if e.duration == 0 {
			eventCh := make(chan struct{}, 1)
			eventCh <- struct{}{}
			return armedEvent{ch: eventCh, stop: func() {}}, nil
		}
		timer := time.NewTimer(e.duration)
		done := make(chan struct{})
		eventCh := make(chan struct{}, 1)
		go func() {
			select {
			case <-timer.C:
				eventCh <- struct{}{}
			case <-done:
			}
		}()
		var stopOnce sync.Once
		return armedEvent{
			ch: eventCh,
			stop: func() {
				stopOnce.Do(func() {
					timer.Stop()
					close(done)
				})
			},
		}, nil
	}
	if e.kind == eventSignal {
		return armSignal(e)
	}
	return armedEvent{}, errors.New("unknown event kind")
}

type gatedReader struct {
	source  io.Reader
	mu      sync.Mutex
	enabled bool
	changed chan struct{}
}

func newGatedReader(source io.Reader) *gatedReader {
	return &gatedReader{source: inputErrorTagger{r: source}, changed: make(chan struct{})}
}

func (r *gatedReader) setEnabled(enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled == enabled {
		return
	}
	r.enabled = enabled
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *gatedReader) waitUntilEnabled() {
	for {
		r.mu.Lock()
		if r.enabled {
			r.mu.Unlock()
			return
		}
		changed := r.changed
		r.mu.Unlock()
		<-changed
	}
}

func (r *gatedReader) Read(p []byte) (int, error) {
	r.waitUntilEnabled()
	n, err := r.source.Read(p)
	if err == io.EOF {
		// A read can begin OPEN and return EOF after CLOSED. Defer that
		// result until reads are enabled again, including any final bytes.
		r.waitUntilEnabled()
	}
	return n, err
}

type stateWriter struct {
	destination io.Writer
	mu          sync.Mutex
	open        bool
	mode        streamMode
	changed     chan struct{}
}

func (w *stateWriter) setState(state streamState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	open := state == stateOpen
	if w.open == open {
		return
	}
	w.open = open
	close(w.changed)
	w.changed = make(chan struct{})
}

func (w *stateWriter) Write(p []byte) (int, error) {
	for {
		w.mu.Lock()
		if w.open {
			destination := w.destination
			w.mu.Unlock()
			// Keep state transitions independent of a blocked destination write.
			return destination.Write(p)
		}
		if w.mode == modeDiscard {
			w.mu.Unlock()
			return len(p), nil
		}
		// Retain the current io.Copy chunk if an OPEN read finishes after
		// CLOSED; returning success here would silently discard those bytes.
		changed := w.changed
		w.mu.Unlock()
		<-changed
	}
}

type stream struct {
	reader *gatedReader
	writer *stateWriter
	mode   streamMode
}

func newStream(source io.Reader, destination io.Writer, mode streamMode) *stream {
	return &stream{
		reader: newGatedReader(source),
		writer: &stateWriter{destination: destination, mode: mode, changed: make(chan struct{})},
		mode:   mode,
	}
}

func (s *stream) setState(state streamState) {
	if state == stateClosed {
		// Gate reads (including in-flight EOF) before publishing CLOSED to
		// the writer; otherwise EOF can escape between the gate updates.
		s.reader.setEnabled(s.mode == modeDiscard)
		s.writer.setState(state)
		return
	}
	// Release retained writes before allowing reads to resume.
	s.writer.setState(state)
	s.reader.setEnabled(true)
}

func runStateMachine(stdin io.Reader, stdout, stderr io.Writer, cfg config) int {
	return runStateMachineWithArmer(stdin, stdout, stderr, cfg, armEvent)
}

// runStateMachineWithArmer is runStateMachineRelease for in-process callers: it
// also undoes the termination-signal subscription made for --pidfile.
func runStateMachineWithArmer(stdin io.Reader, stdout, stderr io.Writer, cfg config, arm func(event) (armedEvent, error)) int {
	status, release := runStateMachineRelease(stdin, stdout, stderr, cfg, arm)
	release()
	return status
}

// runStateMachineRelease runs the state machine and returns the exit status
// with the function that undoes the termination-signal subscription. Startup
// follows SPEC §10.1: events-fd validation, termination capture (only with
// --pidfile), the event that leaves the initial state, the PID file, the
// startup transition, then stdin. Every path that returns a status removes the
// PID file first and only then writes its diagnostic (shared spec C6).
func runStateMachineRelease(stdin io.Reader, stdout, stderr io.Writer, cfg config, arm func(event) (armedEvent, error)) (int, func()) {
	stream := newStream(stdin, stdout, cfg.mode)
	state := cfg.initial
	// Every writer of stderr that can run concurrently with another goes
	// through this one wrapper: primary diagnostics, the one-time events
	// warning, and the PID file removal warning of the termination watcher.
	if stderr != nil {
		stderr = &serialWriter{w: stderr}
	}
	var emitter *eventEmitter
	if cfg.eventsFDSet {
		var emitterErr error
		emitter, emitterErr = newEventEmitterChecked(cfg.eventsFD, stderr, time.Now)
		if emitterErr != nil {
			writeDiagnostic(stderr, "sluice: %v\n", emitterErr)
			return 2, func() {}
		}
		defer emitter.close()
	}

	// Termination signals are caught only with --pidfile (SPEC D-1), after
	// every check that can still fail with 2, so a pre-start error needs no
	// cleanup. The process path never unsubscribes: after an exit cause was
	// claimed, a later signal must still reach the watcher instead of killing
	// the process with the default action while a diagnostic is written.
	pidfile := newPidfileRuntime(cfg.pidfile, stderr)
	release := pidfile.stopWatching

	if cfg.open.kind == eventSignal || cfg.close.kind == eventSignal {
		// Defer process-wide signal changes until event output setup has succeeded.
		prepareSignalHandling()
	}

	armed, err := arm(eventForState(cfg, state))
	if err != nil {
		// Claim the exit like every other status-returning path: a termination
		// that claimed it first decides the outcome.
		pidfile.finishNormal()
		writeDiagnostic(stderr, "sluice: cannot arm event: %v\n", err)
		return 1, release
	}
	defer func() {
		armed.stop()
	}()

	// The PID file is created once the event that leaves the initial state is
	// armed, so its appearance means signals sent from then on are received
	// (SPEC §7, Q-5). It comes before any event is written and before stdin is
	// read, so a creation failure leaves no side effect. An initial event that
	// is already due does not skip it.
	if created, err := pidfile.publish(); err != nil {
		if !pidfile.claimCreateFailure() {
			// A termination signal claimed the exit first and ends the process
			// by that signal; the diagnostic is reported but may be lost.
			writeDiagnostic(stderr, "sluice: %v\n", err)
			pidfile.wait()
		}
		armed.stop()
		pidfile.failureCleanedUp()
		writeDiagnostic(stderr, "sluice: %v\n", err)
		return 2, release
	} else if !created {
		pidfile.wait()
	}

	// Resolve one already-ready event before enabling stdin. Startup publishes
	// state once, after this readiness check and before stdin starts; unlike the
	// loop below, it does not publish each transition immediately. This keeps a
	// zero duration transition immediate even when stdin already contains data.
	select {
	case <-armed.ch:
		nextState := stateOpen
		if state == stateOpen {
			nextState = stateClosed
		}
		next, armErr := arm(eventForState(cfg, nextState))
		if armErr != nil {
			pidfile.finishNormal()
			writeDiagnostic(stderr, "sluice: cannot arm event: %v\n", armErr)
			return 1, release
		}
		armed.stop()
		armed = next
		state = nextState
	default:
	}

	stream.setState(state)
	if state != cfg.initial {
		// Once a termination has begun no event is written; it owns the exit.
		if !pidfile.emit(func() { emitter.emit(streamStateEvent(state)) }) {
			pidfile.wait()
		}
	}
	// A termination that began meanwhile owns the exit: do not start reading.
	if pidfile.ending() {
		pidfile.wait()
	}
	copyResult := make(chan error, 1)
	go func() {
		_, err := io.Copy(stream.writer, stream.reader)
		copyResult <- err
	}()

	for {
		select {
		case err := <-copyResult:
			// Claim the exit and remove the PID file before any diagnostic,
			// which can stall on a full stderr (shared spec C6).
			pidfile.finishNormal()
			if err != nil {
				if isStdoutDisconnect(err) {
					return 0, release
				}
				writeDiagnostic(stderr, "sluice: I/O error: %v\n", err)
				return 1, release
			}
			return 0, release

		case <-armed.ch:
			// Preserve this order: determine next state, arm its condition, stop
			// the current condition, update state, publish it, then emit the
			// lifecycle event. Arming first avoids a watcher gap and ensures the
			// next condition is ready before the new state is published.
			nextState := stateOpen
			if state == stateOpen {
				nextState = stateClosed
			}
			next, armErr := arm(eventForState(cfg, nextState))
			if armErr != nil {
				pidfile.finishNormal()
				writeDiagnostic(stderr, "sluice: cannot arm event: %v\n", armErr)
				return 1, release
			}
			armed.stop()
			armed = next
			state = nextState
			stream.setState(state)
			// Decided under the lifecycle lock: no event is written once a
			// termination began, whichever started first (SPEC §6.1).
			if !pidfile.emit(func() { emitter.emit(streamStateEvent(state)) }) {
				pidfile.wait()
			}
		}
	}
}

func streamStateEvent(state streamState) string {
	if state == stateOpen {
		return "stream-open"
	}
	return "stream-closed"
}

func eventForState(cfg config, state streamState) event {
	if state == stateOpen {
		return cfg.close
	}
	return cfg.open
}

// inputError marks a failure that came from reading stdin. An EPIPE on the
// input side is not a downstream disconnect and must stay an error (SPEC §4,
// §9), so it is told apart from output write failures by type.
type inputError struct{ err error }

func (e *inputError) Error() string { return e.err.Error() }
func (e *inputError) Unwrap() error { return e.err }

// inputErrorTagger wraps non-EOF read errors of the input in *inputError. It
// only forwards Read; EOF stays unwrapped so end-of-input detection is
// unchanged.
type inputErrorTagger struct{ r io.Reader }

func (t inputErrorTagger) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		err = &inputError{err: err}
	}
	return n, err
}

// isStdoutDisconnect reports whether a stream failure is the downstream reader
// going away (stdout EPIPE), which ends the run with exit 0 and no diagnostic
// or event (SPEC §10.2; interface spec C5).
func isStdoutDisconnect(err error) bool {
	var inputErr *inputError
	return isDownstreamDisconnect(err) && !errors.As(err, &inputErr)
}
