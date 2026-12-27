//go:build !(linux || darwin || freebsd || netbsd || openbsd)

package main

import "os"

// On platforms without termios the password is read as a visible line, and
// terminalPasswords warns before the first prompt (REQ-0035 review P2-28:
// the comment promised a warning that was never printed).
func isTerminal(*os.File) bool { return false }

// canHideInput reports whether this build can switch terminal echo off.
const canHideInput = false

func withoutEcho(_ *os.File, read func() (string, error)) (string, error) { return read() }
