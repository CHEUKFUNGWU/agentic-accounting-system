package api

// The human exception queue (REQ-0035 review P2-22, SRC-0033). Agents raise
// exceptions and may propose a resolution through MCP; only a person closes
// one, here. The list shows each OPEN exception with the agent's proposal,
// if any, and resolve closes it with the person's note, or with the
// proposal's note when the person sends none.

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

func (s *Server) handleListExceptions(w http.ResponseWriter, r *http.Request) {
	entity, ok := requiredQuery(w, r, "entity_code")
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	rows, err := s.deps.Store.ListExceptions(r.Context(), store.ExceptionsQuery{EntityCode: entity, Status: status})
	if err != nil {
		internalServerError(w)
		return
	}
	proposals, err := s.deps.Store.ExceptionProposals(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	byID := map[string]store.ExceptionProposal{}
	for _, p := range proposals {
		byID[p.ExceptionID] = p
	}
	out := make([]map[string]any, 0, len(rows))
	for _, e := range rows {
		var proposal any
		if p, ok := byID[e.ExceptionID]; ok && e.Status == "OPEN" {
			proposal = p
		}
		out = append(out, map[string]any{"exception": e, "proposal": proposal})
	}
	writeJSON(w, 200, map[string]any{"count": len(out), "exceptions": out})
}

func (s *Server) handleResolveException(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p == nil || !p.Row.IsHuman {
		writeAPIError(w, errDetail(http.StatusForbidden, "HUMAN_REQUIRED: Only a person closes an exception; agents propose a resolution."))
		return
	}
	body, _, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	exceptionID := chi.URLParam(r, "exceptionID")
	note, _ := body["note"].(string)
	note = strings.TrimSpace(note)
	if note == "" {
		// With no note of their own the person confirms the agent's proposal.
		proposals, err := s.deps.Store.ExceptionProposals(r.Context(), "")
		if err != nil {
			internalServerError(w)
			return
		}
		for _, prop := range proposals {
			if prop.ExceptionID == exceptionID {
				note = prop.Note
			}
		}
	}
	if note == "" {
		writeAPIError(w, errDetail(http.StatusUnprocessableEntity, "NOTE_REQUIRED: Closing an exception needs a note on how it was handled."))
		return
	}
	exc, found, err := s.deps.Store.ResolveException(r.Context(), store.ResolveExceptionCommand{
		ExceptionID: exceptionID, ResolvedByPrincipalKey: p.Row.PrincipalKey, Note: note, At: pyISO(s.deps.now()),
	})
	if err != nil {
		internalServerError(w)
		return
	}
	if !found {
		writeAPIError(w, errDetail(http.StatusNotFound, "EXCEPTION_NOT_FOUND: No OPEN exception with this ID."))
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "exception": exc})
}
