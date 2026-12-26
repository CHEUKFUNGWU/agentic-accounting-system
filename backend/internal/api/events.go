package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// handleEventsStream is the frozen /api/v1/events/stream endpoint: server-sent
// events carrying outbox rows committed after the subscription opened. The
// durable outbox is the source of truth (BL-26); the stream polls the same
// store view the REST ledger endpoint reads, so a restart neither loses an
// event nor replays history as if it were new.
func (s *Server) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	flusher, ok := w.(http.Flusher)
	if !ok {
		internalServerError(w)
		return
	}
	ctx := r.Context()
	baseline, err := s.deps.Store.RecentOutboxEvents(ctx, 1000)
	if err != nil {
		internalServerError(w)
		return
	}
	seen := make(map[string]bool, len(baseline))
	for _, e := range baseline {
		seen[e.EventID] = true
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	markSkipNoStore(w)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rows, err := s.deps.Store.RecentOutboxEvents(ctx, 1000)
			if err != nil {
				return
			}
			// rows are newest-first; publish oldest-first so frame order is
			// commit order.
			var fresh []store.OutboxEventRow
			for i := len(rows) - 1; i >= 0; i-- {
				if !seen[rows[i].EventID] {
					fresh = append(fresh, rows[i])
				}
			}
			for _, row := range fresh {
				seen[row.EventID] = true
				if !inAgentScope(p, row.EntityCode) {
					continue
				}
				var payload any
				dec := json.NewDecoder(bytes.NewReader(row.Payload))
				dec.UseNumber()
				if err := dec.Decode(&payload); err != nil {
					payload = map[string]any{}
				}
				frame := map[string]any{
					"event_id": row.EventID, "event_type": row.EventType,
					"entity_code": row.EntityCode, "aggregate_id": row.AggregateID,
					"status": row.Status, "created_at": row.CreatedAt, "payload": payload,
				}
				data, err := json.Marshal(frame)
				if err != nil {
					return
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}
