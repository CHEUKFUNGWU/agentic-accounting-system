package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/orchestrator"
)

// Dependencies is everything the REST/SSE adapter reads. The composition root
// owns it; tests fill fixed clock/ID/time.
type Dependencies struct {
	Store        store.Store
	Now          func() time.Time
	NewID        func() string
	EvidenceRoot string
	DBPath       string
	// Settle drains asynchronous outbox work after a request (the fixture
	// harness hook). Nil means no async dispatcher is attached.
	Settle func(ctx context.Context) error
	// Close releases server-owned resources before a restart segment.
	Close func(ctx context.Context) error
	// Orchestrator dispatches committed outbox deliveries after mutations.
	Orchestrator *orchestrator.Orchestrator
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
	// journalCache mirrors mcp_server.JOURNAL_LEDGER: only journals that went
	// through the legacy/review service are listed by /ledger/journals.
	journalCache map[string]map[string]any
}

func New(d *Dependencies) *Server {
	if d.Orchestrator == nil && d.Store != nil {
		d.Orchestrator = orchestrator.New(d.Store, orchestrator.Options{Now: d.now})
	}
	s := &Server{deps: d, mux: chi.NewRouter(), journalCache: map[string]map[string]any{}}
	s.routes()
	return s
}

// Handler returns the HTTP surface with auth and API access policy wrapped
// around the router. Unknown /api/v1 paths keep FastAPI's 404 shape.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		}
		s.mux.ServeHTTP(ow, r)
		if s.deps.Orchestrator != nil && r.Method != http.MethodGet && r.Method != http.MethodHead &&
			strings.HasPrefix(r.URL.Path, "/api/v1/") {
			_, _ = s.deps.Orchestrator.DispatchOnce(r.Context())
		}
	})
}

// noStoreWriter stamps Cache-Control: no-store on successful /api/v1
// responses, matching enforce_api_access middleware; FastAPI error
// responses bypass the middleware and carry no such header.
type noStoreWriter struct {
	http.ResponseWriter
	path string
}

func (w *noStoreWriter) WriteHeader(status int) {
	if strings.HasPrefix(w.path, "/api/v1/") && status < 400 && w.Header().Get("X-AAS-Skip-No-Store") == "" {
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

func writeAPIError(w http.ResponseWriter, err error) {
	if ae, ok := err.(*apiError); ok {
		for k, v := range ae.headers {
			w.Header().Set(k, v)
		}
		writeDetail(w, ae.status, ae.detail)
		return
	}
	writeDetail(w, http.StatusInternalServerError, err.Error())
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
	w.Header().Set("X-AAS-Skip-No-Store", "1")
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

func clearSessionCookie(w http.ResponseWriter) {
	w.Header().Add("Set-Cookie", sessionCookie+"=; expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; Path=/api/v1; SameSite=lax")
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
	host := r.Host
	if host != "" && (origin == "http://"+host || origin == "https://"+host) {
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

var _ = fmt.Sprintf
