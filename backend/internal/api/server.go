package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

// Dependencies is everything the REST/SSE adapter reads. The composition root
// owns it; tests fill fixed clock/ID/time.
type Dependencies struct {
	Store        store.Store
	Now          func() time.Time
	NewID        func() string
	EvidenceRoot string
	DBPath       string
	// Orchestrator dispatches committed outbox deliveries after mutations.
	// The composition root wires it (nil means no dispatcher attached).
	Orchestrator *orchestrator.Orchestrator
	// DispatchNudge, when set, replaces the synchronous DispatchOnce after
	// each write request: the composition root hands it a non-blocking
	// signal to its delivery worker, so a write's answer never waits on
	// webhook delivery (REQ-0035 review P2-27). Tests leave it nil and keep
	// the synchronous dispatch their recordings expect.
	DispatchNudge func()
	// EventPollInterval is how often an event stream reads the outbox
	// (default 250ms; REQ-0035 review P2-26).
	EventPollInterval time.Duration
}

func (d *Dependencies) eventPollInterval() time.Duration {
	if d.EventPollInterval > 0 {
		return d.EventPollInterval
	}
	return 250 * time.Millisecond
}

func (d *Dependencies) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now().UTC()
}

func (d *Dependencies) newID() string {
	if d.NewID != nil {
		return d.NewID()
	}
	return app.NewUUID()
}

// Server is the REST/SSE adapter. It owns routing, auth policy and view
// translation; the accounting rules live beneath it.
type Server struct {
	deps *Dependencies
	mux  *chi.Mux
	// journalCache mirrors mcp_server.JOURNAL_LEDGER. It is hydrated once at
	// process start (before fresh seed writes) and then updated only by the
	// review/legacy paths that mutate Python's cache; order mirrors the
	// dict's insertion order.
	journalMu    sync.RWMutex
	journalCache map[string]any
	journalOrder []string
	// streams ends every open event stream when the server shuts down
	// (REQ-0035 review P2-26): http.Server.Shutdown waits for handlers, and
	// a stream never returns by itself.
	streams      context.Context
	closeStreams context.CancelFunc
}

func New(d *Dependencies) *Server {
	s := &Server{deps: d, mux: chi.NewRouter(), journalCache: map[string]any{}}
	s.streams, s.closeStreams = context.WithCancel(context.Background())
	s.routes()
	return s
}

// CloseStreams ends every open event stream. The composition root registers
// it with http.Server.RegisterOnShutdown.
func (s *Server) CloseStreams() { s.closeStreams() }

// HydrateJournals is sync_state_from_db's journal half: it loads the
// journals already in the database into the wire cache once at process
// start. Composition order matters: on a brand-new store it runs before
// the seed's migration journals are written (the reference syncs before
// migrate_entity_core), while a restart over an existing store sees them.
func (s *Server) HydrateJournals(ctx context.Context) error {
	rows, err := s.deps.Store.Journals(ctx, store.JournalsQuery{})
	if err != nil {
		return err
	}
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	for _, snap := range rows {
		var id string
		if v, ok := snap["journal_id"]; ok {
			_ = json.Unmarshal(v, &id)
		}
		if id == "" {
			continue
		}
		if _, exists := s.journalCache[id]; !exists {
			s.journalOrder = append(s.journalOrder, id)
		}
		s.journalCache[id] = snapshotToMap(map[string]json.RawMessage(snap))
	}
	return nil
}

// Handler returns the HTTP surface with auth and API access policy wrapped
// around the router. Unknown /api/v1 paths keep FastAPI's 404 shape.
func (s *Server) Handler() http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ow := &noStoreWriter{ResponseWriter: w, path: r.URL.Path}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") && r.URL.Path != "/api/v1/auth/login" {
			if !s.routeExists(r) {
				writeDetail(ow, http.StatusNotFound, "Not Found")
				return
			}
			p, ok := s.currentPrincipal(ow, r)
			if !ok {
				return
			}
			if err := s.enforceAccess(p, r); err != nil {
				writeAPIError(ow, err)
				return
			}
			if err := s.enforceEntityScope(p, r); err != nil {
				writeAPIError(ow, err)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		}
		s.mux.ServeHTTP(ow, r)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			switch {
			case s.deps.DispatchNudge != nil:
				s.deps.DispatchNudge()
			case s.deps.Orchestrator != nil:
				_, _ = s.deps.Orchestrator.DispatchOnce(r.Context())
			}
		}
	})
	// CORS mirrors the reference's CORSMiddleware (credentials on, explicit
	// allowed origins, wildcard methods/headers). Preflight answers before the
	// auth wall, so a browser can call the cross-origin API with cookies.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && allowedOrigins()[origin]
		if origin != "" && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			if !allowed {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("Disallowed CORS origin"))
				return
			}
			setCORSHeaders(w, origin, true, r)
			w.WriteHeader(http.StatusOK)
			return
		}
		if allowed {
			setCORSHeaders(w, origin, false, r)
		}
		inner.ServeHTTP(w, r)
	})
}

func setCORSHeaders(w http.ResponseWriter, origin string, preflight bool, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Add("Vary", "Origin")
	if preflight {
		h.Set("Access-Control-Allow-Methods", "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT")
		if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
			h.Set("Access-Control-Allow-Headers", reqHeaders)
		} else {
			h.Set("Access-Control-Allow-Headers", "*")
		}
		h.Add("Vary", "Access-Control-Request-Method")
		h.Add("Vary", "Access-Control-Request-Headers")
	}
}

// noStoreWriter stamps Cache-Control: no-store on successful /api/v1
// responses, matching enforce_api_access middleware; FastAPI error
// responses bypass the middleware and carry no such header.
type noStoreWriter struct {
	http.ResponseWriter
	path            string
	skipCacheHeader bool
}

// skipNoStore marks raw file/stream responses that mirror Starlette's
// FileResponse/StreamingResponse, which bypass the reference middleware's
// Cache-Control header. It is internal state, never a wire header.
func (w *noStoreWriter) skipNoStore() { w.skipCacheHeader = true }

func markSkipNoStore(w http.ResponseWriter) {
	if sk, ok := w.(interface{ skipNoStore() }); ok {
		sk.skipNoStore()
	}
}

func (w *noStoreWriter) WriteHeader(status int) {
	if strings.HasPrefix(w.path, "/api/v1/") && status < 400 && !w.skipCacheHeader {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *noStoreWriter) Write(b []byte) (int, error) {
	if w.Header().Get("Content-Type") == "" {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection (the event
// stream clears its read deadline through it).
func (w *noStoreWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *noStoreWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) routeExists(r *http.Request) bool {
	if s.mux.Match(chi.NewRouteContext(), r.Method, r.URL.Path) {
		return true
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if s.mux.Match(chi.NewRouteContext(), m, r.URL.Path) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Error/response helpers
// ---------------------------------------------------------------------------

type apiError struct {
	status  int
	message string
	detail  any
	headers map[string]string
}

func (e *apiError) Error() string { return e.message }

func errDetail(status int, msg string) *apiError {
	return &apiError{status: status, message: msg, detail: msg}
}

func errValidation(detail any) *apiError {
	return &apiError{status: 422, detail: detail}
}

// writeAPIError answers an error. A server error's detail is shown only
// when it is a deliberate refusal (an UPPER_SNAKE code first); anything
// else, such as a driver error with a file path, is logged and answered
// with "Internal Server Error" (REQ-0035 review P3-11).
func writeAPIError(w http.ResponseWriter, err error) {
	if ae, ok := err.(*apiError); ok {
		for k, v := range ae.headers {
			w.Header().Set(k, v)
		}
		detail := ae.detail
		if ae.status >= 500 {
			detail = publicServerDetail(detail)
		}
		writeDetail(w, ae.status, detail)
		return
	}
	writeDetail(w, http.StatusInternalServerError, publicServerDetail(err.Error()))
}

// publicServerDetail keeps a coded refusal and hides anything else.
func publicServerDetail(detail any) any {
	text, ok := detail.(string)
	if ok && codedRefusal(text) {
		return text
	}
	log.Printf("api: internal error: %v", detail)
	return "Internal Server Error"
}

// codedRefusal reports whether text opens with an UPPER_SNAKE code and a
// colon, the shape of the API's own refusals.
func codedRefusal(text string) bool {
	i := strings.Index(text, ":")
	if i <= 0 {
		return false
	}
	for _, r := range text[:i] {
		if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func writeDetail(w http.ResponseWriter, status int, detail any) {
	writeJSON(w, status, map[string]any{"detail": detail})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeTextLike(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	markSkipNoStore(w)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("api: secure randomness unavailable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }

// ---------------------------------------------------------------------------
// Cookie helpers
// ---------------------------------------------------------------------------

const (
	sessionCookie  = "aas_session"
	sessionSeconds = 8 * 60 * 60
)

func secureCookies() bool {
	return strings.ToLower(os.Getenv("AAS_COOKIE_SECURE")) != "false"
}

func setLoginCookie(w http.ResponseWriter, token string) {
	parts := []string{sessionCookie + "=" + token, "HttpOnly", "Max-Age=28800", "Path=/api/v1", "SameSite=strict"}
	if secureCookies() {
		parts = append(parts, "Secure")
	}
	w.Header().Add("Set-Cookie", strings.Join(parts, "; "))
}

// clearSessionCookie expires the cookie with the attributes it was set
// with (REQ-0035 review P3-11), so the browser matches and drops it.
func clearSessionCookie(w http.ResponseWriter) {
	parts := []string{sessionCookie + "=", "expires=Thu, 01 Jan 1970 00:00:00 GMT", "HttpOnly", "Max-Age=0", "Path=/api/v1", "SameSite=strict"}
	if secureCookies() {
		parts = append(parts, "Secure")
	}
	w.Header().Add("Set-Cookie", strings.Join(parts, "; "))
}

func allowedOrigins() map[string]bool {
	raw := os.Getenv("AAS_ALLOWED_ORIGINS")
	if raw == "" {
		raw = "http://localhost:5173,http://127.0.0.1:5173"
	}
	out := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		v = strings.TrimSpace(v)
		if v != "" && v != "*" {
			out[v] = true
		}
	}
	return out
}

func (s *Server) checkOrigin(r *http.Request) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	if allowedOrigins()[origin] {
		return nil
	}
	// A same-host origin is trusted only for a loopback host: a DNS-rebound
	// name points the browser at this server with a Host and an Origin that
	// match each other but not this machine (REQ-0035 review P3-11).
	host := r.Host
	if host != "" && loopbackHost(host) && (origin == "http://"+host || origin == "https://"+host) {
		return nil
	}
	return errDetail(http.StatusForbidden, "ORIGIN_NOT_ALLOWED")
}

// ---------------------------------------------------------------------------
// Files/paths
// ---------------------------------------------------------------------------

func (s *Server) backupDir() string {
	if s.deps.DBPath != "" {
		return filepath.Dir(s.deps.DBPath)
	}
	return filepath.Dir(s.deps.EvidenceRoot)
}

func (s *Server) dataDir() string {
	if s.deps.DBPath != "" {
		return filepath.Dir(s.deps.DBPath)
	}
	return filepath.Dir(s.deps.EvidenceRoot)
}

// loopbackHost reports whether a Host header names this machine's loopback
// interface (localhost or a loopback address, with or without a port).
func loopbackHost(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	if strings.EqualFold(name, "localhost") {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && ip.IsLoopback()
}
