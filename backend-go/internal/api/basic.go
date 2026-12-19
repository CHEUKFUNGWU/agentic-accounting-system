package api

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/mcproles"
)

func (s *Server) handleSystemOverview(w http.ResponseWriter, r *http.Request) {
	entities := map[string]any{}
	for code, e := range app.CatalogEntities() {
		entities[code] = map[string]any{
			"legal_name": e.LegalName, "entity_structure": e.EntityStructure,
			"jurisdiction": e.Jurisdiction, "currency": e.Currency,
			"accounting_standard": e.AccountingStandard, "tax_id": e.TaxID,
		}
	}
	endpoints := map[string]string{}
	for _, pos := range mcproles.MountedPositions() {
		endpoints[pos.PositionID] = mcproles.RolePath(pos) + "/"
	}
	agentPrincipals := map[string]any{}
	for _, p := range app.CatalogPrincipals() {
		agentPrincipals[p.PrincipalKey] = map[string]any{
			"principal_id": p.PrincipalID, "agent_name": p.DisplayName, "role": roleForPosition(p.PositionID),
			"max_auto_approve_func_amount": p.MaxAutoApproveFuncAmount,
			"min_confidence_threshold":     p.MinConfidenceThreshold,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"target_segments":  []string{"SME (中小企業)", "OPC (One-Person Company / 一人有限公司)", "Sole Proprietor (個體工商戶 / Sole Trader)"},
		"mcp_transport":    "Stateless Streamable HTTP (2026-07-28 Spec)",
		"mcp_endpoints":    endpoints,
		"entities":         entities,
		"agent_principals": agentPrincipals,
	})
}

func (s *Server) handlePrincipals(w http.ResponseWriter, r *http.Request) {
	out := make([]any, 0, len(app.CatalogPrincipals()))
	for _, p := range app.CatalogPrincipals() {
		pos, _ := positions.PositionForPrincipal(p.PrincipalKey, nil)
		role := roleForPosition(p.PositionID)
		out = append(out, map[string]any{
			"principal_key":                p.PrincipalKey,
			"position":                     p.PositionID,
			"is_human":                     pos.IsHuman,
			"principal_id":                 p.PrincipalID,
			"agent_name":                   p.DisplayName,
			"role":                         role,
			"can_create":                   strings.HasPrefix(role, "MAKER_"),
			"can_approve":                  role == "CHECKER_CONTROLLER" || role == "HUMAN_CPA",
			"max_auto_approve_func_amount": p.MaxAutoApproveFuncAmount,
			"min_confidence_threshold":     p.MinConfidenceThreshold,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"principals": out})
}

func (s *Server) handleMCPSurfaces(w http.ResponseWriter, r *http.Request) {
	surfaces := make([]any, 0)
	for _, pos := range mcproles.MountedPositions() {
		tools := mcproles.ToolNames(pos)
		sort.Strings(tools)
		scope := append([]string{}, pos.AccountScope...)
		if scope == nil {
			scope = []string{}
		}
		surfaces = append(surfaces, map[string]any{
			"account_scope": scope,
			"can_prepare":   pos.CanPrepare,
			"can_review":    pos.CanReview,
			"position":      pos.PositionID,
			"principal_key": pos.PrincipalKey,
			"title":         pos.TitleZh,
			"title_en":      pos.TitleEn,
			"tool_count":    len(tools),
			"tools":         tools,
			"url":           mcproles.RolePath(pos) + "/",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"surfaces": surfaces})
}

func (s *Server) handleAgentActivity(w http.ResponseWriter, r *http.Request) {
	entity := r.URL.Query().Get("entity_code")
	if entity == "" {
		entity = "AU-OPC-01"
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	rows, err := s.deps.Store.AuditLogs(r.Context(), store.AuditQuery{EntityCode: entity, Limit: limit})
	if err != nil {
		internalServerError(w)
		return
	}
	activity := make([]any, 0, len(rows))
	for _, row := range rows {
		activity = append(activity, auditView(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(rows), "activity": activity})
}

func auditView(r store.AuditRecord) map[string]any {
	dec := func(raw, fallback string) any {
		if strings.TrimSpace(raw) == "" {
			raw = fallback
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil
		}
		return v
	}
	return map[string]any{
		"log_id": r.LogID, "position": r.Position, "principal_key": r.PrincipalKey,
		"tool": r.Tool, "outcome": r.Outcome, "error_code": r.ErrorCode,
		"error_message": r.ErrorMessage, "entity_code": r.EntityCode,
		"journal_id": r.JournalID, "params": dec(r.ParamsJSON, "{}"),
		"document_sha256s": dec(r.DocumentSHA256s, "[]"), "duration_ms": r.DurationMs,
		"created_at": r.CreatedAt,
	}
}

func (s *Server) handleNoHumanReview(w http.ResponseWriter, r *http.Request) {
	entity := r.URL.Query().Get("entity_code")
	if entity == "" {
		entity = "AU-OPC-01"
	}
	journals, err := s.deps.Store.Journals(r.Context(), store.JournalsQuery{EntityCode: entity})
	if err != nil {
		internalServerError(w)
		return
	}
	rows := []any{}
	for _, j := range journals {
		status := snapStr(j, "status")
		if status != "POSTED" && status != "REVERSED" {
			continue
		}
		createdKey := snapStr(j, "created_by_principal_key")
		approvedKey := snapStr(j, "approved_by_principal_key")
		preparer, _ := positions.PositionForPrincipal(createdKey, nil)
		reviewer, _ := positions.PositionForPrincipal(approvedKey, nil)
		if preparer.IsHuman || reviewer.IsHuman {
			continue
		}
		preparedBy := any(createdKey)
		if preparer.PositionID != "" {
			preparedBy = preparer.PositionID
		}
		reviewedBy := any(approvedKey)
		if reviewer.PositionID != "" {
			reviewedBy = reviewer.PositionID
		}
		basis := snapStr(j, "basis")
		rows = append(rows, map[string]any{
			"voucher_no": snapOpt(j, "voucher_no"), "basis": snapOpt(j, "basis"),
			"amount": snapStr(j, "total_debit"), "prepared_by": preparedBy,
			"reviewed_by":             reviewedBy,
			"requires_human_sampling": basis == "JUDGEMENT" || basis == "EXTRACTED" || basis == "MANUAL",
		})
	}
	needs := 0
	for _, row := range rows {
		if row.(map[string]any)["requires_human_sampling"].(bool) {
			needs++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entity_code": entity, "fully_automated_count": len(rows),
		"needs_sampling_count": needs, "entries": rows,
	})
}

func (s *Server) handleDesktopCompanyFile(w http.ResponseWriter, r *http.Request) {
	path := s.deps.DBPath
	exists := false
	var size int64
	if path != "" {
		if fi, err := statFile(path); err == nil {
			exists = true
			size = fi
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"storage_type": "SQLite WAL (本地開發 / 離線模式)", "engine": "SQLite WAL",
		"file_path": path, "file_size_bytes": size,
		"file_size_formatted": humanFileSize(size), "exists": exists,
		"app_platform": runtime.GOOS, "is_postgres": false,
	})
}

func statFile(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func humanFileSize(size int64) string {
	return strconv.FormatFloat(float64(size)/1024.0, 'f', 1, 64) + " KB"
}

func (s *Server) handleDesktopBackup(w http.ResponseWriter, r *http.Request) {
	now := s.deps.now()
	stamp := now.Format("20060102_150405.000000")
	dir := s.dataDir()
	if dir == "" {
		dir = "."
	}
	target := dir + "/backup_" + stamp
	report, err := s.deps.Store.Backup(r.Context(), target)
	if err != nil {
		internalServerError(w)
		return
	}
	size := int64(0)
	if fi, err := statFile(report.DBFile); err == nil {
		size = fi
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "BACKUP_CREATED", "backup_file": report.DBFile,
		"backup_size_bytes": size, "timestamp": stamp,
	})
}

func snapshotValue(s map[string]json.RawMessage, key string) any {
	raw, ok := s[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	return v
}

func snapStr(m map[string]json.RawMessage, key string) string {
	v := snapshotValue(m, key)
	out, _ := v.(string)
	return out
}

func snapOpt(s map[string]json.RawMessage, key string) any {
	return snapshotValue(s, key)
}

func roleForPosition(positionID string) string {
	switch positionID {
	case "CASHIER":
		return "MAKER_BANK_REC"
	case "AR_CLERK":
		return "MAKER_AR_REVREC"
	case "AP_CLERK":
		return "MAKER_AP"
	case "FA_CLERK":
		return "MAKER_INV_FA"
	case "TAX_CLERK":
		return "MAKER_BOOKKEEPER"
	case "GL_ACCOUNTANT", "FINANCE_MANAGER":
		return "CHECKER_CONTROLLER"
	case "CPA_ADVISOR", "FOUNDER_DIRECTOR":
		return "HUMAN_CPA"
	default:
		return "AUDITOR_INTERNAL"
	}
}

var catalogPrincipalsCached = app.CatalogPrincipals()
