-- 0009 adds the durable transactional outbox — the BL-26 fix (no durable
-- transactional outbox) and, with it, the delivery rows whose FAILED state
-- is the BL-24 fix (a failed delivery was marked dispatched). Both tables are
-- NEW-behaviour tables: no Python schema holds them (the reference kept its
-- events in an in-memory list), so they sit deliberately outside the
-- 0001..0006 fixture-equality surface (migrations_test.go excludes them from
-- the comparison and asserts their shape separately, like 0007/0008).
--
-- outbox_events   one row per domain event, enlisted by the store adapter
--                 INSIDE the command transaction (design rule 5), so an
--                 event is never written for a rolled-back command.
-- outbox_deliveries  one row per (event, subscription): the dispatcher's unit
--                 of work, created insert-if-absent by the orchestrator.
--
-- Decisions (README reconciliation note 6):
--   * event_id is the PRIMARY KEY (the wire identity). seq is a monotonic
--     insertion counter: with the harness's frozen clock every event of a
--     case carries the same created_at, and "newest first" (the reference's
--     in-memory insert(0, event)) must still be a defined order.
--   * payload_json is the reference's payload dict, key order and all. It is
--     TEXT here; the PostgreSQL dialect uses json (NOT jsonb) for the same
--     reason — jsonb reorders keys.
--   * status is PENDING | DISPATCHED | FAILED with a CHECK: the event is
--     DISPATCHED only when every delivery of it is, FAILED when any is, and
--     stays PENDING when it has no delivery at all (reference semantics).
--   * UNIQUE (event_id, subscription_id) is what makes EnsureDeliveries
--     insert-if-absent under concurrency.
--   * created_at / next_attempt_at / delivered_at are DATETIME in the
--     adapters' SQLAlchemy storage form (no unix integers here).
-- Deliberately absent: foreign keys from deliveries to events (a retention
-- policy for an append-only outbox is not defined yet; nothing deletes).

-- +goose Up
CREATE TABLE outbox_events (
	event_id VARCHAR(36) NOT NULL,
	seq INTEGER NOT NULL,
	event_type VARCHAR(64) NOT NULL,
	entity_code VARCHAR(32) NOT NULL,
	aggregate_id VARCHAR(80) NOT NULL,
	payload_json TEXT NOT NULL,
	status VARCHAR(16) NOT NULL CHECK (status IN ('PENDING', 'DISPATCHED', 'FAILED')),
	created_at DATETIME NOT NULL,
	PRIMARY KEY (event_id),
	UNIQUE (seq)
);

CREATE INDEX ix_outbox_events_event_type ON outbox_events (event_type);
CREATE INDEX ix_outbox_events_created_at ON outbox_events (created_at);

CREATE TABLE outbox_deliveries (
	delivery_id VARCHAR(36) NOT NULL,
	event_id VARCHAR(36) NOT NULL,
	subscription_id VARCHAR(36) NOT NULL,
	status VARCHAR(16) NOT NULL CHECK (status IN ('PENDING', 'DISPATCHED', 'FAILED')),
	attempts INTEGER NOT NULL DEFAULT 0,
	next_attempt_at DATETIME NOT NULL,
	last_error VARCHAR(500) NOT NULL DEFAULT '',
	delivered_at DATETIME,
	PRIMARY KEY (delivery_id),
	UNIQUE (event_id, subscription_id)
);

CREATE INDEX ix_outbox_deliveries_event_id ON outbox_deliveries (event_id);
CREATE INDEX ix_outbox_deliveries_due ON outbox_deliveries (status, next_attempt_at);

-- +goose Down
DROP TABLE outbox_deliveries;
DROP TABLE outbox_events;
