-- 0008 adds the six auth tables of the frozen reference's core/auth.py
-- (principals, principal_secrets, api_credentials, auth_sessions,
-- auth_events, auth_throttles). They sit on the SHARED Base: a real Python
-- deployment's init_db creates them in the SAME database as the ledger, so
-- the Go backend must be able to open such a ledger and read identities
-- (P4: aas1. Bearer credential resolution). The committed parity fixture
-- lacks them only because its generator never imported the auth module —
-- the tables therefore sit outside the 0001..0006 fixture-equality surface,
-- next to 0007's command_receipts, and are asserted separately
-- (assertAuthTables in migrations_test.go).
--
-- Column shapes mirror auth.py's models exactly:
--   String(36) primary keys, Integer (unix seconds) timestamps,
--   sha256 token hashes as String(64) with a UNIQUE index (auth.py
--   ApiCredentialModel.token_hash, unique=True), argon2 PHC strings as
--   Text password hashes.
--
-- DEVIATION (recorded in migrations/README.md reconciliation note 5):
--   max_auto_approve_func_amount Numeric(18,4) and
--   min_confidence_threshold Numeric(5,4) become TEXT carrying exact
--   decimal strings. The reference's SQLite NUMERIC affinity would store
--   these thresholds as floats — a latent imprecision on an
--   approval-policy boundary; the Go port keeps exact decimals per
--   ADR-0002 D4, so the values cross as "0.0000" / "0.9000" strings.

-- +goose Up
CREATE TABLE IF NOT EXISTS principals (
	principal_id VARCHAR(36) NOT NULL,
	principal_key VARCHAR(80) NOT NULL,
	display_name VARCHAR(160) NOT NULL,
	position_id VARCHAR(40) NOT NULL,
	is_human BOOLEAN NOT NULL,
	status VARCHAR(16) NOT NULL,
	max_auto_approve_func_amount TEXT NOT NULL,
	min_confidence_threshold TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (principal_id),
	UNIQUE (principal_key)
);

CREATE TABLE IF NOT EXISTS principal_secrets (
	principal_id VARCHAR(36) NOT NULL,
	password_hash TEXT NOT NULL,
	PRIMARY KEY (principal_id),
	FOREIGN KEY(principal_id) REFERENCES principals (principal_id)
);

CREATE TABLE IF NOT EXISTS api_credentials (
	credential_id VARCHAR(36) NOT NULL,
	principal_id VARCHAR(36) NOT NULL,
	token_prefix VARCHAR(16) NOT NULL,
	token_hash VARCHAR(64) NOT NULL,
	issued_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	last_used_at INTEGER,
	revoked_at INTEGER,
	PRIMARY KEY (credential_id),
	FOREIGN KEY(principal_id) REFERENCES principals (principal_id)
);

CREATE INDEX IF NOT EXISTS ix_api_credentials_principal_id ON api_credentials (principal_id);
CREATE UNIQUE INDEX IF NOT EXISTS ix_api_credentials_token_hash ON api_credentials (token_hash);

CREATE TABLE IF NOT EXISTS auth_sessions (
	session_id VARCHAR(64) NOT NULL,
	principal_id VARCHAR(36) NOT NULL,
	csrf_hash VARCHAR(64) NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	revoked_at INTEGER,
	PRIMARY KEY (session_id),
	FOREIGN KEY(principal_id) REFERENCES principals (principal_id)
);

CREATE INDEX IF NOT EXISTS ix_auth_sessions_principal_id ON auth_sessions (principal_id);

CREATE TABLE IF NOT EXISTS auth_events (
	event_id VARCHAR(36) NOT NULL,
	occurred_at INTEGER NOT NULL,
	event VARCHAR(40) NOT NULL,
	principal_key VARCHAR(80) NOT NULL,
	credential_id VARCHAR(64),
	detail VARCHAR(500) NOT NULL,
	PRIMARY KEY (event_id)
);

CREATE INDEX IF NOT EXISTS ix_auth_events_occurred_at ON auth_events (occurred_at);

CREATE TABLE IF NOT EXISTS auth_throttles (
	bucket VARCHAR(64) NOT NULL,
	failures INTEGER NOT NULL,
	window_start INTEGER NOT NULL,
	locked_until INTEGER NOT NULL,
	PRIMARY KEY (bucket)
);

-- +goose Down
DROP TABLE auth_throttles;
DROP TABLE auth_events;
DROP TABLE auth_sessions;
DROP TABLE api_credentials;
DROP TABLE principal_secrets;
DROP TABLE principals;
