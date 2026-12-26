package pgx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// The durable outbox on PostgreSQL (BL-26/BL-24; same flows as the SQLite
// dialect): the event rows the command transactions enlist, and the delivery
// rows the orchestrator's dispatcher works through. The outbox tables are NEW
// behaviour carried by goose migration 0009; a database that predates it and
// was never migrated reports ErrOutboxTablesMissing (fail closed — an event
// is never dropped silently).

// deliveryAttemptsBeforeFailure is when a delivery stops retrying (the
// dispatcher's five attempts, §3.4): the fifth failed attempt marks FAILED.
const deliveryAttemptsBeforeFailure = 5

// outboxEventSelect is the outbox_events read list with the timestamp cast.
func outboxEventSelect() string {
	cols := make([]string, 0, len(store.OutboxEventColumns))
	for _, c := range store.OutboxEventColumns {
		switch c {
		case "payload_json", "created_at":
			cols = append(cols, c+"::text")
		default:
			cols = append(cols, c)
		}
	}
	return strings.Join(cols, ", ")
}

// outboxMissing reports the "table absent" error of the current schema by
// its SQLSTATE (42P01 undefined_table), the way constraintErr classifies
// constraint violations.
func outboxMissing(err error) bool {
	if err == nil {
		return false
	}
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "42P01"
}

// insertOutboxEventTx writes one event inside the caller's transaction: the
// payload verbatim (the json column keeps the text), status PENDING, seq
// from the column's identity, created_at = the event's own timestamp or the
// command's.
func insertOutboxEventTx(tx *writeTx, ev store.OutboxEvent, at string) error {
	payload, err := store.OutboxPayload(ev.Payload)
	if err != nil {
		return err
	}
	createdAt := ev.CreatedAt
	if createdAt == "" {
		createdAt = at
	}
	ts, err := toTS(createdAt)
	if err != nil {
		return fmt.Errorf("pgx: outbox event created_at: %w", err)
	}
	eventID := ev.EventID
	if eventID == "" {
		generated, err := newUUID(tx)
		if err != nil {
			return fmt.Errorf("pgx: outbox event id: %w", err)
		}
		eventID = generated
	}
	_, err = tx.exec(`INSERT INTO outbox_events (event_id, event_type, entity_code,
		aggregate_id, payload_json, status, created_at)
		VALUES (?, ?, ?, ?, ?, 'PENDING', ?)`,
		eventID, ev.EventType, ev.EntityCode, ev.AggregateID, string(payload), ts)
	if err != nil {
		if outboxMissing(err) {
			return store.ErrOutboxTablesMissing
		}
		return fmt.Errorf("pgx: outbox event insert: %w", err)
	}
	return nil
}

// insertOutboxEventsTx enlists a command's events in order.
func insertOutboxEventsTx(tx *writeTx, events []store.OutboxEvent, at string) error {
	for _, ev := range events {
		if err := insertOutboxEventTx(tx, ev, at); err != nil {
			return err
		}
	}
	return nil
}

// insertPostedEventTx writes the reference's journal.posted event after a
// seal: aggregate_id is the journal, the payload carries the seal.
func insertPostedEventTx(tx *writeTx, journalID, entityCode, postedBy string, entryHash string, blockIndex int64, columns, at string) error {
	payload, err := store.PostedEventPayload(postedBy, entryHash, blockIndex, columns)
	if err != nil {
		return err
	}
	return insertOutboxEventTx(tx, store.OutboxEvent{
		EventType: "journal.posted", EntityCode: entityCode, AggregateID: journalID,
		Payload: payload, CreatedAt: at,
	}, at)
}

// recomputeEventStatusTx applies §3.4's event status: FAILED if any delivery
// of the event is FAILED, DISPATCHED if it has deliveries and all are
// DISPATCHED, otherwise PENDING (an event with no delivery stays PENDING).
func recomputeEventStatusTx(tx *writeTx, eventID string) error {
	if _, err := tx.exec(`UPDATE outbox_events SET status = CASE
		WHEN EXISTS (SELECT 1 FROM outbox_deliveries d
			WHERE d.event_id = outbox_events.event_id AND d.status = 'FAILED') THEN 'FAILED'
		WHEN EXISTS (SELECT 1 FROM outbox_deliveries d WHERE d.event_id = outbox_events.event_id)
			AND NOT EXISTS (SELECT 1 FROM outbox_deliveries d
				WHERE d.event_id = outbox_events.event_id AND d.status <> 'DISPATCHED') THEN 'DISPATCHED'
		ELSE 'PENDING' END
		WHERE event_id = ?`, eventID); err != nil {
		if outboxMissing(err) {
			return store.ErrOutboxTablesMissing
		}
		return fmt.Errorf("pgx: outbox event status: %w", err)
	}
	return nil
}

func (s *Store) EnsureDeliveries(ctx context.Context, targets []store.DeliveryTarget) (int, error) {
	created := 0
	err := withWrite(ctx, s, func(tx *writeTx) error {
		for _, t := range targets {
			if t.SubscriptionID == "" || t.EventType == "" {
				return fmt.Errorf("store: EnsureDeliveries: a target needs a subscription id and an event type")
			}
			// Every stored event of this type that has no delivery for this
			// subscription yet (the reference's matching_rules).
			rows, err := tx.tx.QueryContext(tx.ctx, pgq(`SELECT e.event_id FROM outbox_events e
				WHERE e.event_type = ? AND NOT EXISTS (SELECT 1 FROM outbox_deliveries d
					WHERE d.event_id = e.event_id AND d.subscription_id = ?)
				ORDER BY e.seq`), t.EventType, t.SubscriptionID)
			if err != nil {
				if outboxMissing(err) {
					return store.ErrOutboxTablesMissing
				}
				return fmt.Errorf("pgx: delivery candidates: %w", err)
			}
			var candidates []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return fmt.Errorf("pgx: delivery candidates: %w", err)
				}
				candidates = append(candidates, id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return fmt.Errorf("pgx: delivery candidates: %w", err)
			}
			rows.Close()
			for _, eventID := range candidates {
				deliveryID, err := newUUID(tx)
				if err != nil {
					return fmt.Errorf("pgx: delivery id: %w", err)
				}
				// Insert-if-absent on (event_id, subscription_id): a
				// concurrent creator's uncommitted row makes this one wait,
				// then DO NOTHING. A delivery is due from the moment its
				// event exists (created_at), so the dispatcher needs no
				// clock here.
				res, err := tx.exec(`INSERT INTO outbox_deliveries (delivery_id, event_id,
					subscription_id, status, attempts, next_attempt_at, last_error, delivered_at)
					SELECT ?, event_id, ?, 'PENDING', 0, created_at, '', NULL
					FROM outbox_events WHERE event_id = ?
					ON CONFLICT (event_id, subscription_id) DO NOTHING`, deliveryID, t.SubscriptionID, eventID)
				if err != nil {
					if outboxMissing(err) {
						return store.ErrOutboxTablesMissing
					}
					return fmt.Errorf("pgx: delivery insert: %w", err)
				}
				n, err := res.RowsAffected()
				if err != nil {
					return fmt.Errorf("pgx: delivery insert: %w", err)
				}
				if n == 1 {
					created++
					if err := recomputeEventStatusTx(tx, eventID); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	return created, err
}

// ClaimDueDeliveries leases up to limit due rows in one transaction. The
// rows are locked with SELECT ... FOR UPDATE SKIP LOCKED — this adapter's
// row-lock discipline, with the skip option a lease needs: a second claimer
// does not wait on the rows the first is leasing (a plain FOR UPDATE with
// LIMIT applies the limit BEFORE locking, so the waiter would re-check those
// rows, find them no longer due, and return fewer rows than are available);
// it skips them and leases the next due ones. Two claimers therefore never
// receive the same row, and together they take what is due.
func (s *Store) ClaimDueDeliveries(ctx context.Context, now string, leaseSeconds int, limit int) ([]store.Delivery, error) {
	if leaseSeconds <= 0 || limit <= 0 {
		return nil, fmt.Errorf("store: ClaimDueDeliveries: leaseSeconds and limit must be positive (got %d, %d)", leaseSeconds, limit)
	}
	nowTS, err := toTS(now)
	if err != nil {
		return nil, fmt.Errorf("pgx: claim now: %w", err)
	}
	leaseISO, err := store.AddSeconds(now, int64(leaseSeconds))
	if err != nil {
		return nil, fmt.Errorf("pgx: claim lease: %w", err)
	}
	leaseTS, err := toTS(leaseISO)
	if err != nil {
		return nil, fmt.Errorf("pgx: claim lease: %w", err)
	}
	out := []store.Delivery{}
	err = withWrite(ctx, s, func(tx *writeTx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, pgq(`SELECT delivery_id FROM outbox_deliveries
			WHERE status = 'PENDING' AND next_attempt_at <= ?
			ORDER BY next_attempt_at, delivery_id LIMIT ? FOR UPDATE SKIP LOCKED`), nowTS, limit)
		if err != nil {
			if outboxMissing(err) {
				return store.ErrOutboxTablesMissing
			}
			return fmt.Errorf("pgx: claim select: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return fmt.Errorf("pgx: claim select: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("pgx: claim select: %w", err)
		}
		rows.Close()
		if len(ids) == 0 {
			return nil
		}
		// A claim counts as an attempt (REQ-0035 review P2-16): a worker that
		// crashed holding the lease still used one, so a delivery that keeps
		// crashing reaches FAILED instead of being retried forever.
		var claimed []string
		for _, id := range ids {
			var attempts int
			var eventID string
			if err := tx.queryRow(`SELECT attempts, event_id FROM outbox_deliveries WHERE delivery_id = ?`, id).Scan(&attempts, &eventID); err != nil {
				return fmt.Errorf("pgx: claim read: %w", err)
			}
			if attempts >= deliveryAttemptsBeforeFailure {
				if _, err := tx.exec(`UPDATE outbox_deliveries SET status = 'FAILED',
					last_error = 'lease expired after the last attempt' WHERE delivery_id = ? AND status = 'PENDING'`, id); err != nil {
					return fmt.Errorf("pgx: claim exhaust: %w", err)
				}
				if err := recomputeEventStatusTx(tx, eventID); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.exec(`UPDATE outbox_deliveries SET next_attempt_at = ?, attempts = attempts + 1
				WHERE delivery_id = ? AND status = 'PENDING'`, leaseTS, id); err != nil {
				return fmt.Errorf("pgx: claim lease: %w", err)
			}
			claimed = append(claimed, id)
		}
		if len(claimed) == 0 {
			return nil
		}
		out, err = loadDeliveriesTx(tx, claimed)
		for i := range out {
			out[i].Lease = leaseTS
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// loadDeliveriesTx reads the claimed rows joined with their events, in the
// claim order given.
func loadDeliveriesTx(tx *writeTx, ids []string) ([]store.Delivery, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.tx.QueryContext(tx.ctx, pgq(`SELECT d.delivery_id, d.subscription_id, e.event_id,
		e.event_type, e.entity_code, e.aggregate_id, e.payload_json::text
		FROM outbox_deliveries d JOIN outbox_events e ON e.event_id = d.event_id
		WHERE d.delivery_id IN (`+placeholders+`)`), args...)
	if err != nil {
		return nil, fmt.Errorf("pgx: delivery read: %w", err)
	}
	defer rows.Close()
	byID := map[string]store.Delivery{}
	for rows.Next() {
		d, err := store.ScanDelivery(rows.Scan)
		if err != nil {
			return nil, err
		}
		byID[d.DeliveryID] = d
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgx: delivery read: %w", err)
	}
	out := make([]store.Delivery, 0, len(ids))
	for _, id := range ids {
		if d, ok := byID[id]; ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// RecordDelivery settles one claimed delivery and recomputes its event's
// status, in one transaction. ok marks it DISPATCHED (delivered_at = at,
// last_error cleared). A failure counts the attempt: the fifth FAILED, an
// earlier one back to PENDING with next_attempt_at = nextAttemptAt.
//
// The write applies to a delivery that is still PENDING — the state a claim
// leaves it in. A report that arrives after a superseded lease (the row was
// re-claimed and settled by another worker) changes nothing: without this
// guard a late failure would re-queue an already DISPATCHED delivery and
// dispatch the event twice. An unknown delivery is DELIVERY_NOT_FOUND.
func (s *Store) RecordDelivery(ctx context.Context, deliveryID, lease string, ok bool, errText string, at string, nextAttemptAt string) error {
	atTS, err := toTS(at)
	if err != nil {
		return fmt.Errorf("pgx: delivery at: %w", err)
	}
	var nextTS string
	if !ok {
		if nextAttemptAt == "" {
			return fmt.Errorf("store: RecordDelivery: nextAttemptAt is required for a failed delivery (the store has no clock)")
		}
		if nextTS, err = toTS(nextAttemptAt); err != nil {
			return fmt.Errorf("pgx: delivery next_attempt_at: %w", err)
		}
	}
	// An empty lease matches no claim (NULL never equals a timestamp).
	var leaseArg any
	if lease != "" {
		leaseArg = lease
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		var res sql.Result
		var err error
		if ok {
			res, err = tx.exec(`UPDATE outbox_deliveries SET status = 'DISPATCHED',
				delivered_at = ?, last_error = '' WHERE delivery_id = ? AND status = 'PENDING' AND next_attempt_at = ?`, atTS, deliveryID, leaseArg)
			if err != nil {
				return fmt.Errorf("pgx: delivery dispatch: %w", err)
			}
		} else {
			// The claim already counted the attempt.
			res, err = tx.exec(`UPDATE outbox_deliveries SET
				status = CASE WHEN attempts >= ? THEN 'FAILED' ELSE 'PENDING' END,
				next_attempt_at = ?, last_error = ?
				WHERE delivery_id = ? AND status = 'PENDING' AND next_attempt_at = ?`,
				deliveryAttemptsBeforeFailure, nextTS, store.ClipRunes(errText, 500), deliveryID, leaseArg)
			if err != nil {
				return fmt.Errorf("pgx: delivery retry: %w", err)
			}
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pgx: delivery record: %w", err)
		}
		var eventID string
		err = tx.queryRow(`SELECT event_id FROM outbox_deliveries WHERE delivery_id = ?`, deliveryID).Scan(&eventID)
		if err == sql.ErrNoRows {
			return store.NotFound(store.KindDeliveryNotFound, "Delivery '"+deliveryID+"'")
		}
		if err != nil {
			return fmt.Errorf("pgx: delivery lookup: %w", err)
		}
		if n != 1 {
			return nil // no longer PENDING, or re-claimed under a newer lease: nothing to record
		}
		return recomputeEventStatusTx(tx, eventID)
	})
}

func (s *Store) RecentOutboxEvents(ctx context.Context, limit int) ([]store.OutboxEventRow, error) {
	if limit <= 0 {
		limit = 100 // the endpoint's "newest 100"
	}
	rows, err := s.db.QueryContext(ctx, pgq(`SELECT `+outboxEventSelect()+`
		FROM outbox_events ORDER BY created_at DESC, seq DESC LIMIT ?`), limit)
	if err != nil {
		if outboxMissing(err) {
			return nil, store.ErrOutboxTablesMissing
		}
		return nil, fmt.Errorf("pgx: outbox events: %w", err)
	}
	defer rows.Close()
	out := []store.OutboxEventRow{}
	for rows.Next() {
		r, err := store.ScanOutboxEvent(rows.Scan, func(stored string) (string, error) {
			return store.OutboxISO(stored, renderTS)
		})
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
