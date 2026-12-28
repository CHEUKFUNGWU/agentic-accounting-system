package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

const (
	firstPassword = "correct horse battery"
	newPassword   = "another long passphrase"
)

// answers feeds the given lines to the password prompts in order.
func answers(lines ...string) passwordSource {
	return func(string) (string, error) {
		if len(lines) == 0 {
			return "", fmt.Errorf("no more password lines")
		}
		s := lines[0]
		lines = lines[1:]
		return s, nil
	}
}

type fixture struct {
	t     *testing.T
	store []string // store flags for runAuth
	cfg   func() storeConfig
	now   time.Time
}

func sqliteFixture(t *testing.T) fixture {
	dir := t.TempDir()
	return fixture{
		t:     t,
		store: []string{"-data-dir", dir},
		cfg: func() storeConfig {
			fs := flag.NewFlagSet("t", flag.ContinueOnError)
			c := storeFlags(fs)
			_ = fs.Parse([]string{"-data-dir", dir, "-database-url", ""})
			return c
		},
		now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC),
	}
}

func (f fixture) auth(args []string, read passwordSource) (string, error) {
	var out bytes.Buffer
	err := runAuth(context.Background(), append(args, f.store...), read, &out, f.now)
	return out.String(), err
}

// serve starts the REST server on the same store, the way aasd's run does
// (open, hydrate, seed if fresh), and returns its base URL.
func (f fixture) serve() string {
	f.t.Helper()
	ctx := context.Background()
	opened, err := openStore(ctx, f.cfg())
	if err != nil {
		f.t.Fatalf("open store: %v", err)
	}
	f.t.Cleanup(func() { _ = opened.store.Close() })
	srv := api.New(&api.Dependencies{
		Store: opened.store, EvidenceRoot: opened.evidence, DBPath: opened.sqliteDB,
		Orchestrator: orchestrator.New(opened.store, orchestrator.Options{}),
	})
	if err := srv.HydrateJournals(ctx); err != nil {
		f.t.Fatalf("hydrate: %v", err)
	}
	if err := ensureSeeded(ctx, opened.store, f.now); err != nil {
		f.t.Fatalf("seed: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	f.t.Cleanup(ts.Close)
	return ts.URL
}

func login(t *testing.T, base, user, password string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": password})
	resp, err := http.Post(base+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == "aas_session" {
			return resp.StatusCode, "aas_session=" + c.Value
		}
	}
	return resp.StatusCode, ""
}

func get(t *testing.T, base, path, cookie string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A fresh install seeds cpa-griffin with no password, so nobody can sign in.
// create-user issues the first password, after which the browser login and
// the workspace work.
func TestAuthCreateUserIssuesFirstPasswordOnFreshInstall(t *testing.T) {
	f := sqliteFixture(t)
	if out, err := f.auth([]string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"},
		answers(firstPassword, firstPassword)); err != nil {
		t.Fatalf("create-user: %v\n%s", err, out)
	}
	base := f.serve()
	if code, _ := login(t, base, "cpa-griffin", "wrong password here"); code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", code)
	}
	code, cookie := login(t, base, "cpa-griffin", firstPassword)
	if code != http.StatusOK || cookie == "" {
		t.Fatalf("login with first password: got %d cookie=%q", code, cookie)
	}
	if got := get(t, base, "/api/v1/monolith/workspace", cookie); got != http.StatusOK {
		t.Fatalf("workspace after login: got %d", got)
	}
}

func TestAuthLoginRefusedBeforeFirstPassword(t *testing.T) {
	f := sqliteFixture(t)
	base := f.serve()
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusUnauthorized {
		t.Fatalf("seeded human without a password: got %d, want 401", code)
	}
}

func TestAuthCreateUserRefusals(t *testing.T) {
	f := sqliteFixture(t)
	cases := []struct {
		name string
		args []string
		read passwordSource
		want string
	}{
		{"missing position", []string{"create-user", "cpa-griffin"}, answers(), "needs -position"},
		{"unknown position", []string{"create-user", "cpa-griffin", "-position", "NOPE"}, answers(firstPassword, firstPassword), "valid principal key and position"},
		{"confirmation differs", []string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"}, answers(firstPassword, firstPassword+"x"), "do not match"},
		{"too short", []string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"}, answers("short", "short"), "12–256"},
		{"agent seed gets no password", []string{"create-user", "ap-clerk-01", "-position", "AP_CLERK"}, answers(firstPassword, firstPassword), "different position or kind"},
		{"position change", []string{"create-user", "cpa-griffin", "-position", "ADMIN"}, answers(firstPassword, firstPassword), "different position or kind"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := f.auth(c.args, c.read)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
	// None of the refusals left a password behind.
	base := f.serve()
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusUnauthorized {
		t.Fatalf("after refusals: got %d, want 401", code)
	}
}

func TestAuthCreateUserRefusesSecondPassword(t *testing.T) {
	f := sqliteFixture(t)
	args := []string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"}
	if _, err := f.auth(args, answers(firstPassword, firstPassword)); err != nil {
		t.Fatalf("first create-user: %v", err)
	}
	_, err := f.auth(args, answers(newPassword, newPassword))
	if err == nil || !strings.Contains(err.Error(), "use reset-password") {
		t.Fatalf("second create-user: got %v, want the reset-password refusal", err)
	}
	base := f.serve()
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusOK {
		t.Fatalf("first password must still work: got %d", code)
	}
}

func TestAuthResetPasswordRevokesSessionsAndAudits(t *testing.T) {
	f := sqliteFixture(t)
	if _, err := f.auth([]string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"},
		answers(firstPassword, firstPassword)); err != nil {
		t.Fatalf("create-user: %v", err)
	}
	base := f.serve()
	code, oldCookie := login(t, base, "cpa-griffin", firstPassword)
	if code != http.StatusOK {
		t.Fatalf("login: %d", code)
	}

	if _, err := f.auth([]string{"reset-password", "cpa-griffin"}, answers()); err == nil ||
		!strings.Contains(err.Error(), "needs -reason") {
		t.Fatalf("reset without reason: got %v", err)
	}
	if _, err := f.auth([]string{"reset-password", "ap-clerk-01", "-reason", "x"},
		answers(newPassword, newPassword)); err == nil || !strings.Contains(err.Error(), "Only human accounts") {
		t.Fatalf("reset on an agent: got %v", err)
	}
	if _, err := f.auth([]string{"reset-password", "founder-director-01", "-reason", "x"},
		answers(newPassword, newPassword)); err == nil || !strings.Contains(err.Error(), "use create-user") {
		t.Fatalf("reset before enrollment: got %v", err)
	}
	if out, err := f.auth([]string{"reset-password", "cpa-griffin", "-reason", "forgotten"},
		answers(newPassword, newPassword)); err != nil {
		t.Fatalf("reset-password: %v\n%s", err, out)
	}

	if got := get(t, base, "/api/v1/auth/me", oldCookie); got != http.StatusUnauthorized {
		t.Fatalf("old session after reset: got %d, want 401", got)
	}
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusUnauthorized {
		t.Fatalf("old password after reset: got %d, want 401", code)
	}
	if code, _ := login(t, base, "cpa-griffin", newPassword); code != http.StatusOK {
		t.Fatalf("new password after reset: got %d, want 200", code)
	}

	opened, err := openStore(context.Background(), f.cfg())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer opened.store.Close()
	ov, err := opened.store.AdminOverview(context.Background(), f.now.Unix())
	if err != nil {
		t.Fatalf("admin overview: %v", err)
	}
	var provisioned, reset bool
	for _, e := range ov.Events {
		if e.Event == "PRINCIPAL_PROVISIONED" && e.PrincipalKey == "cpa-griffin" {
			provisioned = true
		}
		if e.Event == "PASSWORD_RESET" && e.PrincipalKey == "cpa-griffin" && e.Detail == "forgotten" {
			reset = true
		}
	}
	if !provisioned || !reset {
		t.Fatalf("audit events: provisioned=%v reset=%v in %+v", provisioned, reset, ov.Events)
	}
}

// pgFixture is a fixture on a fresh schema of AAS_TEST_PG_DSN; the test is
// skipped without it.
func pgFixture(t *testing.T) fixture {
	t.Helper()
	dsn := os.Getenv("AAS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("AAS_TEST_PG_DSN not set; PostgreSQL CLI test skipped")
	}
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	schema := "aasd_auth_" + hex.EncodeToString(raw[:])
	bootstrap, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open bootstrap: %v", err)
	}
	if _, err := bootstrap.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = bootstrap.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		_ = bootstrap.Close()
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	scoped := u.String()

	dir := t.TempDir()
	return fixture{
		t:     t,
		store: []string{"-data-dir", dir, "-database-url", scoped},
		cfg: func() storeConfig {
			fs := flag.NewFlagSet("t", flag.ContinueOnError)
			c := storeFlags(fs)
			_ = fs.Parse([]string{"-data-dir", dir, "-database-url", scoped})
			return c
		},
		now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC),
	}
}

// The same first-password path on PostgreSQL. Skipped without AAS_TEST_PG_DSN.
func TestAuthCreateUserPostgres(t *testing.T) {
	f := pgFixture(t)
	if out, err := f.auth([]string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"},
		answers(firstPassword, firstPassword)); err != nil {
		t.Fatalf("create-user: %v\n%s", err, out)
	}
	base := f.serve()
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusOK {
		t.Fatalf("login with first password on PostgreSQL: got %d", code)
	}
}

// Piped input (no terminal): the first two lines are the password and its
// confirmation.
func TestTerminalPasswordsReadsPipedLines(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(w, "%s\r\n%s\n", firstPassword, firstPassword)
	w.Close()
	var prompts bytes.Buffer
	got, err := askNewPassword(terminalPasswords(r, &prompts), "Password: ")
	if err != nil || got != firstPassword {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(prompts.String(), "Password: ") || strings.Contains(prompts.String(), firstPassword) {
		t.Fatalf("prompts: %q", prompts.String())
	}
}
