package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
)

const authUsage = `usage:
  aasd auth create-user <principal-key> -position <POSITION> [-name <display name>] [store flags]
  aasd auth reset-password <principal-key> -reason <text> [store flags]

create-user gives a human login its first password. A fresh install seeds
its human principals (for example cpa-griffin, founder-director-01) without
a password, so run create-user once for each person who signs in from the
browser. reset-password replaces an existing password and signs that person
out everywhere.

The password is never taken from the command line: it is read from the
terminal with echo off (12–256 characters, asked twice). When standard input
is not a terminal, the first two lines are the password and its confirmation.

store flags (same as the server): -data-dir, -db, -database-url, -evidence-dir
`

// passwordSource reads one secret after showing prompt on out.
type passwordSource func(prompt string) (string, error)

// terminalPasswords reads from in: echo off when in is a terminal, plain
// lines otherwise (scripts and tests pipe them).
func terminalPasswords(in *os.File, out io.Writer) passwordSource {
	reader := bufio.NewReader(in)
	readLine := func() (string, error) {
		line, err := reader.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", fmt.Errorf("read password: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	tty := isTerminal(in)
	return func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		if !tty {
			return readLine()
		}
		s, err := withoutEcho(in, readLine)
		fmt.Fprintln(out)
		return s, err
	}
}

func askNewPassword(read passwordSource, prompt string) (string, error) {
	first, err := read(prompt)
	if err != nil {
		return "", err
	}
	second, err := read("Confirm password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", fmt.Errorf("%w: Passwords do not match.", app.ErrOperatorInput)
	}
	return first, nil
}

// runAuth is the local, trusted-operator account command (the reference's
// backend/app/auth_cli.py password paths). It opens the same store the
// server would, migrates it and seeds a fresh install first, so the seeded
// human principals exist before their first password is set.
func runAuth(ctx context.Context, args []string, read passwordSource, out io.Writer, now time.Time) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(out, authUsage)
		return errors.New("missing action")
	}
	action, rest := args[0], args[1:]
	var key string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		key, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("aasd auth "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, authUsage) }
	cfg := storeFlags(fs)
	position := fs.String("position", "", "position id (create-user)")
	name := fs.String("name", "", "display name (create-user; defaults to the key)")
	reason := fs.String("reason", "", "why the password is reset (reset-password)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if key == "" {
		key = fs.Arg(0)
	}
	if key == "" {
		fmt.Fprint(out, authUsage)
		return errors.New("missing principal key")
	}
	switch action {
	case "create-user":
		if *position == "" {
			fmt.Fprint(out, authUsage)
			return errors.New("create-user needs -position")
		}
	case "reset-password":
		if *reason == "" {
			fmt.Fprint(out, authUsage)
			return errors.New("reset-password needs -reason")
		}
	default:
		fmt.Fprint(out, authUsage)
		return fmt.Errorf("unknown action %q", action)
	}

	opened, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer opened.store.Close()
	if err := ensureSeeded(ctx, opened.store, now.UTC()); err != nil {
		return err
	}

	switch action {
	case "create-user":
		password, err := askNewPassword(read, "Password (12–256 characters): ")
		if err != nil {
			return err
		}
		if _, err := app.CreateUser(ctx, opened.store, key, *name, *position, password, now.Unix()); err != nil {
			return err
		}
		fmt.Fprintln(out, "Human account created. Sign in using its principal key.")
	case "reset-password":
		password, err := askNewPassword(read, "New password (12–256 characters): ")
		if err != nil {
			return err
		}
		if err := app.ResetPassword(ctx, opened.store, key, *reason, password, now.Unix()); err != nil {
			return err
		}
		fmt.Fprintln(out, "Done. The change takes effect on the next request.")
	}
	return nil
}
