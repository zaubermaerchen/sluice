package main

// This file defines and renders sluice's machine-readable CLI description.

import (
	"encoding/json"
	"io"
)

type description struct {
	SchemaVersion   int               `json:"schema_version"`
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	CLISchema       cliDescription    `json:"cli_schema"`
	StreamSemantics streamDescription `json:"stream_semantics"`
	StateMachine    stateDescription  `json:"state_machine"`
	SideEffects     []sideEffect      `json:"side_effects"`
	// Capabilities is appended after the v0.2.x fields so their order is
	// unchanged (SPEC §8).
	Capabilities capabilitiesDescription `json:"capabilities"`
}

// capabilitiesDescription lists only the optional features that work on the
// running platform (shared spec C2). With none it encodes as {}.
type capabilitiesDescription struct {
	Pidfile  bool                `json:"pidfile,omitempty"`
	EventsFD *eventsFDCapability `json:"events_fd,omitempty"`
}

type eventsFDCapability struct {
	Profile string `json:"profile"`
}

// newCapabilitiesFor takes the platform facts as arguments so the three
// SPEC §8 values can be tested without the platform constants.
func newCapabilitiesFor(pidfile, eventsFD bool) capabilitiesDescription {
	capabilities := capabilitiesDescription{Pidfile: pidfile}
	if eventsFD {
		capabilities.EventsFD = &eventsFDCapability{Profile: "best-effort"}
	}
	return capabilities
}

func newCapabilities() capabilitiesDescription {
	eventsFD, _, _ := eventFDPlatform()
	return newCapabilitiesFor(pidfileSupported, eventsFD)
}

type cliDescription struct {
	Usage       string                   `json:"usage"`
	Options     []cliOptionDescription   `json:"options"`
	EventForms  []eventFormDescription   `json:"event_forms"`
	Arguments   []cliArgumentDescription `json:"arguments"`
	Constraints []string                 `json:"constraints,omitempty"`
}

type cliOptionDescription struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Required   bool     `json:"required"`
	Repeatable bool     `json:"repeatable"`
	Default    string   `json:"default,omitempty"`
	Values     []string `json:"values,omitempty"`
	Minimum    int      `json:"minimum,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
	Conflicts  []string `json:"conflicts,omitempty"`
	Standalone bool     `json:"standalone,omitempty"`
}

type eventFormDescription struct {
	Name          string   `json:"name"`
	Syntax        []string `json:"syntax"`
	Supported     bool     `json:"supported"`
	UnsupportedOn []string `json:"unsupported_on,omitempty"`
	ValueFormat   string   `json:"value_format,omitempty"`
	NonNegative   *bool    `json:"non_negative,omitempty"`
	ZeroAllowed   *bool    `json:"zero_allowed,omitempty"`
}

type cliArgumentDescription struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Required  bool     `json:"required"`
	Values    []string `json:"values,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

type streamDescription struct {
	Stdin   streamInterfaceDescription `json:"stdin"`
	Stdout  streamInterfaceDescription `json:"stdout"`
	Stderr  streamInterfaceDescription `json:"stderr"`
	EventFD streamInterfaceDescription `json:"event_fd"`
}

type streamInterfaceDescription struct {
	Role                    string   `json:"role"`
	Description             string   `json:"description"`
	Supported               bool     `json:"supported"`
	Format                  string   `json:"format,omitempty"`
	Option                  string   `json:"option,omitempty"`
	AcceptedDescriptorTypes []string `json:"accepted_descriptor_types,omitempty"`
	RequiredNonblockingMode string   `json:"required_nonblocking_mode,omitempty"`
}

type stateDescription struct {
	InitialState              string            `json:"initial_state"`
	InitialStateArgument      string            `json:"initial_state_argument"`
	States                    []string          `json:"states"`
	Events                    []string          `json:"events"`
	EventFDEvents             []string          `json:"event_fd_events"`
	Transitions               []stateTransition `json:"transitions"`
	Repeating                 bool              `json:"repeating"`
	ArmsOnlyCurrentStateEvent bool              `json:"arms_only_current_state_event"`
	SameEventToggles          bool              `json:"same_event_toggles"`
	DurationArming            string            `json:"duration_arming"`
	EOFBehavior               string            `json:"eof_behavior"`
	InFlightBoundary          string            `json:"in_flight_boundary"`
}

type stateTransition struct {
	From           string `json:"from"`
	Event          string `json:"event"`
	To             string `json:"to"`
	LifecycleEvent string `json:"lifecycle_event"`
}

type sideEffect struct{}

func newDescription() description {
	durationNonNegative := true
	durationZeroAllowed := true
	return description{
		SchemaVersion: 1,
		Name:          "sluice",
		Version:       currentVersion(),
		CLISchema: cliDescription{
			Usage: "sluice [--mode block|discard] [--events-fd N] [--pidfile PATH] --open EVENT --close EVENT open|closed",
			Constraints: []string{
				"--open and --close cannot both be zero-duration events",
				"Options must precede the initial state; an option after the state is an argument-order error.",
				"Existing single-dash long options remain accepted for compatibility; documentation, help, and diagnostics use --long-option.",
				"Help takes priority over all other arguments regardless of order, writes to stdout, and exits with code 0.",
				"Parse errors write to stderr, exit with code 2, and include a short --help hint without full usage.",
				"Configuration and startup validation errors write to stderr and exit with code 2 without full usage.",
				"Runtime I/O errors write one diagnostic line to stderr and exit with code 1 without usage. Every diagnostic that sluice writes before exiting, including parse and validation errors, is written with a single write that sluice waits for at most 200ms, so a closed or stalled stderr does not change the exit status; if stderr does not accept the write in that time, the diagnostic may be lost. The one-time --events-fd warning is not waited for.",
				"If stdout's reader disconnects (a write fails with EPIPE), sluice exits with code 0 without a diagnostic or event on Unix, and with code 1 and a diagnostic on other platforms; the same applies to --help, --version and --describe output. A stdin read error is never treated as a downstream disconnect. Other write errors exit with code 1.",
			},
			Options: []cliOptionDescription{
				{
					Name:       "--describe",
					Type:       "boolean",
					Conflicts:  []string{"--version", "--mode", "--open", "--close", "--events-fd", "--pidfile", "INITIAL_STATE"},
					Standalone: true,
				},
				{
					Name:       "--help",
					Type:       "boolean",
					Repeatable: true,
					Aliases:    []string{"-h"},
				},
				{
					Name:       "--version",
					Type:       "boolean",
					Conflicts:  []string{"--describe", "--mode", "--open", "--close", "--events-fd", "--pidfile", "INITIAL_STATE"},
					Standalone: true,
				},
				{
					Name:    "--mode",
					Type:    "enum",
					Default: "block",
					Values:  []string{"block", "discard"},
				},
				{Name: "--open", Type: "event", Required: true},
				{Name: "--close", Type: "event", Required: true},
				{Name: "--events-fd", Type: "fd", Minimum: 3},
				// Listed on every platform; capabilities says where it works.
				{Name: "--pidfile", Type: "path"},
			},
			EventForms: []eventFormDescription{
				{
					Name:          "signal",
					Syntax:        []string{"signal:USR1", "signal:SIGUSR1", "signal:USR2", "signal:SIGUSR2"},
					Supported:     signalsSupportedOnPlatform(),
					UnsupportedOn: []string{"js", "plan9", "wasip1", "windows"},
				},
				{
					Name:        "duration",
					Syntax:      []string{"duration:DURATION"},
					Supported:   true,
					ValueFormat: "go-duration",
					NonNegative: &durationNonNegative,
					ZeroAllowed: &durationZeroAllowed,
				},
			},
			Arguments: []cliArgumentDescription{
				{
					Name:      "INITIAL_STATE",
					Type:      "state",
					Required:  true,
					Values:    []string{"open", "closed"},
					Conflicts: []string{"--describe", "--version"},
				},
			},
		},
		StreamSemantics: descriptionStreamSemantics(),
		StateMachine: stateDescription{
			InitialState:         "positional argument",
			InitialStateArgument: "open|closed",
			States:               []string{"OPEN", "CLOSED"},
			Events:               []string{"open-event", "close-event"},
			EventFDEvents:        []string{"stream-open", "stream-closed"},
			Transitions: []stateTransition{
				{From: "CLOSED", Event: "open-event", To: "OPEN", LifecycleEvent: "stream-open"},
				{From: "OPEN", Event: "close-event", To: "CLOSED", LifecycleEvent: "stream-closed"},
			},
			Repeating:                 true,
			ArmsOnlyCurrentStateEvent: true,
			SameEventToggles:          true,
			DurationArming:            "A duration starts when its corresponding transition event is armed for the current state, and restarts whenever that state is re-entered. All positive Go durations are accepted, with no fixed minimum duration. Durations are scheduling intervals rather than guarantees of precise state-transition timing. When both conditions repeatedly become ready immediately, very short durations can cause rapid state transitions and high CPU usage. If the opposite condition waits, a short duration alone does not cause continuous transitions.",
			EOFBehavior:               "EOF while OPEN succeeds after forwarded bytes are written; EOF while CLOSED in discard mode succeeds after input is drained; CLOSED block mode does not start new reads; EOF returned by a read already in flight while CLOSED is deferred until OPEN, together with any final bytes. EOF returned while OPEN does not wait for a later OPEN transition. EOF emits no lifecycle event.",
			InFlightBoundary:          "In block mode, a read already in flight when CLOSED may complete; its chunk is held until OPEN, then forwarded exactly once before another read, and no new read starts while CLOSED. A destination write already in flight may complete after CLOSED, so there is no strict transition-boundary cutoff. In discard mode, boundary bytes may be forwarded or discarded according to the transition race. These CLOSED guarantees apply once the transition is complete. While a transition is still underway, boundary bytes may already be forwarded; EOF already accepted while OPEN may complete without another OPEN.",
		},
		SideEffects:  []sideEffect{},
		Capabilities: newCapabilities(),
	}
}

func descriptionStreamSemantics() streamDescription {
	eventFD := eventFDPlatformDescription()
	return streamDescription{
		Stdin: streamInterfaceDescription{
			Role:        "input",
			Supported:   true,
			Description: "Primary input stream. OPEN forwards stdin to stdout; CLOSED block does not read stdin and propagates upstream backpressure; CLOSED discard reads and discards stdin. EOF in OPEN succeeds after forwarded bytes are written; EOF in CLOSED discard succeeds after input is drained; CLOSED block does not start new reads; EOF returned by a read already in flight while CLOSED is deferred until OPEN, together with any final bytes. EOF returned while OPEN does not wait for a later OPEN transition.",
		},
		Stdout: streamInterfaceDescription{
			Role:        "passthrough",
			Supported:   true,
			Description: "Primary output stream containing input bytes forwarded while OPEN. In block mode, an in-flight read's chunk is held until OPEN and forwarded exactly once before another read. In discard mode, bytes are suppressed while CLOSED. A destination write already in flight may complete after CLOSED, so there is no strict transition-boundary cutoff.",
		},
		Stderr: streamInterfaceDescription{
			Role:        "diagnostics",
			Supported:   true,
			Description: "Human-facing diagnostics, warnings, argument errors, and I/O errors; it is separate from the data stream.",
		},
		EventFD: eventFD,
	}
}

func eventFDPlatformDescription() streamInterfaceDescription {
	description := streamInterfaceDescription{
		Role:        "observation",
		Supported:   true,
		Format:      "jsonl",
		Option:      "--events-fd",
		Description: "Optional machine-readable observation plane for committed OPEN/CLOSED transitions. N must be between 3 and 2147483647. On supported platforms the caller must supply a writable FIFO/socket or named pipe that is already in the required nonblocking mode and keep that mode enabled; startup rejects descriptors that fail platform validation with usage status 2 before stdin is read. Sluice duplicates the descriptor without taking ownership of the caller's descriptor or changing its file status flags; on Unix it sets FD_CLOEXEC on the duplicate and on the descriptor number the caller passed. The delivery profile is best-effort. Writes are immediate and nonblocking; a failed write immediately disables further event output and leaves normal stream behavior running. It asynchronously attempts one stderr warning; warning delivery is best effort, and process exit does not wait for the warning to finish. Delivery before process termination is not guaranteed. Primary diagnostics are written independently of the warning, with the same 200ms bound as other diagnostics written before exit. At high event rates, the consumer may not keep up; if the descriptor cannot accept an event, the existing write-failure behavior disables further event output as described above. The initial state and EOF produce no lifecycle event.",
	}
	supported, acceptedTypes, nonblockingMode := eventFDPlatform()
	description.Supported = supported
	description.AcceptedDescriptorTypes = acceptedTypes
	description.RequiredNonblockingMode = nonblockingMode
	if !supported {
		description.Description = "--events-fd is unavailable on this platform; startup rejects it with usage status 2, and normal stream behavior does not use an event descriptor for OPEN/CLOSED observation."
	}
	return description
}

func signalsSupportedOnPlatform() bool {
	return signalEventsSupported
}

func printDescription(out io.Writer) error {
	return json.NewEncoder(out).Encode(newDescription())
}
