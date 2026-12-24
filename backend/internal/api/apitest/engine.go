package apitest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	loginPath     = "/api/v1/auth/login"
	sessionCookie = "aas_session"
	csrfHeader    = "X-CSRF-Token"

	requestTimeout   = 120 * time.Second // per request, like the generator's client
	provisionTimeout = 5 * time.Minute
	settleTimeout    = 60 * time.Second
	// sseSubscribeWait gives the server time to register the stream's
	// subscriber before the trigger steps run (the reference sends nothing
	// until the first event).
	sseSubscribeWait = 300 * time.Millisecond
	sseFrameTimeout  = 60 * time.Second // without a frame, the stream is stuck

	maxReportedSteps = 5  // differing steps reported per case
	maxReportedDiffs = 40 // differing values reported per step
)

// headerSubsetKeys are the response headers a recording keeps.
var headerSubsetKeys = []string{"content-type", "cache-control", "retry-after", "www-authenticate", "set-cookie"}

type session struct {
	token, csrf string
}

// engine is the Go twin of the generator's Driver: it runs one case with one
// session per actor and records what the server answered.
type engine struct {
	t        *testing.T
	factory  ServerFactory
	fx       *Fixture
	rules    Rules
	dataDir  string
	client   *http.Client // no cookie jar, no redirects
	stream   *http.Client // for SSE: no overall timeout
	captures map[string]any
	sessions map[string]*session
	stubs    map[int]*webhookStub
	base     string
	hooks    *Hooks
	actual   []map[string]any
}

// replayFixture runs a case against fresh servers from the factory and
// compares every response with the recording. hint is appended to a mismatch
// report (Replay adds the divergence-registry guidance).
func replayFixture(t *testing.T, factory ServerFactory, fx *Fixture, hint string) {
	t.Helper()
	now, err := time.Parse(time.RFC3339, fx.FixedNow)
	if err != nil {
		t.Fatalf("apitest: %v", err)
	}
	e := &engine{
		t:        t,
		factory:  factory,
		fx:       fx,
		rules:    fx.Rules,
		dataDir:  t.TempDir(),
		captures: map[string]any{},
		sessions: map[string]*session{},
		stubs:    map[int]*webhookStub{},
	}
	e.client = &http.Client{
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	e.stream = &http.Client{
		Transport:     &http.Transport{ResponseHeaderTimeout: requestTimeout},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	e.runSegments(now)
	e.compare(hint)
}

// runSegments mirrors the generator's worker-per-segment model: steps run in
// order until a restart step, the server is closed, and the factory starts
// the next segment on the same data directory with the captures and sessions
// handed over.
func (e *engine) runSegments(now time.Time) {
	for segment := 0; ; segment++ {
		o := Options{FixedNow: now, DataDir: e.dataDir, Case: e.fx.Case, Segment: segment, Principals: e.fx.Principals, Hooks: &Hooks{}}
		base, provision := e.factory(e.t, o)
		if base == "" || provision == nil {
			e.fail("the server factory returned no URL or no provision function (segment %d)", segment)
		}
		e.base, e.hooks = strings.TrimRight(base, "/"), o.Hooks
		if segment == 0 {
			e.provisionAll(provision)
		}
		if !e.runSegment(segment) {
			return
		}
		e.closeSegment()
	}
}

func (e *engine) provisionAll(provision func(ctx context.Context, key, password string) error) {
	ctx, cancel := context.WithTimeout(context.Background(), provisionTimeout)
	defer cancel()
	for _, p := range e.fx.Principals {
		password := ""
		if p.IsHuman {
			password = Password(p.PrincipalKey)
		}
		if err := provision(ctx, p.PrincipalKey, password); err != nil {
			e.fail("provision %s: %v", p.PrincipalKey, err)
		}
	}
}

// runSegment executes the steps after the segment-th restart up to the next
// one and reports whether a restart follows.
func (e *engine) runSegment(segment int) bool {
	passed := 0
	for i := range e.fx.Steps {
		step := &e.fx.Steps[i]
		if step.Restart {
			if passed < segment {
				passed++
				continue
			}
			return true
		}
		if passed < segment {
			continue
		}
		e.actual = append(e.actual, e.run(step)...)
	}
	return false
}

func (e *engine) closeSegment() {
	for port, stub := range e.stubs {
		stub.close()
		delete(e.stubs, port)
	}
	if e.hooks == nil || e.hooks.Close == nil {
		e.fail("case %s has a restart step: the server factory must set Options.Hooks.Close", e.fx.Case)
	}
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	if err := e.hooks.Close(ctx); err != nil {
		e.fail("close the server before the restart: %v", err)
	}
}

func (e *engine) fail(format string, args ...any) {
	e.t.Fatalf("apitest: case %s: "+format, append([]any{e.fx.Case}, args...)...)
}

// run executes one step and returns its recorded responses (an SSE step adds
// its triggers' responses first).
func (e *engine) run(step *Step) []map[string]any {
	switch {
	case step.Stub != nil:
		return e.runStub(step)
	case step.SSE != nil:
		return e.runSSE(step)
	}
	return []map[string]any{e.runHTTP(step)}
}

// ---------------------------------------------------------------------------
// Actors: one session per human, a bearer token per agent
// ---------------------------------------------------------------------------

func (e *engine) actor(step *Step) string {
	if step.Actor == "" {
		return "anonymous"
	}
	return step.Actor
}

func (e *engine) isHuman(key string) bool {
	for _, p := range e.fx.Principals {
		if p.PrincipalKey == key {
			return p.IsHuman
		}
	}
	return false
}

// authenticate adds the actor's credentials unless the step set them: a human
// is logged in on first use (POST /auth/login) and sends the session cookie
// plus X-CSRF-Token on every non-GET request unless "csrf": false; an agent
// sends "Authorization: Bearer <derived token>".
func (e *engine) authenticate(step *Step, hdr http.Header, method string) {
	actor := e.actor(step)
	if actor == "anonymous" {
		return
	}
	if !e.isHuman(actor) {
		if hdr.Get("Authorization") == "" {
			hdr.Set("Authorization", "Bearer "+Token(actor))
		}
		return
	}
	_, loggedIn := e.sessions[actor]
	autologin := step.Autologin == nil || *step.Autologin
	if !loggedIn && autologin {
		e.login(actor)
	}
	s := e.sessions[actor]
	if s == nil {
		return
	}
	if hdr.Get("Cookie") == "" {
		hdr.Set("Cookie", sessionCookie+"="+s.token)
	}
	csrf := step.CSRF == nil || *step.CSRF
	if method != "GET" && method != "HEAD" && method != "OPTIONS" && csrf && s.csrf != "" && hdr.Get(csrfHeader) == "" {
		hdr.Set(csrfHeader, s.csrf)
	}
}

func (e *engine) login(key string) {
	body, err := compactJSON(map[string]any{"username": key, "password": Password(key)})
	if err != nil {
		e.fail("login %s: %v", key, err)
	}
	status, hdr, content := e.do("POST", loginPath, http.Header{"Content-Type": {"application/json"}}, body, "(hidden login)")
	if status != 200 {
		e.fail("login as %s failed: %d %s", key, status, snippet(content, 200))
	}
	e.absorbCookies(key, hdr)
	if s := e.sessions[key]; s != nil {
		if tree, err := decodeUseNumber(content); err == nil {
			if m, ok := tree.(map[string]any); ok {
				s.csrf = asString(m["csrfToken"])
			}
		}
	}
}

// absorbCookies mirrors the generator: a session cookie response for the
// step's actor starts (or, when emptied, ends) that actor's session.
func (e *engine) absorbCookies(actor string, hdr http.Header) {
	if actor == "anonymous" {
		return
	}
	for _, h := range hdr.Values("Set-Cookie") {
		name, value, attrs := parseSetCookie(h)
		if name != sessionCookie {
			continue
		}
		maxAgeZero := false
		for _, a := range attrs {
			if a.key == "max-age" && a.value == "0" {
				maxAgeZero = true
			}
		}
		if value == "" || maxAgeZero {
			delete(e.sessions, actor)
			continue
		}
		previous := e.sessions[actor] // the CSRF token is replaced by the login response below
		e.sessions[actor] = &session{token: value}
		if previous != nil {
			e.sessions[actor].csrf = previous.csrf
		}
	}
}

// ---------------------------------------------------------------------------
// Placeholders
// ---------------------------------------------------------------------------

func (e *engine) lookup(name string, step *Step) any {
	if name == "password" && e.actor(step) != "anonymous" {
		return Password(e.actor(step))
	}
	if v, ok := e.captures[name]; ok {
		return v
	}
	e.fail("step %q: unknown capture {%s}", step.Name, name)
	return nil
}

// subst replaces {var} placeholders in a request body. A string that is
// exactly one placeholder takes the captured value's type (a captured
// revision stays a number).
func (e *engine) subst(v any, step *Step) any {
	switch x := v.(type) {
	case string:
		if name, ok := wholePlaceholder(x); ok {
			return e.lookup(name, step)
		}
		return e.substString(x, step)
	case *object:
		out := newObject()
		for _, k := range x.keys {
			out.set(k, e.subst(x.vals[k], step))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = e.subst(item, step)
		}
		return out
	}
	return v
}

func (e *engine) substString(s string, step *Step) string {
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		return pythonStr(e.lookup(m[1:len(m)-1], step))
	})
}

// pythonStr renders a captured value inside a longer string the way the
// generator's str() does.
func pythonStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return string(x)
	case bool:
		if x {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	}
	return fmt.Sprint(v)
}

// ---------------------------------------------------------------------------
// HTTP steps
// ---------------------------------------------------------------------------

func (e *engine) runHTTP(step *Step) map[string]any {
	method := strings.ToUpper(step.Method)
	hdr := http.Header{}
	for k, v := range step.Headers {
		hdr.Set(k, e.substString(v, step))
	}
	e.authenticate(step, hdr, method)
	path := e.substString(step.Path, step)
	var body []byte
	switch {
	case step.hasJSON:
		b, err := compactJSON(e.subst(step.body, step))
		if err != nil {
			e.fail("step %q: encode body: %v", step.Name, err)
		}
		body, hdr = b, withContentType(hdr, "application/json")
	case step.RawBase64 != "":
		b, err := base64.StdEncoding.DecodeString(step.RawBase64)
		if err != nil {
			e.fail("step %q: raw_base64: %v", step.Name, err)
		}
		contentType := step.ContentType
		if contentType == "" {
			contentType = "application/json"
		}
		body, hdr = b, withContentType(hdr, contentType)
	default:
		if step.fields != nil || step.File != nil {
			b, mhdr, err := e.multipart(step)
			if err != nil {
				e.fail("step %q: multipart: %v", step.Name, err)
			}
			body = b
			for k, v := range mhdr {
				hdr[k] = v
			}
		}
	}
	status, rhdr, content := e.do(method, path, hdr, body, step.Name)
	e.absorbCookies(e.actor(step), rhdr)
	entry := e.entry(step.Name, status, rhdr, content)
	if strings.Contains(rhdr.Get("Content-Type"), "json") {
		tree, err := decodeUseNumber(content)
		if err != nil {
			e.fail("step %q: response is not JSON: %v", step.Name, err)
		}
		if e.actor(step) != "anonymous" && status == 200 && path == loginPath {
			if s := e.sessions[e.actor(step)]; s != nil {
				if m, ok := tree.(map[string]any); ok {
					s.csrf = asString(m["csrfToken"])
				}
			}
		}
		for name, source := range step.Capture {
			if cookie, ok := strings.CutPrefix(source, "$cookie."); ok {
				for _, h := range rhdr.Values("Set-Cookie") {
					if n, v, _ := parseSetCookie(h); n == cookie && v != "" {
						e.captures[name] = v
					}
				}
				continue
			}
			if v, ok := getPath(tree, source); ok {
				e.captures[name] = v // a refused command has no revision to capture
			}
		}
	}
	return entry
}

func withContentType(hdr http.Header, contentType string) http.Header {
	if hdr.Get("Content-Type") == "" {
		hdr.Set("Content-Type", contentType)
	}
	return hdr
}

// multipart builds the request the generator's client built: the text fields
// in recorded order, then the file part with its content type.
func (e *engine) multipart(step *Step) ([]byte, http.Header, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range step.fields {
		if err := w.WriteField(f.Key, e.substString(f.Value, step)); err != nil {
			return nil, nil, err
		}
	}
	if step.File != nil {
		content, err := base64.StdEncoding.DecodeString(step.File.ContentBase64)
		if err != nil {
			return nil, nil, err
		}
		field := step.File.Field
		if field == "" {
			field = "file"
		}
		contentType := step.File.ContentType
		if contentType == "" {
			// the generator's client guesses from the file name and falls
			// back to text/plain
			if byName := mime.TypeByExtension(strings.ToLower(filepath.Ext(step.File.Filename))); byName != "" {
				contentType = byName
			} else {
				contentType = "text/plain"
			}
		}
		disposition := fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(field), escapeQuotes(step.File.Filename))
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {disposition},
			"Content-Type":        {contentType},
		})
		if err != nil {
			return nil, nil, err
		}
		if _, err := part.Write(content); err != nil {
			return nil, nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), http.Header{"Content-Type": {w.FormDataContentType()}}, nil
}

var hexEscapes = map[byte]string{'\\': `\\`, '"': `\"`, '\n': `\n`, '\r': `\r`, '\t': `\t`, '\v': `\v`, '\f': `\f`, '\b': `\b`}

// escapeQuotes escapes a MIME parameter value the way encoding/json does for
// multipart form names (mime/multipart's own escapeQuotes is unexported).
func escapeQuotes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if esc, ok := hexEscapes[s[i]]; ok {
			b.WriteString(esc)
			continue
		}
		if s[i] < 0x20 || s[i] >= 0x7f {
			b.WriteString(fmt.Sprintf("\\x%02x", s[i]))
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// do sends one request and reads the whole response. Like the generator, it
// lets the server settle after the request.
func (e *engine) do(method, path string, hdr http.Header, body []byte, stepName string) (int, http.Header, []byte) {
	if hdr.Get("Accept") == "" {
		hdr.Set("Accept", "*/*")
	}
	req, err := http.NewRequest(method, e.base+path, bytes.NewReader(body))
	if err != nil {
		e.fail("step %q: %v", stepName, err)
	}
	req.Header = hdr
	resp, err := e.client.Do(req)
	if err != nil {
		e.fail("step %q: %s %s: %v", stepName, method, path, err)
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		e.fail("step %q: read response: %v", stepName, err)
	}
	e.settle(stepName)
	return resp.StatusCode, resp.Header, content
}

// settle waits for the server's asynchronous work when the factory offered a
// hook for it.
func (e *engine) settle(stepName string) {
	if e.hooks == nil || e.hooks.Settle == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	if err := e.hooks.Settle(ctx); err != nil {
		e.fail("step %q: settle: %v", stepName, err)
	}
}

func (e *engine) entry(name string, status int, hdr http.Header, content []byte) map[string]any {
	var body any
	if len(content) != 0 {
		body = e.decodeBody(content, hdr.Get("Content-Type"))
	}
	return map[string]any{
		"name":    name,
		"status":  status,
		"headers": headerSubset(hdr),
		"body":    NormalizeWith(body, e.rules, e.dataDir),
	}
}

func headerSubset(hdr http.Header) map[string]any {
	out := map[string]any{}
	for _, key := range headerSubsetKeys {
		if key == "set-cookie" {
			if v := hdr.Values("Set-Cookie"); len(v) > 0 {
				out[key] = NormalizeSetCookie(v[0])
			}
			continue
		}
		if v, ok := hdr[http.CanonicalHeaderKey(key)]; ok {
			out[key] = strings.Join(v, ", ")
		}
	}
	return out
}

// decodeBody is the generator's decode_body: JSON by content type, null when
// empty, {"$text": ...} for other UTF-8 text, {"$base64": ...} otherwise.
func (e *engine) decodeBody(content []byte, contentType string) any {
	media := strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0])
	if media == "application/json" {
		tree, err := decodeUseNumber(content)
		if err != nil {
			e.fail("response with content type application/json is not JSON: %v", err)
		}
		return tree
	}
	if utf8.Valid(content) {
		return map[string]any{"$text": string(content)}
	}
	return map[string]any{"$base64": base64.StdEncoding.EncodeToString(content)}
}

// ---------------------------------------------------------------------------
// SSE steps
// ---------------------------------------------------------------------------

func (e *engine) runSSE(step *Step) []map[string]any {
	spec := step.SSE
	hdr := http.Header{}
	for k, v := range step.Headers {
		hdr.Set(k, e.substString(v, step))
	}
	e.authenticate(step, hdr, strings.ToUpper(step.Method))
	path := e.substString(step.Path, step)
	if hdr.Get("Accept") == "" {
		hdr.Set("Accept", "*/*")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(step.Method), e.base+path, nil)
	if err != nil {
		e.fail("step %q: %v", step.Name, err)
	}
	req.Header = hdr
	resp, err := e.stream.Do(req)
	if err != nil {
		e.fail("step %q: stream %s: %v", step.Name, path, err)
	}
	defer resp.Body.Close()

	var content []byte
	var frames []any
	var entries []map[string]any
	if resp.StatusCode != 200 {
		content, err = io.ReadAll(resp.Body)
		if err != nil {
			e.fail("step %q: read stream: %v", step.Name, err)
		}
	} else {
		watchdog := time.AfterFunc(sseFrameTimeout, func() { _ = resp.Body.Close() })
		defer watchdog.Stop()
		time.Sleep(sseSubscribeWait)
		for i := range spec.Trigger {
			entries = append(entries, e.run(&spec.Trigger[i])...)
		}
		reader := bufio.NewReader(resp.Body)
		for len(frames) < spec.Frames {
			watchdog.Reset(sseFrameTimeout)
			line, err := reader.ReadString('\n')
			if err != nil {
				e.fail("step %q: stream closed after %d of %d frame(s) (%v)", step.Name, len(frames), spec.Frames, err)
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				tree, err := decodeUseNumber([]byte(strings.TrimRight(data, "\r\n")))
				if err != nil {
					e.fail("step %q: frame %d is not JSON: %v", step.Name, len(frames), err)
				}
				frames = append(frames, NormalizeWith(tree, e.rules, e.dataDir))
			}
		}
	}
	stream := map[string]any{"name": step.Name, "status": resp.StatusCode, "headers": headerSubset(resp.Header)}
	if resp.StatusCode == 200 {
		stream["frames"] = frames
	} else {
		stream["body"] = NormalizeWith(e.decodeBody(content, resp.Header.Get("Content-Type")), e.rules, e.dataDir)
	}
	return append(entries, stream) // the triggers' responses first, then the stream
}

// ---------------------------------------------------------------------------
// Webhook stub steps
// ---------------------------------------------------------------------------

type webhookStub struct {
	count   atomic.Int64
	status  int
	servers []*http.Server
}

// startWebhookStub answers on 127.0.0.1 and ::1 with status, counting the
// requests it received (the reference's subscriptions post to localhost).
func startWebhookStub(port, status int) (*webhookStub, error) {
	stub := &webhookStub{status: status}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		stub.count.Add(1)
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(status)
	})
	for _, host := range []string{"127.0.0.1", "::1"} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			if host == "127.0.0.1" {
				return nil, fmt.Errorf("cannot bind the webhook stub on port %d: is something else listening there? (%w)", port, err)
			}
			continue // no IPv6 loopback on this host
		}
		srv := &http.Server{Handler: handler}
		stub.servers = append(stub.servers, srv)
		go func() { _ = srv.Serve(ln) }()
	}
	return stub, nil
}

func (s *webhookStub) close() {
	for _, srv := range s.servers {
		_ = srv.Close()
	}
}

func (e *engine) runStub(step *Step) []map[string]any {
	spec := step.Stub
	if spec.Action == "count" {
		var count int64
		if stub := e.stubs[spec.Port]; stub != nil {
			count = stub.count.Load()
		}
		return []map[string]any{{"name": step.Name, "body": map[string]any{"requests": count}}}
	}
	if old := e.stubs[spec.Port]; old != nil {
		old.close()
	}
	status := spec.Status
	if status == 0 {
		status = 200
	}
	stub, err := startWebhookStub(spec.Port, status)
	if err != nil {
		e.fail("step %q: %v", step.Name, err)
	}
	e.stubs[spec.Port] = stub
	return nil
}

// ---------------------------------------------------------------------------
// Comparison
// ---------------------------------------------------------------------------

func (e *engine) compare(hint string) {
	want := e.fx.Expected
	if len(e.actual) != len(want) {
		e.t.Errorf("apitest: case %s: got %d responses, the recording has %d", e.fx.Case, len(e.actual), len(want))
		for i := 0; i < len(e.actual) && i < len(want); i++ {
			if e.actual[i]["name"] != want[i].Name {
				e.t.Errorf("apitest: case %s: response %d is %q, the recording has %q there", e.fx.Case, i, e.actual[i]["name"], want[i].Name)
				break
			}
		}
	}
	differing := 0
	for i := 0; i < len(e.actual) && i < len(want); i++ {
		got, err := canonicalJSON(e.actual[i])
		if err != nil {
			e.fail("response %d: canonicalize: %v", i, err)
		}
		exp, err := canonicalJSON(want[i])
		if err != nil {
			e.fail("response %d: canonicalize the recording: %v", i, err)
		}
		gotTree, _ := decodeUseNumber(got)
		wantTree, _ := decodeUseNumber(exp)
		// A webhook stub's start step has no recorded response; its count
		// step records only {name, body}, so the zero-valued status/headers
		// of Expected are not part of the shape.
		if gm, ok := gotTree.(map[string]any); ok {
			if _, hasStatus := gm["status"]; !hasStatus {
				if wm, ok := wantTree.(map[string]any); ok {
					delete(wm, "status")
					delete(wm, "headers")
				}
			}
		}
		if equalCanonical(gotTree, wantTree) {
			continue
		}
		differing++
		if differing > maxReportedSteps {
			continue
		}
		var lines []string
		budget := maxReportedDiffs
		diffValues("", gotTree, wantTree, &lines, &budget)
		e.t.Errorf("apitest: case %s: step %q differs from the golden recording (want = frozen reference, got = Go server):\n  %s%s",
			e.fx.Case, e.actual[i]["name"], strings.Join(lines, "\n  "), hint)
	}
	if differing > maxReportedSteps {
		e.t.Errorf("apitest: case %s: %d steps differ; the first %d are reported", e.fx.Case, differing, maxReportedSteps)
	}
}

func snippet(b []byte, n int) string {
	s := string(b)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// diffValues appends the differences between two canonical value trees to
// lines, at most *budget of them.
func diffValues(path string, got, want any, lines *[]string, budget *int) {
	if equalCanonical(got, want) {
		return
	}
	emit := func(format string, args ...any) {
		if *budget <= 0 {
			return
		}
		*budget--
		*lines = append(*lines, fmt.Sprintf(format, args...))
		if *budget == 0 {
			*lines = append(*lines, "… (further differences not shown)")
		}
	}
	switch g := got.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok {
			emit("%s: Go has %s, the recording has %s", label(path), typeName(got), typeName(want))
			return
		}
		keys := make([]string, 0, len(g)+len(w))
		for k := range g {
			keys = append(keys, k)
		}
		for k := range w {
			if _, inGot := g[k]; !inGot {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			gv, inGot := g[k]
			wv, inWant := w[k]
			switch {
			case !inGot:
				emit("%s: missing in Go, the recording has %s", label(path+"."+k), show(wv))
			case !inWant:
				emit("%s: extra in Go: %s", label(path+"."+k), show(gv))
			default:
				diffValues(path+"."+k, gv, wv, lines, budget)
			}
		}
	case []any:
		w, ok := want.([]any)
		if !ok {
			emit("%s: Go has %s, the recording has %s", label(path), typeName(got), typeName(want))
			return
		}
		if len(g) != len(w) {
			emit("%s: Go has %d items, the recording has %d", label(path), len(g), len(w))
		}
		for i := 0; i < len(g) && i < len(w); i++ {
			diffValues(fmt.Sprintf("%s[%d]", path, i), g[i], w[i], lines, budget)
		}
	default:
		emit("%s: got %s, want %s", label(path), show(got), show(want))
	}
}

func label(path string) string {
	if path == "" {
		return "response"
	}
	return path[1:]
}

func typeName(v any) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

func show(v any) string {
	var buf bytes.Buffer
	if err := appendCanonical(&buf, v); err != nil {
		return fmt.Sprintf("%v", v)
	}
	return snippet(buf.Bytes(), 200)
}

// equalCanonical reports whether two decoded values have the same canonical
// form (object order ignored, numbers compared as exact decimals).
func equalCanonical(a, b any) bool {
	var ab, bb bytes.Buffer
	if err := appendCanonical(&ab, a); err != nil {
		return false
	}
	if err := appendCanonical(&bb, b); err != nil {
		return false
	}
	return bytes.Equal(ab.Bytes(), bb.Bytes())
}
