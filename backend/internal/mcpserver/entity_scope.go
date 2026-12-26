package mcpserver

// Entity isolation on the MCP surface (REQ-0035 review P1-13). Until
// REQ-0003 gives principals an entity scope, every role server works in the
// single desktop entity: a call that names another entity is refused, and a
// voucher or exception addressed by id answers not-found when it belongs to
// another entity, so a bot can neither read nor write the other companies'
// books.

import (
	"context"
	"encoding/json"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// CodeEntityOutOfScope refuses a call that names an entity other than the
// one the surface serves.
const CodeEntityOutOfScope = "ENTITY_OUT_OF_SCOPE"

// scopeToDefaultEntity wraps a tool so an entity_code argument other than
// DefaultEntity is refused before the tool runs. An empty or non-string
// value is refused too: the tools would otherwise pass it to an unfiltered
// query.
func scopeToDefaultEntity(fn ToolFunc) ToolFunc {
	return func(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
		if raw, ok := args["entity_code"]; ok && len(raw) > 0 && string(raw) != "null" {
			var code string
			if err := json.Unmarshal(raw, &code); err != nil || code != DefaultEntity {
				return nil, toolerrf(CodeEntityOutOfScope, "此工具只服務 %s，不可操作其他公司的帳。", DefaultEntity)
			}
		}
		return fn(ctx, d, args)
	}
}

// scopedJournal reads one voucher by id and answers not-found when it
// belongs to another entity.
func (d *Dependencies) scopedJournal(ctx context.Context, journalID string) (voucher.Snapshot, error) {
	snap, err := d.Store.Journal(ctx, journalID)
	if err != nil {
		return nil, err
	}
	if snapString(snap, "entity_code") != DefaultEntity {
		return nil, store.NotFound(store.KindVoucherNotFound, "Voucher")
	}
	return snap, nil
}

// exceptionInScope reports whether an exception id belongs to the served
// entity.
func (d *Dependencies) exceptionInScope(ctx context.Context, exceptionID string) (bool, error) {
	rows, err := d.Store.ListExceptions(ctx, store.ExceptionsQuery{EntityCode: DefaultEntity})
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ExceptionID == exceptionID {
			return true, nil
		}
	}
	return false, nil
}
