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
	// The server's ReadTimeout bounds reading a request; a stream outlives
	// it, so its read deadline is cleared (REQ-0035 review P3-12).
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	markSkipNoStore(w)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// The stream reads the outbox every eventPollInterval (it read every
	// 15ms before REQ-0035 review P2-26), rechecks the caller's session or
	// credential every second so a logout or revocation ends it, and ends
	// when the server shuts down.
	interval := s.deps.eventPollInterval()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	recheckEvery := int(time.Second / interval)
	if recheckEvery < 1 {
		recheckEvery = 1
	}
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.streams.Done():
			return
		case <-ticker.C:
			ticks++
			if ticks%recheckEvery == 0 {
				if _, ok := s.currentPrincipal(discardWriter{}, r); !ok {
					return
				}
			}
			rows, err := s.deps.Store.RecentOutboxEvents(ctx, 1000)
			if err != nil {
				return
			}
			// rows are newest-first; publish oldest-first so frame order is
			// commit order.
			var fresh []store.OutboxEventRow
			window := make(map[string]bool, len(rows))
			for i := len(rows) - 1; i >= 0; i-- {
				window[rows[i].EventID] = true
				if !seen[rows[i].EventID] {
					fresh = append(fresh, rows[i])
				}
			}
			// Only the current window can hold an unseen event, so seen
			// keeps that window and no more (it grew without bound).
			seen = window
			for _, row := range fresh {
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

// discardWriter answers the stream's session recheck, whose refusal is not
// sent: the stream simply ends.
type discardWriter struct{}

func (discardWriter) Header() http.Header         { return http.Header{} }
func (discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardWriter) WriteHeader(int)             {}
