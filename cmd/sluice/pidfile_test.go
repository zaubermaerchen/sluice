package main

// This file verifies, on every platform, that --pidfile misuse is a pre-start
// error (exit 2, nothing on stdout, no file), that the meta-information
// options never create a PID file, and the --describe and documentation
// additions for --pidfile (SPEC §3, §7, §8, §9).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// untouchedStdin fails the test if stdin is read.
type untouchedStdin struct{ t *testing.T }

func (r untouchedStdin) Read([]byte) (int, error) {
	r.t.Error("stdin was read")
	return 0, os.ErrInvalid
}

func TestPidfileMisuseIsPreStartError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.pid")
	base := []string{"--open", "duration:1h", "--close", "duration:1h"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"duplicate":          {append([]string{"--pidfile", path, "--pidfile=" + path}, append(base, "open")...), "flag specified more than once"},
		"duplicate equals":   {append([]string{"--pidfile=" + path, "--pidfile=" + path}, append(base, "open")...), "flag specified more than once"},
		"empty equals":       {append([]string{"--pidfile="}, append(base, "open")...), "--pidfile requires a non-empty path"},
		"empty separate":     {append([]string{"--pidfile", ""}, append(base, "open")...), "--pidfile requires a non-empty path"},
		"missing value":      {[]string{"--pidfile"}, "flag needs an argument: --pidfile"},
		"after state":        {append(append([]string{}, base...), "open", "--pidfile", path), "argument order: option --pidfile must precede the initial state"},
		"value looks option": {[]string{"--pidfile", "--describe"}, "--open is required"},
		"version with it":    {[]string{"--version", "--pidfile", path}, "--version must be used alone"},
		"describe with it":   {[]string{"--describe", "--pidfile", path}, "--describe must be used alone"},
	} {
		t.Run(name, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			if status := runWithIO(untouchedStdin{t}, &output, &diagnostics, tc.args); status != 2 {
				t.Fatalf("status = %d, want 2; diagnostics = %q", status, diagnostics.String())
			}
			if output.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", output.String())
			}
			if !strings.Contains(diagnostics.String(), tc.want) {
				t.Fatalf("diagnostics = %q, want %q", diagnostics.String(), tc.want)
			}
			if pathExists(path) || pathExists("--describe") {
				t.Fatal("a pre-start error created the PID file")
			}
		})
	}
}

func TestPidfileIsNotCreatedByMetaInformationOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sluice.pid")
	for _, args := range [][]string{
		{"--help", "--pidfile", path},
		{"--pidfile", path, "-h"},
		{"--pidfile=", "--help"},
		{"--pidfile", path, "--pidfile", path, "--help"},
	} {
		var output, diagnostics bytes.Buffer
		if status := runWithIO(untouchedStdin{t}, &output, &diagnostics, args); status != 0 {
			t.Fatalf("run(%q) status = %d, diagnostics = %q", args, status, diagnostics.String())
		}
		if !strings.Contains(output.String(), "Usage of sluice:") {
			t.Fatalf("run(%q) did not print help: %q", args, output.String())
		}
		if pathExists(path) {
			t.Fatalf("run(%q) created the PID file", args)
		}
	}
}

func TestPidfilePathIsResolvedToAbsolute(t *testing.T) {
	if !pidfileSupported {
		t.Skip("--pidfile is a pre-start error on this platform")
	}
	dir := t.TempDir()
	// t.Chdir needs Go 1.24; the module supports 1.22. The working directory is
	// process-wide, so this test is not parallel and restores it.
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	open := singleValue{value: "duration:1h", set: true}
	cfg, err := parseConfigWithEventsFD(singleValue{value: "block"}, open, open, singleValue{}, singleValue{value: "rel.pid", set: true}, []string{"open"})
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wd, "rel.pid"); cfg.pidfile != want {
		t.Fatalf("pidfile = %q, want the absolute %q", cfg.pidfile, want)
	}
}

func TestHelpDocumentsPidfile(t *testing.T) {
	var output bytes.Buffer
	if status := runWithIO(untouchedStdin{t}, &output, &bytes.Buffer{}, []string{"--help"}); status != 0 {
		t.Fatalf("status = %d", status)
	}
	help := strings.Join(strings.Fields(output.String()), " ")
	for _, want := range []string{
		"[--pidfile PATH]",
		"--pidfile PATH",
		"writable only by the current user",
		"SIGTERM, SIGINT, and SIGHUP",
		"Unix-like systems only",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("--help is missing %q", want)
		}
	}
}

// wantCapabilitiesJSON is the SPEC §8 value for the platform this test binary
// was built for.
func wantCapabilitiesJSON() string {
	if pidfileSupported {
		return `{"pidfile":true,"events_fd":{"profile":"best-effort"}}`
	}
	if supported, _, _ := eventFDPlatform(); supported {
		return `{"events_fd":{"profile":"best-effort"}}`
	}
	return `{}`
}

func TestDescribeCapabilitiesMatchThePlatform(t *testing.T) {
	var output bytes.Buffer
	if status := runWithIO(untouchedStdin{t}, &output, &bytes.Buffer{}, []string{"--describe"}); status != 0 {
		t.Fatalf("status = %d", status)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(output.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if got := string(document["capabilities"]); got != wantCapabilitiesJSON() {
		t.Fatalf("capabilities = %s, want %s", got, wantCapabilitiesJSON())
	}
}

func TestDescribeCapabilitiesAreExactPerPlatformClass(t *testing.T) {
	// Pins the SPEC §8 values without going through the platform constants.
	for name, tc := range map[string]struct {
		pidfile, events bool
		want            string
	}{
		"unix":    {true, true, `{"pidfile":true,"events_fd":{"profile":"best-effort"}}`},
		"windows": {false, true, `{"events_fd":{"profile":"best-effort"}}`},
		"other":   {false, false, `{}`},
	} {
		raw, err := json.Marshal(newCapabilitiesFor(tc.pidfile, tc.events))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: capabilities = %s, want %s", name, raw, tc.want)
		}
	}
}

func TestDescribeListsPidfileRegardlessOfPlatform(t *testing.T) {
	raw, err := json.Marshal(newDescription())
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		CLISchema struct {
			Usage   string `json:"usage"`
			Options []struct {
				Name      string   `json:"name"`
				Type      string   `json:"type"`
				Required  bool     `json:"required"`
				Conflicts []string `json:"conflicts"`
			} `json:"options"`
		} `json:"cli_schema"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(document.CLISchema.Usage, "[--pidfile PATH]") {
		t.Errorf("usage = %q, want it to show --pidfile", document.CLISchema.Usage)
	}
	conflictsWithPidfile := map[string]bool{}
	var found bool
	for _, option := range document.CLISchema.Options {
		if option.Name == "--pidfile" {
			found = true
			if option.Type != "path" || option.Required {
				t.Errorf("--pidfile = %#v", option)
			}
		}
		for _, conflict := range option.Conflicts {
			if conflict == "--pidfile" {
				conflictsWithPidfile[option.Name] = true
			}
		}
	}
	if !found {
		t.Fatal("--pidfile is not listed in cli_schema")
	}
	for _, name := range []string{"--describe", "--version"} {
		if !conflictsWithPidfile[name] {
			t.Errorf("%s does not list --pidfile as a conflict", name)
		}
	}
}

func readmeText(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDocumentationDescribesPidfileAndCapabilities(t *testing.T) {
	readme := strings.Join(strings.Fields(strings.ReplaceAll(readmeText(t), "`", "")), " ")
	for _, want := range []string{
		"## --pidfile",
		"--pidfile PATH",
		"--pidfile=PATH",
		"writable only by the user",
		"RuntimeDirectory=",
		"$XDG_RUNTIME_DIR",
		"SIGKILL",
		"reused",
		"SIGTERM, SIGINT, and SIGHUP",
		`{"pidfile":true,"events_fd":{"profile":"best-effort"}}`,
		"held chunk",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md is missing --pidfile documentation %q", want)
		}
	}
}
