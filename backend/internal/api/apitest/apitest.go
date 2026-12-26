// Package apitest is the REST half of the golden-fixture parity harness
// (ADR-0002 D3; REQ-0035 P5).
//
// backend/tools/gen_rest_fixtures.py drives the frozen Python reference
// over real HTTP and records what it answered, case by case, under
// fixtures/rest/<case>.json. This package replays those cases against an
// assembled Go server and compares every response with the recorded one after
// both pass through the same normalizer:
//
//	func TestRESTGolden(t *testing.T) {
//		apitest.ReplayAll(t, newServer)
//	}
//
//	func newServer(t testing.TB, o apitest.Options) (string, func(ctx context.Context, key, password string) error) {
//		// open a fresh store in o.DataDir, natural seed, clock = o.FixedNow
//		srv := httptest.NewServer(router)
//		t.Cleanup(srv.Close)
//		return srv.URL, provision
//	}
//
// The factory owns the server. The engine provisions the fixture's principals
// through the returned function (a human with the derived password, an agent
// with "" — the server then issues the derived token), logs humans in through
// POST /api/v1/auth/login on first use, and keeps one session per actor.
//
// Rules of the harness:
//
//   - A case registered in fixtures/divergences.yaml (module "rest", scenario
//     = the case name) is skipped, naming the Go regression test that pins the
//     fix. The area agent registers it together with that test.
//   - A bl<NN>_* case that is NOT registered runs and must match until it is
//     registered.
//   - Everything else must match.
//
// Credentials are derived, never stored: Password and Token use the same
// formulas as the generator, so no secret is ever written to a fixture.
//
// Numbers never become float64: response bodies are decoded with
// encoding/json's UseNumber, and the canonical comparison compares number
// tokens as exact decimals (100, 100.0 and 1e2 are one value).
package apitest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/fixture"
)

// Module is the fixture module this package replays.
const Module = "rest"

// Principal is one row of a fixture's principals list, in provisioning order.
type Principal struct {
	PrincipalKey string `json:"principal_key"`
	PositionID   string `json:"position_id"`
	DisplayName  string `json:"display_name"`
	IsHuman      bool   `json:"is_human"`
}

// Hooks is how a factory hands optional server controls back to the engine.
// The engine allocates it in Options.Hooks; the factory fills what it can.
type Hooks struct {
	// Settle blocks until the server's asynchronous work triggered by the
	// last request (outbox dispatch, webhook delivery) has drained. The
	// engine calls it after every HTTP request. Cases that read delivery
	// state (bl24_*) need it; without it the engine does not wait.
	Settle func(ctx context.Context) error
	// Close stops the server and releases its store before a restart
	// segment (a case with a restart step, bl26_*). Without it a restart
	// step fails: two servers may not share one data directory.
	Close func(ctx context.Context) error
	// Store is the server's store, for Go tests that set up state no API
	// call can (a principal's approval thresholds). The engine never uses it.
	Store any
}

// Options is what the engine hands a ServerFactory: everything a server needs
// to reproduce the reference's conditions for one segment of a case.
type Options struct {
	// FixedNow is the reference clock the fixture was recorded under.
	FixedNow time.Time
	// DataDir is a fresh directory for the case's store and files. Stored
	// paths that start with it are normalized, so derive them from it
	// verbatim (do not resolve symlinks).
	DataDir string
	// Case is the fixture case name.
	Case string
	// Segment counts server processes: 0 for the first, then one more after
	// every restart step. A segment above 0 reopens the same DataDir.
	Segment int
	// Principals are provisioned (in order) before the first segment only.
	Principals []Principal
	// Hooks is never nil.
	Hooks *Hooks
}

// ServerFactory starts one server process for a case segment. It is called
// again for every restart step of the case, on the same DataDir, after the
// previous server was closed through Options.Hooks.Close.
type ServerFactory func(t testing.TB, o Options) (baseURL string, provision func(ctx context.Context, key, password string) error)

// Password is the fixture-only dummy password of a human principal key. It is
// derived, never stored, and identical to the generator's formula:
// "fx-" + hex(sha256("aas-rest-fixture:" + key))[:40].
func Password(key string) string {
	sum := sha256.Sum256([]byte("aas-rest-fixture:" + key))
	return "fx-" + hex.EncodeToString(sum[:])[:40]
}

// Token is the fixture-only bearer token of an agent principal key:
// "aas1.fixture-" + key. The server's provision function must issue it for
// an agent (password == "").
func Token(key string) string {
	return "aas1.fixture-" + key
}

// Fixture is one recorded case (the schema of fixtures/rest/<case>.json).
type Fixture struct {
	Module      string      `json:"module"`
	Case        string      `json:"case"`
	Description string      `json:"description"`
	Finding     string      `json:"finding"`
	FixedNow    string      `json:"fixed_now"`
	Principals  []Principal `json:"principals"`
	Rules       Rules       `json:"rules"`
	Steps       []Step      `json:"steps"`
	Expected    []Expected  `json:"expected"`
}

// Step is one scripted request. Exactly one of JSON, Form/File, RawBase64,
// SSE, Stub or Restart is set.
type Step struct {
	Name        string            `json:"name"`
	Actor       string            `json:"actor"`
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Headers     map[string]string `json:"headers"`
	JSON        json.RawMessage   `json:"json"`
	Form        json.RawMessage   `json:"form"`
	File        *FilePart         `json:"file"`
	RawBase64   string            `json:"raw_base64"`
	ContentType string            `json:"content_type"`
	Capture     map[string]string `json:"capture"`
	CSRF        *bool             `json:"csrf"`
	Autologin   *bool             `json:"autologin"`
	SSE         *SSESpec          `json:"sse"`
	Stub        *StubSpec         `json:"stub"`
	Restart     bool              `json:"restart"`

	hasJSON bool        // the step carries a "json" key (even when it is null)
	body    any         // JSON decoded, key order kept (set by Load)
	fields  []FormField // Form decoded, key order kept (set by Load)
}

// FormField keeps the recorded order of a multipart form's text fields.
type FormField struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// FilePart is a multipart file part.
type FilePart struct {
	Field         string `json:"field"`
	Filename      string `json:"filename"`
	ContentBase64 string `json:"content_base64"`
	ContentType   string `json:"content_type"`
}

// SSESpec reads N frames from a stream while running the trigger steps.
type SSESpec struct {
	Frames  int    `json:"frames"`
	Trigger []Step `json:"trigger"`
}

// StubSpec starts ("status") or reads ("action": "count") a webhook stub on a
// fixed port.
type StubSpec struct {
	Port   int    `json:"port"`
	Status int    `json:"status"`
	Action string `json:"action"`
}

// Expected is one recorded response.
type Expected struct {
	Name    string         `json:"name"`
	Status  int            `json:"status"`
	Headers map[string]any `json:"headers"`
	Body    any            `json:"body,omitempty"`
	Frames  []any          `json:"frames,omitempty"`
}

// AllCases returns the names of every recorded REST case, sorted.
func AllCases() ([]string, error) {
	root, err := fixture.ModuleRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, "fixtures", Module))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(names)
	return names, nil
}

// Load reads and validates one recorded case.
func Load(caseName string) (*Fixture, error) {
	root, err := fixture.ModuleRoot()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "fixtures", Module, caseName+".json"))
	if err != nil {
		return nil, err
	}
	fx, err := parseFixture(raw)
	if err != nil {
		return nil, err
	}
	if fx.Case != caseName {
		return nil, fixtureErrorf("fixture file %q names case %q; file name and case must match", caseName+".json", fx.Case)
	}
	if err := validateFixture(fx); err != nil {
		return nil, err
	}
	return fx, nil
}

// Replay runs one recorded case against a fresh server from the factory and
// fails t on the first responses that differ from the recording. A case
// registered in fixtures/divergences.yaml is skipped instead, naming the Go
// regression test that pins the fix.
func Replay(t *testing.T, factory ServerFactory, caseName string) {
	t.Helper()
	fx, err := Load(caseName)
	if err != nil {
		t.Fatalf("apitest: %v", err)
	}
	root, err := fixture.ModuleRoot()
	if err != nil {
		t.Fatalf("apitest: %v", err)
	}
	d, registered, err := lookupDivergence(root, Module, caseName)
	if err != nil {
		t.Fatalf("apitest: read divergences: %v", err)
	}
	if registered {
		t.Skipf("expected divergence %s (%s): %s — pinned by %s", d.Finding, caseName, d.Reason, d.Test)
	}
	// One registry entry per finding: a finding fixed at two surfaces (for
	// example REST and MCP) keeps the entry on its primary reproduction
	// scenario, while an alternate surface's case for the same finding is
	// still excluded from golden parity and pinned by Go regression tests.
	if fx.Finding != "" {
		if fd, found, ferr := findingDivergence(root, fx.Finding); ferr != nil {
			t.Fatalf("apitest: read divergences: %v", ferr)
		} else if found && (fd.Module != Module || fd.Scenario != caseName) {
			t.Skipf("expected divergence %s (%s): the finding's registered scenario is %s/%s — pinned by %s",
				fd.Finding, caseName, fd.Module, fd.Scenario, fd.Test)
		}
	}
	replayFixture(t, factory, fx, "")
}

// ReplayAll runs every recorded case, one subtest each, in name order. Cases
// run one after another: finding scenarios bind fixed webhook ports.
func ReplayAll(t *testing.T, factory ServerFactory) {
	t.Helper()
	names, err := AllCases()
	if err != nil {
		t.Fatalf("apitest: %v", err)
	}
	if len(names) == 0 {
		t.Fatalf("apitest: no fixtures under fixtures/%s (generate with backend/tools/gen_rest_fixtures.py)", Module)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) { Replay(t, factory, name) })
	}
}

// IsFindingCase reports whether a case is a finding's reproduction scenario
// (file name bl<NN>_<slug>).
func IsFindingCase(caseName string) bool {
	return len(caseName) > 4 && strings.HasPrefix(caseName, "bl") && isDigits(caseName[2:4]) && caseName[4] == '_'
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}
