//go:build !(linux || darwin || freebsd || netbsd || openbsd)

package main

import "os"

// On platforms without termios the password is read as a visible line;
// runAuth warns before prompting.
func isTerminal(*os.File) bool { return false }

func withoutEcho(_ *os.File, read func() (string, error)) (string, error) { return read() }
