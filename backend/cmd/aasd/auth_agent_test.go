package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func bearerGet(t *testing.T, base, path, token string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// issued parses issue-key's first output line, {"credentialId": ..., "token": ...}.
func issued(t *testing.T, out string) (string, string) {
	t.Helper()
	var v struct {
		CredentialID string `json:"credentialId"`
		Token        string `json:"token"`
	}
	line := strings.SplitN(out, "\n", 2)[0]
	if err := json.Unmarshal([]byte(line), &v); err != nil || v.CredentialID == "" || !strings.HasPrefix(v.Token, "aas1.") {
		t.Fatalf("issue-key output %q: %v", out, err)
	}
	return v.CredentialID, v.Token
}

// The reference's agent lifecycle (auth_cli create-agent, issue-key,
// revoke-key, suspend, terminate-sessions) ported so a Go-only install can
// connect agents without the deleted Python CLI.
func TestAuthAgentKeyLifecycle(t *testing.T) {
	f := sqliteFixture(t)
	if out, err := f.auth([]string{"create-agent", "second-ar-agent", "-position", "AR_CLERK", "-name", "Second AR agent"}, answers()); err != nil {
		t.Fatalf("create-agent: %v\n%s", err, out)
	}
	out, err := f.auth([]string{"issue-key", "second-ar-agent", "-days", "30"}, answers())
	if err != nil {
		t.Fatalf("issue-key: %v\n%s", err, out)
	}
	credID, token := issued(t, out)
	if !strings.Contains(out, "will not be displayed again") {
		t.Fatalf("issue-key output lacks the one-time warning: %q", out)
	}
	base := f.serve()
	if got := bearerGet(t, base, "/api/v1/auth/me", token); got != http.StatusOK {
		t.Fatalf("issued key: GET /auth/me = %d, want 200", got)
	}
	// Overlapping rotation: a second key works while the first still does.
	out2, err := f.auth([]string{"issue-key", "second-ar-agent"}, answers())
	if err != nil {
		t.Fatalf("second issue-key: %v", err)
	}
	_, token2 := issued(t, out2)
	if _, err := f.auth([]string{"revoke-key", credID, "-reason", "rotated"}, answers()); err != nil {
		t.Fatalf("revoke-key: %v", err)
	}
	if got := bearerGet(t, base, "/api/v1/auth/me", token); got != http.StatusUnauthorized {
		t.Fatalf("revoked key: %d, want 401", got)
	}
	if got := bearerGet(t, base, "/api/v1/auth/me", token2); got != http.StatusOK {
		t.Fatalf("replacement key: %d, want 200", got)
	}
	if _, err := f.auth([]string{"suspend", "second-ar-agent", "-reason", "access removed"}, answers()); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if got := bearerGet(t, base, "/api/v1/auth/me", token2); got != http.StatusUnauthorized {
		t.Fatalf("suspended agent's key: %d, want 401", got)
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
	seen := map[string]bool{}
	for _, e := range ov.Events {
		seen[e.Event+"|"+e.PrincipalKey+"|"+e.Detail] = true
	}
	for _, want := range []string{
		"PRINCIPAL_PROVISIONED|second-ar-agent|Local operator provisioning",
		"TOKEN_REVOKED|local-operator|rotated",
		"PRINCIPAL_SUSPENDED|second-ar-agent|access removed",
	} {
		if !seen[want] {
			t.Fatalf("audit event %q missing from %+v", want, ov.Events)
		}
	}
}

func TestAuthTerminateSessionsSignsOut(t *testing.T) {
	f := sqliteFixture(t)
	if _, err := f.auth([]string{"create-user", "cpa-griffin", "-position", "CPA_ADVISOR"}, answers(firstPassword, firstPassword)); err != nil {
		t.Fatalf("create-user: %v", err)
	}
	base := f.serve()
	_, cookie := login(t, base, "cpa-griffin", firstPassword)
	if _, err := f.auth([]string{"terminate-sessions", "cpa-griffin", "-reason", "lost device"}, answers()); err != nil {
		t.Fatalf("terminate-sessions: %v", err)
	}
	if got := get(t, base, "/api/v1/auth/me", cookie); got != http.StatusUnauthorized {
		t.Fatalf("session after terminate: %d, want 401", got)
	}
	if code, _ := login(t, base, "cpa-griffin", firstPassword); code != http.StatusOK {
		t.Fatalf("login after terminate: %d, want 200 (the account stays active)", code)
	}
}

func TestAuthAgentRefusals(t *testing.T) {
	f := sqliteFixture(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"agent for a human-only position", []string{"create-agent", "bot-cpa", "-position", "CPA_ADVISOR"}, "requires a human login"},
		{"create-agent without position", []string{"create-agent", "bot-x"}, "needs -position"},
		{"key for a human", []string{"issue-key", "cpa-griffin"}, "active agent principal"},
		{"key for an unknown key", []string{"issue-key", "nobody"}, "active agent principal"},
		{"lifetime over 90 days", []string{"issue-key", "ap-clerk-01", "-days", "91"}, "1–90 days"},
		{"lifetime zero", []string{"issue-key", "ap-clerk-01", "-days", "0"}, "1–90 days"},
		{"revoke unknown credential", []string{"revoke-key", "no-such-id", "-reason", "x"}, "Unknown credential ID"},
		{"revoke without reason", []string{"revoke-key", "no-such-id"}, "needs -reason"},
		{"suspend unknown principal", []string{"suspend", "nobody", "-reason", "x"}, "Unknown principal key"},
		{"terminate without reason", []string{"terminate-sessions", "cpa-griffin"}, "needs -reason"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := f.auth(c.args, answers())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}
