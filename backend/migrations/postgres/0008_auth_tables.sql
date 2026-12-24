-- 0008 adds the six auth tables of the frozen reference's core/auth.py
-- (same step as the SQLite dialect; see that file for the full rationale).
-- The reference's auth models live on the SHARED Base, so a real Python
-- deployment created them on PostgreSQL too (asyncpg); the Go backend must
-- read identities from such a database (P4 Bearer resolution).
--
-- Integer timestamps carry unix seconds on BOTH dialects (auth.py uses
-- Integer, not DateTime); BOOLEAN maps SQLAlchemy's Boolean directly.
-- The threshold columns carry exact decimal strings as VARCHAR(32) —
-- see the SQLite dialect's DEVIATION note and README reconciliation note 5.

-- +goose Up
CREATE TABLE IF NOT EXISTS principals (
	principal_id VARCHAR(36) NOT NULL,
	principal_key VARCHAR(80) NOT NULL,
	display_name VARCHAR(160) NOT NULL,
	position_id VARCHAR(40) NOT NULL,
	is_human BOOLEAN NOT NULL,
	status VARCHAR(16) NOT NULL,
	max_auto_approve_func_amount VARCHAR(32) NOT NULL,
	min_confidence_threshold VARCHAR(32) NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (principal_id),
	CONSTRAINT uq_principals_principal_key UNIQUE (principal_key)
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
