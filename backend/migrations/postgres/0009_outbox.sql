-- 0009 adds the durable transactional outbox (same step as the SQLite
-- dialect; see that file for the full rationale). NEW-behaviour tables for
-- BL-26 / BL-24, outside the 0001..0006 fixture-equality surface.
--
-- PostgreSQL differences (README reconciliation note 6):
--   * payload_json is json, not jsonb. jsonb stores a decomposed form and
--     answers in ITS form: whitespace normalized to ", " / ": ", and object
--     keys sorted by length then bytes. The adapters store the canonical
--     COMPACT payload (which jsonb always re-spaces), and the reference puts
--     rejected_by before reason / signed_by before period, which jsonb
--     reverses (journal.posted's keys happen to sit in jsonb's order already
--     — that one payload proves nothing either way). The SQLite adapter
--     stores payloads verbatim; jsonb would make the two adapters answer
--     differently for one input. json validates the document and keeps the
--     exact text. Nothing queries the payload (matching is on event_type),
--     so nothing loses.
--   * seq is BIGSERIAL: the monotonic insertion counter (the set's SERIAL
--     convention; bigint because an outbox is append-only).
--   * timestamps are TIMESTAMP WITH TIME ZONE (the set's convention; the
--     adapters read them with ::text).

-- +goose Up
CREATE TABLE outbox_events (
	event_id VARCHAR(36) NOT NULL,
	seq BIGSERIAL NOT NULL,
	event_type VARCHAR(64) NOT NULL,
	entity_code VARCHAR(32) NOT NULL,
	aggregate_id VARCHAR(80) NOT NULL,
	payload_json JSON NOT NULL,
	status VARCHAR(16) NOT NULL CHECK (status IN ('PENDING', 'DISPATCHED', 'FAILED')),
	created_at TIMESTAMP WITH TIME ZONE NOT NULL,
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
	next_attempt_at TIMESTAMP WITH TIME ZONE NOT NULL,
	last_error VARCHAR(500) NOT NULL DEFAULT '',
	delivered_at TIMESTAMP WITH TIME ZONE,
	PRIMARY KEY (delivery_id),
	CONSTRAINT uq_outbox_deliveries_event_subscription UNIQUE (event_id, subscription_id)
);

CREATE INDEX ix_outbox_deliveries_event_id ON outbox_deliveries (event_id);
CREATE INDEX ix_outbox_deliveries_due ON outbox_deliveries (status, next_attempt_at);

-- +goose Down
DROP TABLE outbox_deliveries;
DROP TABLE outbox_events;
