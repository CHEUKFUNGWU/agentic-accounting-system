package api

// Entity isolation for agents on the REST surface (REQ-0035 review P1-13).
// The seed holds six companies, but principals carry no entity scope until
// REQ-0003. Until then an agent works in the desktop entity only: a request
// that names another entity in its path, query or body is refused, a list
// with no entity filter is narrowed to the desktop entity, and a voucher or
// document addressed by id must belong to it. People keep their access to
// every entity, because the reviewing CPA reads the group's books.

import (
	"net/http"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

const agentEntity = mcpserver.DefaultEntity

func errEntityOutOfScope() *apiError {
	return errDetail(http.StatusForbidden, "ENTITY_OUT_OF_SCOPE: Agents work in "+agentEntity+" only.")
}

// entityScoped reports whether the principal is held to the desktop entity.
func entityScoped(p *Principal) bool {
	return p != nil && !p.Row.IsHuman
}

// checkEntity refuses an agent's request for another entity.
func checkEntity(p *Principal, entity string) *apiError {
	if entityScoped(p) && entity != agentEntity {
		return errEntityOutOfScope()
	}
	return nil
}

// optionalEntityLists are the reads that list every entity when the
// request names none.
var optionalEntityLists = map[string]bool{
	"/api/v1/vouchers":              true,
	"/api/v1/journals/pending":      true,
	"/api/v1/audit/agent-activity":  true,
	"/api/v1/audit/no-human-review": true,
}

// enforceEntityScope runs before routing for an agent. It checks the entity
// in the path and the query, narrows unfiltered lists, and checks the
// entity of a voucher or document addressed by id. Bodies are checked in
// their handlers.
func (s *Server) enforceEntityScope(p *Principal, r *http.Request) *apiError {
	if !entityScoped(p) {
		return nil
	}
	path := r.URL.Path
	seg := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")
	switch {
	case len(seg) >= 2 && (seg[0] == "entities" || seg[0] == "attachments"):
		if err := checkEntity(p, seg[1]); err != nil {
			return err
		}
	case len(seg) >= 3 && seg[0] == "reporting":
		if err := checkEntity(p, seg[1]); err != nil {
			return err
		}
	}
	q := r.URL.Query()
	if values, ok := q["entity_code"]; ok {
		for _, v := range values {
			if err := checkEntity(p, v); err != nil {
				return err
			}
		}
	} else if r.Method == http.MethodGet && (optionalEntityLists[path] || strings.HasPrefix(path, "/api/v1/ledger/accounts/")) {
		q.Set("entity_code", agentEntity)
		r.URL.RawQuery = q.Encode()
	}
	if len(seg) >= 2 && seg[1] != "" {
		switch seg[0] {
		case "vouchers", "journals":
			if seg[1] == "pending" {
				break
			}
			snap, err := s.deps.Store.Journal(r.Context(), seg[1])
			if err == nil {
				if apiErr := checkEntity(p, snapStr(snap, "entity_code")); apiErr != nil {
					return apiErr
				}
			}
		case "documents":
			doc, err := s.deps.Store.Document(r.Context(), seg[1])
			if err == nil {
				if apiErr := checkEntity(p, doc.EntityCode); apiErr != nil {
					return apiErr
				}
			}
		}
	}
	return nil
}

// inAgentScope filters a row by its entity for an agent.
func inAgentScope(p *Principal, entity string) bool {
	return !entityScoped(p) || entity == agentEntity
}

// cachedEntity reads a cached journal's entity code.
func cachedEntity(j any) string {
	m, _ := j.(map[string]any)
	entity, _ := m["entity_code"].(string)
	return entity
}
