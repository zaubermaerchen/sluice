//go:build !aix && !android && !darwin && !dragonfly && !freebsd && !illumos && !ios && !linux && !netbsd && !openbsd && !solaris

package main

// This file is the non-Unix counterpart of sigpipe_unix.go: these platforms
// have no SIGPIPE, and a downstream disconnect stays an ordinary write error
// that exits 1 with a diagnostic (SPEC §10.2, D-4).

// subscribeSIGPIPE does nothing: these platforms have no SIGPIPE to subscribe.
func subscribeSIGPIPE() {}

// isDownstreamDisconnect always reports false on non-Unix platforms.
func isDownstreamDisconnect(error) bool { return false }
