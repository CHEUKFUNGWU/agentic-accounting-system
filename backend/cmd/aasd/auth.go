package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
)

const authUsage = `usage:
  aasd auth create-user <principal-key> -position <POSITION> [-name <display name>] [store flags]
  aasd auth reset-password <principal-key> -reason <text> [store flags]
  aasd auth create-agent <principal-key> -position <POSITION> [-name <display name>] [store flags]
  aasd auth issue-key <principal-key> [-days 1-90, default 90] [store flags]
  aasd auth revoke-key <credential-id> -reason <text> [store flags]
  aasd auth suspend <principal-key> -reason <text> [store flags]
  aasd auth terminate-sessions <principal-key> -reason <text> [store flags]

create-user gives a human login its first password. A fresh install seeds
its human principals (for example cpa-griffin, founder-director-01) without
a password, so run create-user once for each person who signs in from the
browser. reset-password replaces an existing password and signs that person
out everywhere. create-agent adds an agent with no key; issue-key prints a
new aas1. key once (store it in the agent's secret store) and its credential
ID; revoke-key takes that credential ID. suspend disables a person's or an
agent's sessions and keys; terminate-sessions only signs a person out.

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
	warned := false
	return func(prompt string) (string, error) {
		if !canHideInput && !warned {
			warned = true
			fmt.Fprintln(out, "Warning: this platform cannot hide typed input, so the password will be visible as you type it.")
		}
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

// runAuth is the local, trusted-operator account command (the Go port of the
// reference's backend/app/auth_cli.py). It opens the same store the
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
	position := fs.String("position", "", "position id (create-user, create-agent)")
	name := fs.String("name", "", "display name (create-user, create-agent; defaults to the key)")
	reason := fs.String("reason", "", "why (reset-password, revoke-key, suspend, terminate-sessions)")
	days := fs.Int("days", 90, "key lifetime in days, 1-90 (issue-key)")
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
	case "create-user", "create-agent":
		if *position == "" {
			fmt.Fprint(out, authUsage)
			return fmt.Errorf("%s needs -position", action)
		}
	case "reset-password", "revoke-key", "suspend", "terminate-sessions":
		if *reason == "" {
			fmt.Fprint(out, authUsage)
			return fmt.Errorf("%s needs -reason", action)
		}
	case "issue-key":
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
	case "create-agent":
		if _, err := app.CreateAgent(ctx, opened.store, key, *name, *position, now.Unix()); err != nil {
			return err
		}
		fmt.Fprintln(out, "Agent account created. Issue a separate API key to connect it.")
	case "issue-key":
		credID, token, err := app.IssueKey(ctx, opened.store, key, *days, now.Unix())
		if err != nil {
			return err
		}
		line, _ := json.Marshal(map[string]string{"credentialId": credID, "token": token})
		fmt.Fprintln(out, string(line))
		fmt.Fprintln(out, "Store this key securely. It will not be displayed again.")
	case "revoke-key", "suspend", "terminate-sessions":
		var err error
		switch action {
		case "revoke-key":
			err = app.RevokeKey(ctx, opened.store, key, *reason, now.Unix())
		case "suspend":
			err = app.Suspend(ctx, opened.store, key, *reason, now.Unix())
		default:
			err = app.TerminateSessions(ctx, opened.store, key, *reason, now.Unix())
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "Done. The change takes effect on the next request.")
	}
	return nil
}
