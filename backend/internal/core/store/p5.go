package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
)

// This file carries the P5 additions to the seam's value types: the durable
// outbox (BL-26/BL-24), the human-session auth surface of core/auth.py,
// api_auth.py and auth_cli.py, the Monolith workspace row, the
// reference-data rows the ledger core seeds and serves (core/ledger.py), and
// the two legacy ingress proposals (BL-28). Wire forms mirror the
// reference's dict shapes: JSON tags are snake_case except where the
// reference's wire is camelCase (the admin overview). Timestamps stay
// arguments — unix-second integers for the auth tables (auth.py's Integer
// columns), ISO 8601 strings everywhere else — because the store has no
// clock. The helpers at the bottom are the mapping both adapters share so
// the two dialects behave identically (adapter plumbing, not caller
// surface).

// P5 refusal kinds not owned by a pure package. Kinds with a reference
// message prefix mirror it; the rest name a state the reference raised as a
// bare ValueError or never reached.
const (
	// KindLoginThrottled is api_auth.login's 429 ("Too many login attempts",
	// Retry-After: 900).
	KindLoginThrottled = "LOGIN_THROTTLED"
	// KindPrincipalNotFound and KindPrincipalSecretNotFound answer the
	// principal and password lookups of login.
	KindPrincipalNotFound       = "PRINCIPAL_NOT_FOUND"
	KindPrincipalSecretNotFound = "PRINCIPAL_SECRET_NOT_FOUND"
	// KindSessionNotFound is get_current_principal's missing session row.
	KindSessionNotFound = "SESSION_NOT_FOUND"
	// KindProvisionConflict is provision_principal's refusal to change an
	// existing identity's position or kind, or to give it a second password.
	KindProvisionConflict = "PROVISION_CONFLICT"
	// KindCredentialNotFound is auth_cli revoke-key's "Unknown credential ID."
	KindCredentialNotFound = "CREDENTIAL_NOT_FOUND"
	// KindWorkspaceNotFound reports a database with no "monolith" workspace
	// row (EnsureWorkspace creates it).
	KindWorkspaceNotFound = "WORKSPACE_NOT_FOUND"
	// KindDeliveryNotFound is RecordDelivery against an unknown delivery.
	KindDeliveryNotFound = "DELIVERY_NOT_FOUND"
	// KindOutboxPayloadInvalid refuses a payload that is not JSON.
	// PostgreSQL's json column refuses it anyway; the adapters refuse it on
	// both dialects so they behave the same.
	KindOutboxPayloadInvalid = "OUTBOX_PAYLOAD_INVALID"
)

// ErrLoginThrottled is the login budget's refusal: one bucket had no attempt
// left (locked, or 20 failures inside its 15-minute window). It is the
// *Error itself, so both errors.Is and KindOf recognise it; the header
// (Retry-After: 900) is the caller's.
var ErrLoginThrottled = &Error{Kind: KindLoginThrottled, Message: "Too many login attempts. Please try again later."}

// ErrOutboxTablesMissing reports that the outbox tables do not exist — a
// database predating migration 0009 that was never migrated (same stance as
// ErrReceiptsTableMissing: fail closed, never drop an event silently).
var ErrOutboxTablesMissing = errors.New("store: outbox tables missing (needs a goose migration)")

// ---------------------------------------------------------------------------
// Outbox (BL-26/BL-24) — the durable transactional outbox
// ---------------------------------------------------------------------------

// Outbox status vocabulary of both tables.
const (
	OutboxPending    = "PENDING"
	OutboxDispatched = "DISPATCHED"
	OutboxFailed     = "FAILED"
)

// OutboxEvent is one enlisted event: what SaveJournalCommand.Events,
// PostVoucherCommand.Events and the proposal commands carry, and what the
// adapters write inside the command's transaction (design rule 5). Payload is
// the reference's payload dict as canonical JSON and is stored verbatim
// (empty takes the reference's default, {}); an empty EventID takes the
// reference's default uuid4; an empty CreatedAt takes the command's own
// timestamp. The wire form of a stored event is OutboxEventRow.
//
// The canonical payload form is COMPACT JSON in the reference's key order
// (CompactJSON; PostedEventPayload shows it) — never Python's
// default-separator form, never HTML-escaped. See PostedEventPayload for why.
type OutboxEvent struct {
	EventID     string
	EventType   string
	EntityCode  string
	AggregateID string
	// Payload is canonical JSON (the reference's payload dict).
	Payload []byte
	// CreatedAt is ISO 8601.
	CreatedAt string
}

// OutboxEventRow is one stored event. CreatedAt comes back in the
// reference's DomainOutboxEvent.created_at form on both adapters (see
// OutboxISO).
type OutboxEventRow struct {
	OutboxEvent
	Status string
}

// MarshalJSON renders the REST wire dict — main.py get_journals'
// recent_outbox_events — exactly as FastAPI's JSONResponse encodes it: the
// reference's key order, compact, payload compacted with its own key order
// and values preserved (a []byte field would otherwise encode as base64).
//
// It is NOT the SSE frame's form: main.py dumps that dict with Python's
// default separators (", " and ": "), so the SSE handler renders the frame
// itself (DecodeOrdered, then PyEncode) instead of marshaling the row.
func (r OutboxEventRow) MarshalJSON() ([]byte, error) {
	payload := r.Payload
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = []byte("{}")
	}
	if !json.Valid(payload) {
		return nil, fmt.Errorf("store: outbox event %s: payload is not JSON", r.EventID)
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for _, f := range []struct {
		key string
		v   any
	}{
		{"event_id", r.EventID}, {"event_type", r.EventType}, {"entity_code", r.EntityCode},
		{"aggregate_id", r.AggregateID}, {"status", r.Status}, {"created_at", r.CreatedAt},
		{"payload", json.RawMessage(payload)},
	} {
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		buf.WriteString(`"` + f.key + `":`)
		if err := writeCompact(&buf, f.v); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// DeliveryTarget names one subscription's interest: every stored event of
// EventType gets a delivery row for SubscriptionID. The orchestrator maps
// its own subscription rules to these; the store knows no agent rules.
type DeliveryTarget struct {
	SubscriptionID string
	EventType      string
}

// Delivery is one outbox_deliveries row joined with its parent event: the
// dispatcher's unit of work. The envelope fields are the parent event's (the
// dispatch envelope JSON is built by the orchestrator from them and its
// subscription rule). EventPayload is the brief's §4 name for the payload;
// it aliases Payload's bytes.
type Delivery struct {
	DeliveryID     string
	SubscriptionID string
	// The parent event's envelope fields (OutboxEventRow's).
	EventID      string
	EventType    string
	EntityCode   string
	AggregateID  string
	Payload      []byte
	EventPayload []byte
	// Lease is the claim's fencing token: RecordDelivery records an outcome
	// only while the delivery still holds this lease, so a worker whose
	// lease expired and was re-claimed cannot overwrite the newer claim
	// (REQ-0035 review P2-16).
	Lease string
}

// OutboxEventColumns is the outbox_events read list (the PostgreSQL adapter
// casts created_at to text).
var OutboxEventColumns = []string{
	"event_id", "event_type", "entity_code", "aggregate_id", "payload_json",
	"status", "created_at",
}

// ScanOutboxEvent scans one outbox_events row (columns in OutboxEventColumns
// order); renderTS converts the stored created_at to the ISO wire form.
func ScanOutboxEvent(scan func(dest ...any) error, renderTS func(string) (string, error)) (OutboxEventRow, error) {
	var r OutboxEventRow
	var payload, createdAt sql.NullString
	if err := scan(&r.EventID, &r.EventType, &r.EntityCode, &r.AggregateID,
		&payload, &r.Status, &createdAt); err != nil {
		return OutboxEventRow{}, err
	}
	r.Payload = []byte(payload.String)
	if createdAt.Valid {
		iso, err := renderTS(createdAt.String)
		if err != nil {
			return OutboxEventRow{}, err
		}
		r.CreatedAt = iso
	}
	return r, nil
}

// DeliveryColumns is the delivery-with-event read list, in ScanDelivery's
// order.
var DeliveryColumns = []string{
	"delivery_id", "subscription_id", "event_id", "event_type", "entity_code",
	"aggregate_id", "payload_json",
}

// ScanDelivery scans one delivery joined with its event (columns in
// DeliveryColumns order).
func ScanDelivery(scan func(dest ...any) error) (Delivery, error) {
	var d Delivery
	var payload sql.NullString
	if err := scan(&d.DeliveryID, &d.SubscriptionID, &d.EventID, &d.EventType,
		&d.EntityCode, &d.AggregateID, &payload); err != nil {
		return Delivery{}, err
	}
	d.Payload = []byte(payload.String)
	d.EventPayload = d.Payload
	return d, nil
}

// OutboxPayload is the payload an adapter stores: verbatim, with the
// reference's default ({}) for an empty one. Bytes that are not JSON refuse
// with OUTBOX_PAYLOAD_INVALID — PostgreSQL's json column rejects them, and
// the SQLite adapter refuses them too so the two dialects behave alike.
func OutboxPayload(payload []byte) ([]byte, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return []byte("{}"), nil
	}
	if !json.Valid(payload) {
		return nil, &Error{Kind: KindOutboxPayloadInvalid, Message: "Outbox event payload is not JSON."}
	}
	return payload, nil
}

// OutboxISO renders a stored outbox timestamp in the reference's
// DomainOutboxEvent.created_at form — datetime.now(timezone.utc).isoformat():
// tz-aware UTC, "+00:00" suffix, microseconds only when nonzero — on BOTH
// adapters. Unlike the journal rows (whose SQLite DATETIME round trip drops
// the offset in the reference), the reference's outbox events never reached
// a database, so their wire form is always tz-aware; rendering it per
// dialect would hand the journals and SSE endpoints a different string per
// adapter. renderTS is the adapter's stored-timestamp reader.
func OutboxISO(stored string, renderTS func(string) (string, error)) (string, error) {
	iso, err := renderTS(stored)
	if err != nil {
		return "", err
	}
	t, err := ParseISOTime(iso)
	if err != nil {
		return "", err
	}
	return pyISOFormat(t), nil
}

// PostedEventPayload is the payload of the journal.posted event the
// reference published after a seal (mcp_server.review_and_approve_proposal):
// the reference's keys in the reference's order, block_index a JSON number.
//
// It is written in the canonical payload form, COMPACT JSON. That is
// FastAPI's JSONResponse encoding, so the REST recent_outbox_events list
// renders a stored payload byte for byte. The reference's SSE frame dumps
// the same dict with Python's default separators (", " and ": "), so the SSE
// handler re-expands it (DecodeOrdered, then PyEncode) rather than embedding
// the stored bytes — the reference itself renders the two channels
// differently, and REST is the golden-compared one.
func PostedEventPayload(postedBy, entryHash string, blockIndex int64, columns string) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for _, kv := range []struct {
		key string
		v   any
	}{
		{"posted_by", postedBy}, {"entry_hash", entryHash},
		{"block_index", blockIndex}, {"trial_balance_columns", columns},
	} {
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		buf.WriteString(`"` + kv.key + `":`)
		if err := writeCompact(&buf, kv.v); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// CompactJSON re-encodes a JSON document the way FastAPI's JSONResponse does:
// object key order preserved, separators (",", ":"), no HTML escaping, raw
// UTF-8, number tokens untouched. It is the canonical form of an outbox
// payload (OutboxEvent) and the form every REST body the reference serves
// takes — PyEncode is the reference's other form, json.dumps' defaults, used
// for text columns and the SSE frame.
func CompactJSON(raw []byte) ([]byte, error) {
	v, err := DecodeOrdered(raw)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writeCompactValue(&buf, v)
	return buf.Bytes(), nil
}

// writeCompactValue writes a DecodeOrdered value compactly (CompactJSON).
func writeCompactValue(buf *bytes.Buffer, v any) {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(t.String())
	case string:
		_ = writeCompact(buf, t) // a Go string: Encode cannot fail
	case pyObject:
		buf.WriteByte('{')
		for i, kv := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			_ = writeCompact(buf, kv.Key)
			buf.WriteByte(':')
			writeCompactValue(buf, kv.Value)
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCompactValue(buf, item)
		}
		buf.WriteByte(']')
	default:
		panic(fmt.Sprintf("store: CompactJSON: unhandled value type %T", v))
	}
}

// AddSeconds moves an ISO timestamp (the callers' clock arithmetic — a
// delivery's backoff — stays in the store's timestamp vocabulary). The result
// is the outbox's wire form (OutboxISO): tz-aware UTC, "+00:00", microseconds
// only when nonzero.
func AddSeconds(iso string, seconds int64) (string, error) {
	t, err := ParseISOTime(iso)
	if err != nil {
		return "", err
	}
	return pyISOFormat(t.Add(time.Duration(seconds) * time.Second)), nil
}

// ClipRunes truncates s to at most n characters (runes), the width rule of
// the VARCHAR(n) columns the adapters write on both dialects (SQLite
// enforces no width; PostgreSQL counts characters).
func ClipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= n {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// writeCompact appends one JSON value the way FastAPI's JSONResponse encodes
// it: compact, no HTML escaping, raw UTF-8. Encoder.Encode appends a
// newline; it is trimmed so a value written between separators carries no
// whitespace the reference's response does not have.
func writeCompact(buf *bytes.Buffer, v any) error {
	var one bytes.Buffer
	enc := json.NewEncoder(&one)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Write(bytes.TrimRight(one.Bytes(), "\n"))
	return nil
}

// MarshalCompact encodes a Go value as a JSON byte slice the way
// writeCompact does — FastAPI's form. The adapters render the legacy log
// rows (PersonalSplit, CustomAJE) with it; a plain json.Marshal would
// HTML-escape "<", ">" and "&", which the reference's responses never do.
func MarshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeCompact(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------------------------------------------------------------------------
// Auth (core/auth.py, api_auth.py, auth_cli.py)
// ---------------------------------------------------------------------------

// AuthSession mirrors one auth_sessions row. Opaque session and CSRF tokens
// are stored only as sha256 digests (SessionID is digest(token)); the
// timestamps are unix seconds. RevokedAt and expiry are carried as stored —
// refusing a revoked or expired session is policy (internal/api), never a
// WHERE clause.
type AuthSession struct {
	SessionID   string `json:"session_id"`
	PrincipalID string `json:"principal_id"`
	CSRFHash    string `json:"csrf_hash"`
	CreatedAt   int64  `json:"created_at"`
	ExpiresAt   int64  `json:"expires_at"`
	RevokedAt   *int64 `json:"revoked_at"`
}

// AuthSessionColumns is the auth_sessions read list.
var AuthSessionColumns = []string{
	"session_id", "principal_id", "csrf_hash", "created_at", "expires_at", "revoked_at",
}

// ScanAuthSession scans one auth_sessions row (columns in AuthSessionColumns
// order).
func ScanAuthSession(scan func(dest ...any) error) (AuthSession, error) {
	var s AuthSession
	var revoked sql.NullInt64
	if err := scan(&s.SessionID, &s.PrincipalID, &s.CSRFHash, &s.CreatedAt,
		&s.ExpiresAt, &revoked); err != nil {
		return AuthSession{}, err
	}
	if revoked.Valid {
		v := revoked.Int64
		s.RevokedAt = &v
	}
	return s, nil
}

// AuthEvent mirrors one auth_events row. An empty CredentialID is the
// column's NULL; Detail "" is the model's default.
type AuthEvent struct {
	EventID      string `json:"event_id"`
	Event        string `json:"event"`
	PrincipalKey string `json:"principal_key"`
	CredentialID string `json:"credential_id"`
	Detail       string `json:"detail"`
	OccurredAt   int64  `json:"occurred_at"`
}

// AuthEventColumns is the auth_events read list.
var AuthEventColumns = []string{
	"event_id", "occurred_at", "event", "principal_key", "credential_id", "detail",
}

// ScanAuthEvent scans one auth_events row (columns in AuthEventColumns
// order).
func ScanAuthEvent(scan func(dest ...any) error) (AuthEvent, error) {
	var e AuthEvent
	var credentialID sql.NullString
	if err := scan(&e.EventID, &e.OccurredAt, &e.Event, &e.PrincipalKey,
		&credentialID, &e.Detail); err != nil {
		return AuthEvent{}, err
	}
	e.CredentialID = credentialID.String
	return e, nil
}

// CompleteLoginCommand is the success half of api_auth.login after the
// caller verified the password: one transaction that gives one attempt back
// to the peer budget, resets this account's bucket, rehashes when asked,
// revokes the presented session, and writes the new session with its
// LOGIN_OK event. Session is the row to insert (SessionID digest(token),
// CSRFHash digest(csrf), CreatedAt the login's now, ExpiresAt now + 8h);
// Session.CreatedAt is also the revoke stamp of OldTokenDigest. NewSecretHash
// "" means no rehash; OldTokenDigest "" means no presented session. Event
// carries the LOGIN_OK row; empty fields take the reference's values (event
// LOGIN_OK, credential_id the session id, occurred_at Session.CreatedAt,
// event_id a generated uuid4).
type CompleteLoginCommand struct {
	PeerBucket     string
	UserBucket     string
	OldTokenDigest string
	NewSecretHash  string
	Session        AuthSession
	Event          AuthEvent
}

// LogoutCommand is api_auth.logout: the session identified by SessionDigest
// is revoked when IsSession (a bearer logout writes its event only), and the
// LOGOUT event is appended — principal key, credential id (the session id or
// the credential id, as the reference's principal.credential_id) and At.
type LogoutCommand struct {
	SessionDigest string
	PrincipalKey  string
	CredentialID  string
	IsSession     bool
	At            int64
}

// ProvisionPrincipalCommand is provision_principal / auth_cli create-user and
// create-agent. PasswordHash "" creates an agent (is_human false); a hash
// creates a human login. Principal carries the requested key, display name
// and position; for a new row PrincipalID "" takes a generated uuid4.
//
// Principal.CreatedAt is the command's clock and is ALWAYS required, an
// idempotent re-provision included: it is a new row's created_at, and the
// PRINCIPAL_PROVISIONED event's occurred_at — which the reference writes on
// every provisioning (provision_principal adds the event after the
// existing-row checks, unconditionally). EventDetail is that event's detail
// ("Local operator provisioning").
type ProvisionPrincipalCommand struct {
	Principal    Principal
	PasswordHash string
	EventDetail  string
}

// AdminOverview is GET /api/v1/admin/overview's dict (camelCase wire).
type AdminOverview struct {
	Principals  []AdminPrincipal  `json:"principals"`
	Events      []AdminEvent      `json:"events"`
	Credentials []AdminCredential `json:"credentials"`
	Sessions    []AdminSession    `json:"sessions"`
}

// AdminPrincipal is one principals row as the overview lists it.
type AdminPrincipal struct {
	PrincipalKey string `json:"principalKey"`
	DisplayName  string `json:"displayName"`
	PositionID   string `json:"positionId"`
	IsHuman      bool   `json:"isHuman"`
	Status       string `json:"status"`
}

// AdminEvent is one auth_events row as the overview lists it.
type AdminEvent struct {
	EventID      string `json:"eventId"`
	Timestamp    int64  `json:"timestamp"`
	Event        string `json:"event"`
	PrincipalKey string `json:"principalKey"`
	Detail       string `json:"detail"`
}

// AdminCredential is one api_credentials row as the overview lists it.
type AdminCredential struct {
	CredentialID string `json:"credentialId"`
	PrincipalID  string `json:"principalId"`
	Prefix       string `json:"prefix"`
	ExpiresAt    int64  `json:"expiresAt"`
	RevokedAt    *int64 `json:"revokedAt"`
	LastUsedAt   *int64 `json:"lastUsedAt"`
}

// AdminSession is one live auth_sessions row as the overview lists it.
type AdminSession struct {
	SessionID   string `json:"sessionId"`
	PrincipalID string `json:"principalId"`
	ExpiresAt   int64  `json:"expiresAt"`
}

// ---------------------------------------------------------------------------
// Monolith workspace (core/monolith.py)
// ---------------------------------------------------------------------------

// SaveWorkspaceCommand is execute_command's guarded write: the compare-and-
// set UPDATE over the expected revision. Payload and Receipts are the
// workspace state and the idempotency receipts as the caller encoded them
// (the reference's json.dumps forms); the store writes them verbatim.
type SaveWorkspaceCommand struct {
	ExpectedRevision int64
	Payload          []byte
	Receipts         []byte
}

// ---------------------------------------------------------------------------
// Reference data (core/ledger.py)
// ---------------------------------------------------------------------------

// TaxCode mirrors one tax_codes row. The exact decimal strings (rate,
// recoverable_pct) cross as stored. UpsertTaxCode uppercases tax_code and
// fills an empty Description, TaxMechanism, Rate, RecoverablePct,
// StatutoryReturnBox or TaxAccountCode the way upsert_tax_code's or-chains
// do: from the existing row, then from the model defaults. is_active is not
// carried: the reference only ever writes its default (true) and nothing
// reads it.
type TaxCode struct {
	TaxCodeID          string  `json:"tax_code_id"`
	EntityCode         string  `json:"entity_code"`
	Jurisdiction       string  `json:"jurisdiction"`
	TaxCode            string  `json:"tax_code"`
	Description        string  `json:"description"`
	TaxMechanism       string  `json:"tax_mechanism"`
	Rate               string  `json:"rate"`
	RecoverablePct     string  `json:"recoverable_pct"`
	StatutoryReturnBox string  `json:"statutory_return_box"`
	TaxAccountCode     *string `json:"tax_account_code"`
}

// TaxCodeColumns is the tax_codes read list (is_active is not read).
var TaxCodeColumns = []string{
	"tax_code_id", "entity_code", "jurisdiction", "tax_code", "description",
	"tax_mechanism", "rate", "recoverable_pct", "statutory_return_box",
	"tax_account_code",
}

// ScanTaxCode scans one tax_codes row (columns in TaxCodeColumns order).
func ScanTaxCode(scan func(dest ...any) error) (TaxCode, error) {
	var t TaxCode
	var taxAccount sql.NullString
	if err := scan(&t.TaxCodeID, &t.EntityCode, &t.Jurisdiction, &t.TaxCode,
		&t.Description, &t.TaxMechanism, &t.Rate, &t.RecoverablePct,
		&t.StatutoryReturnBox, &taxAccount); err != nil {
		return TaxCode{}, err
	}
	if taxAccount.Valid {
		t.TaxAccountCode = &taxAccount.String
	}
	return t, nil
}

// TaxCodeRow is upsert_tax_code's model after its or-chains: the row the
// adapters write for an incoming code. existing is nil for a new row.
// Jurisdiction is fixed at creation (the reference sets it only when it
// creates the model); tax_code is stripped and uppercased.
func TaxCodeRow(existing *TaxCode, entityCode string, incoming TaxCode) TaxCode {
	code := strings.ToUpper(strings.TrimSpace(incoming.TaxCode))
	var prior TaxCode
	if existing != nil {
		prior = *existing
	}
	or := func(values ...string) string {
		for _, v := range values {
			if v != "" {
				return v
			}
		}
		return ""
	}
	row := incoming
	row.EntityCode = entityCode
	row.TaxCode = code
	row.TaxCodeID = entityCode + ":" + code
	if existing != nil {
		row.Jurisdiction = prior.Jurisdiction
	}
	row.Description = or(incoming.Description, prior.Description, code)
	row.TaxMechanism = or(incoming.TaxMechanism, prior.TaxMechanism, "VAT_GST_CREDIT")
	row.Rate = or(incoming.Rate, prior.Rate, "0.000000")
	row.RecoverablePct = or(incoming.RecoverablePct, prior.RecoverablePct, "1.0000")
	row.StatutoryReturnBox = or(incoming.StatutoryReturnBox, prior.StatutoryReturnBox)
	if incoming.TaxAccountCode != nil && *incoming.TaxAccountCode != "" {
		account := *incoming.TaxAccountCode
		row.TaxAccountCode = &account
	} else {
		row.TaxAccountCode = prior.TaxAccountCode
	}
	return row
}

// ---------------------------------------------------------------------------
// Legacy logs (repository.save_personal_split / save_custom_aje)
// ---------------------------------------------------------------------------

// PersonalSplit is one personal_splits_log row in get_personal_splits' dict
// shape (repository.py): the ten keys in the reference's order. Save and
// list take and return it as JSON so a caller can embed the bytes verbatim.
type PersonalSplit struct {
	JournalID            string `json:"journal_id"`
	EntityCode           string `json:"entity_code"`
	Description          string `json:"description"`
	GrossAmount          string `json:"gross_amount"`
	BusinessUsePct       string `json:"business_use_pct"`
	BusinessExpenseDebit string `json:"business_expense_debit"`
	RecoverableTaxDebit  string `json:"recoverable_tax_debit"`
	PersonalAmount       string `json:"personal_amount"`
	EvidenceURI          string `json:"evidence_uri"`
	CreatedBy            string `json:"created_by"`
}

// CustomAJE is one custom_aje_log row in get_custom_ajes' dict shape: the
// eight stored keys in the reference's order. created_at is the ISO string
// the reference stored verbatim (VARCHAR(64)).
type CustomAJE struct {
	AJEID             string `json:"aje_id"`
	EntityCode        string `json:"entity_code"`
	DebitAccountCode  string `json:"debit_account_code"`
	CreditAccountCode string `json:"credit_account_code"`
	Amount            string `json:"amount"`
	StatementRef      string `json:"statement_ref"`
	Memo              string `json:"memo"`
	CreatedAt         string `json:"created_at"`
}

// DecodePersonalSplit reads save_personal_split's argument: every key the
// reference reads with split[key] must be present and a string (its KeyError
// is this error). Other keys are ignored.
func DecodePersonalSplit(split []byte) (PersonalSplit, error) {
	obj, err := decodeObject(split, "personal split")
	if err != nil {
		return PersonalSplit{}, err
	}
	var s PersonalSplit
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"journal_id", &s.JournalID}, {"entity_code", &s.EntityCode},
		{"description", &s.Description}, {"gross_amount", &s.GrossAmount},
		{"business_use_pct", &s.BusinessUsePct}, {"business_expense_debit", &s.BusinessExpenseDebit},
		{"recoverable_tax_debit", &s.RecoverableTaxDebit}, {"personal_amount", &s.PersonalAmount},
		{"evidence_uri", &s.EvidenceURI}, {"created_by", &s.CreatedBy},
	} {
		if err := obj.req(f.key, f.dst); err != nil {
			return PersonalSplit{}, err
		}
	}
	return s, nil
}

// DecodeCustomAJE reads save_custom_aje's argument. The seven stored keys
// must be present; created_at is optional (the reference falls back to now —
// the caller's at). Other keys (created_by, maker_principal_key,
// owner_position, which may be null) are ignored: the table has no column
// for them.
func DecodeCustomAJE(aje []byte, at string) (CustomAJE, error) {
	obj, err := decodeObject(aje, "custom AJE")
	if err != nil {
		return CustomAJE{}, err
	}
	var a CustomAJE
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"aje_id", &a.AJEID}, {"entity_code", &a.EntityCode},
		{"debit_account_code", &a.DebitAccountCode}, {"credit_account_code", &a.CreditAccountCode},
		{"amount", &a.Amount}, {"statement_ref", &a.StatementRef}, {"memo", &a.Memo},
	} {
		if err := obj.req(f.key, f.dst); err != nil {
			return CustomAJE{}, err
		}
	}
	a.CreatedAt = at
	if raw, present := obj["created_at"]; present && string(raw) != "null" && len(raw) > 0 {
		if err := obj.req("created_at", &a.CreatedAt); err != nil {
			return CustomAJE{}, err
		}
		if a.CreatedAt == "" {
			a.CreatedAt = at
		}
	}
	return a, nil
}

// jsonObject is a decoded JSON object; req is the reference's dict[key].
type jsonObject map[string]json.RawMessage

func decodeObject(raw []byte, what string) (jsonObject, error) {
	var obj jsonObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("store: %s: not a JSON object", what)
	}
	return obj, nil
}

// req stores dict[key] into dst: the key must be present and hold a string.
func (o jsonObject) req(key string, dst *string) error {
	raw, present := o[key]
	if !present {
		return fmt.Errorf("store: JSON object is missing the %q key", key)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("store: JSON field %q: %w", key, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Legacy ingress proposals (BL-28)
// ---------------------------------------------------------------------------

// ProposeAJECommand is POST /api/v1/reporting/aje as ONE transaction
// (BL-28): a receipt insert-if-absent on ReceiptKey decides replay; the
// first execution inserts the journal (Entry, through the save path), the
// custom_aje_log row (LogRow, the AJE record's JSON), the optional event and
// the receipt (command_id = the key's payload hash, outcome = Outcome). The
// caller supplies everything fully built.
type ProposeAJECommand struct {
	ReceiptKey ReceiptKey
	// Entry is the proposal's journal dict (a new voucher, no revision key).
	Entry  voucher.Snapshot
	LogRow []byte
	Event  *OutboxEvent
	// Outcome is the endpoint's result dict as JSON — what a replay returns.
	Outcome []byte
	At      string
}

// ProposePersonalSplitCommand is POST /api/v1/webhooks/personal-expense-split
// under the same one-transaction contract; LogRow is the split entry's JSON
// (personal_splits_log).
type ProposePersonalSplitCommand struct {
	ReceiptKey ReceiptKey
	Entry      voucher.Snapshot
	LogRow     []byte
	Event      *OutboxEvent
	Outcome    []byte
	At         string
}

// ProposeResult is the committed proposal. On a replay only Outcome is set
// (the first stored outcome, unchanged) and JournalID is "".
type ProposeResult struct {
	// Outcome is the stored outcome JSON (the endpoint's result dict).
	Outcome   []byte
	JournalID string
	Replayed  bool
}
