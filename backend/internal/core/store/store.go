// Package store is the single storage seam for the accounting backend
// (REQ-0035 design.md §store): one Store interface with exactly two adapters
// — sqlite (WAL, TEXT money, BEGIN IMMEDIATE, file backup) and pgx
// (PostgreSQL, entity row locks, SET LOCAL tenant hook). Only store adapters
// own transactions: every command below opens and holds its one transaction
// here and nowhere else (design rule 5, ADR-0001 D1 single write path).
//
// # Interface shaping (design.md deferred this to P2)
//
// design.md's sketch named PostVoucher, ReverseVoucher, Review, ClaimDocument,
// VoucherView, LedgerView, Receipt and an embedded chain store. P1 shaped the
// pure rules first, and the final interface follows the pure split:
//
//   - Reversal and review are not store commands. A reversal is a voucher
//     draft linked to its original (reversal_of_journal_id); posting it seals
//     it and marks the original REVERSED in the same transaction (BL-03), so
//     PostVoucher carries both. Review decisions are position policy (P4,
//     mcproles) that lands as SaveJournal state transitions; the guards' pure
//     logic is posting.PlanSave and the store enforces it with conditional
//     writes.
//   - The posting sequence is posting.Plan over store-assembled Input; the
//     store's PostVoucher is the transaction that loads the inputs, runs the
//     plan and applies it under the reference's serialization discipline.
//   - VoucherView and LedgerView from the sketch became the raw feeds
//     Journal/Journals/LedgerLines: the view assemblies are pure P1
//     projections (reporting.ProjectAccountLedger, ledger.AccountLedger) that
//     consume exactly these rows; a store-side view would duplicate pure
//     logic behind I/O. Journal itself returns the voucher.Snapshot wire form,
//     which is the voucher view the frozen reference serves.
//   - VerifyChain is the store's read over the journal_entries chain fields;
//     positions.VerifyHashChain stays the pure rule (design.md's chain.ChainStore
//     is realized by it — the chain's bytes live in journal_entries columns and
//     Append is part of the PostVoucher transaction).
//
// # Accounting discipline carried here
//
//   - Money is TEXT/VARCHAR on BOTH databases (the effective schema of
//     backend/app/core/db.py): money strings cross the store byte-identical
//     and are parsed only at the domain boundary (money.Parse). No float64
//     ever touches a money value.
//   - Posted entries are immutable: the only write that touches a finalized
//     row is the status-only POSTED→REVERSED transition (SaveJournal) and the
//     posting engine's seal (PostVoucher). Corrections are reversals.
//   - Commands serialize per entity: SQLite opens every write transaction
//     with BEGIN IMMEDIATE before any read (the reference's discipline); the
//     pgx adapter takes SELECT ... FOR UPDATE on the entity row first, so the
//     chain head read and the seal commit are serialized (BL-25).
//   - The audit trail and chain are append-only: nothing in this interface
//     updates or deletes a posted row, an audit log row or a chain field.
//
// # BL-05 interpretation (duplicate economic-event detection)
//
// The audit finding requires "atomic document claims plus duplicate
// economic-event detection; file hashes alone are insufficient". This package
// implements DETECTION, not a new blocking rule: ClaimDocument's result
// carries DuplicateOf — the entity's other documents with the same normalized
// counterparty (case- and whitespace-insensitive name), the same amount
// (exact decimal equality) and the same doc_date but a DIFFERENT sha256. They
// are candidates for a human to review as one economic event uploaded twice.
// The exact-byte claim stays the hard atomic guarantee: one document_sources
// row per (entity, sha256), one canonical document per source identity, and
// ClaimDocumentForVoucher is require_unused + insert-draft + link-source in
// one transaction, so two concurrent conversions of one NEW document produce
// exactly one voucher and one link (the BL-05 reproduction refused).
//
// # BL-28 receipts (idempotency)
//
// ReceiptKey = principal + entity + payload hash (the canonical JSON of the
// command payload; hashing is the caller's). PutReceipt is insert-if-absent
// and returns the stored receipt either way, so a timed-out command resolves
// by querying with the same key — never by posting twice (engineering
// workflow §3). The frozen Python schema has NO receipts table: the
// command_receipts table is NEW behaviour, carried by goose migration 0007
// (migrations/**). Both adapters implement the methods against that table;
// the ErrReceiptsTableMissing sentinel stays as the fail-closed answer of a
// database that predates 0007 and was never migrated (the shared suite
// exercises the real table).
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
)

// Store is the whole persistence surface of the accounting backend. Adapters
// own transaction boundaries and the per-dialect disciplines; callers see
// commands and wire forms only.
type Store interface {
	// Lifecycle. Migrate applies the embedded goose set on a fresh database
	// and adopts an existing Python-created ledger exactly as
	// backend/migrations/README.md documents (shape detection + version
	// stamping). It must run before any other method.
	Migrate(ctx context.Context) error
	Close() error

	// Reference reads the posting and conversion flows assemble their pure
	// inputs from. Missing rows are ErrNotFound-carrying *Error values.
	Entity(ctx context.Context, entityCode string) (Entity, error)
	Chart(ctx context.Context, entityCode string, includeInactive bool) ([]ledger.Account, error)
	Periods(ctx context.Context, entityCode string) ([]ledger.Period, error)

	// Journal commands — one transaction each.
	SaveJournal(ctx context.Context, cmd SaveJournalCommand) (SaveJournalResult, error)
	PostVoucher(ctx context.Context, cmd PostVoucherCommand) (PostResult, error)

	// Journal queries — the raw feeds the pure projections assemble views
	// from. Journal returns the voucher.Snapshot wire form (the reference's
	// journal_to_dict), Journals orders by created_at DESC, LedgerLines
	// mirrors ledger.get_lines (accounting_date, then line_number).
	Journal(ctx context.Context, journalID string) (voucher.Snapshot, error)
	Journals(ctx context.Context, q JournalsQuery) ([]voucher.Snapshot, error)
	LedgerLines(ctx context.Context, q LedgerLinesQuery) ([]voucher.LedgerLine, error)

	// Evidence — atomic claim + duplicate economic-event detection (BL-05).
	ClaimDocument(ctx context.Context, cmd ClaimDocumentCommand) (ClaimResult, error)
	ClaimDocumentForVoucher(ctx context.Context, cmd ClaimDocumentForVoucherCommand) (ConversionResult, error)
	// ClaimDocumentForProposal is the MCP propose path's store half (P4):
	// require_unused + insert-draft + link-source in ONE transaction for a
	// fully-validated proposal draft. The draft carries its proposal_json
	// (whose document_sha256 is the source-provenance bind) and its
	// evidence record; the store refuses an exact source that already has
	// a journal (DOCUMENT_ALREADY_USED) and marks the canonical document
	// POSTED when one exists.
	ClaimDocumentForProposal(ctx context.Context, cmd ClaimDocumentForProposalCommand) (ConversionResult, error)
	Documents(ctx context.Context, q DocumentsQuery) ([]Document, error)
	Document(ctx context.Context, documentID string) (Document, error)
	VoidDocument(ctx context.Context, cmd VoidDocumentCommand) (Document, error)

	// Idempotency receipts (BL-28). PutReceipt is insert-if-absent and
	// returns the stored receipt either way, with existed reporting whether
	// the key was already present.
	PutReceipt(ctx context.Context, cmd PutReceiptCommand) (Receipt, bool, error)
	Receipt(ctx context.Context, key ReceiptKey) (Receipt, error)

	// Audit — append-only tool-call trail (mcp_audit_logs).
	AppendAudit(ctx context.Context, rec AuditRecord) error
	AuditLogs(ctx context.Context, q AuditQuery) ([]AuditRecord, error)

	// Exceptions — the human queue the MCP tools file (exceptions_log; the
	// reference's repo.save_exception/get_exceptions/resolve_exception).
	// ResolveException returns found=false for an unknown ID (the
	// reference's resolve_exception bool) and never reopens a resolved one.
	RaiseException(ctx context.Context, cmd RaiseExceptionCommand) (Exception, error)
	ListExceptions(ctx context.Context, q ExceptionsQuery) ([]Exception, error)
	ResolveException(ctx context.Context, cmd ResolveExceptionCommand) (Exception, bool, error)
	// ProposeExceptionResolution records an agent's proposed resolution of
	// an OPEN exception; found is false for a missing or closed exception
	// (REQ-0035 review P2-22). ExceptionProposals lists an entity's
	// proposals, every entity's for an empty code.
	ProposeExceptionResolution(ctx context.Context, cmd ProposeExceptionResolutionCommand) (ExceptionProposal, bool, error)
	ExceptionProposals(ctx context.Context, entityCode string) ([]ExceptionProposal, error)

	// TrialBalance reads the legacy trial_balance_accounts rows the frozen
	// MCP surface serves (list_accounts derives its account dicts from
	// them; get_account_ledger takes an account's seeded opening; the
	// create_voucher COA check validates against them). Money crosses as
	// the stored strings.
	TrialBalance(ctx context.Context, entityCode string) ([]TrialBalanceRow, error)

	// Auth surface — read-only rows for the credential wall (P4). The store
	// resolves a token's row by its sha256 and returns principal rows as
	// stored: expiry, revocation, status and the human-refusal are POLICY
	// and live in internal/mcproles, never in SQL. TouchApiCredential
	// records last_used_at after the policy accepts (the reference's
	// resolve_api_key commit); a policy refusal must not touch the row.
	ResolveApiCredential(ctx context.Context, token string) (ApiCredential, error)
	TouchApiCredential(ctx context.Context, credentialID string, at string) error
	PrincipalByPrincipalID(ctx context.Context, principalID string) (Principal, error)

	// Chain — verification over the journal_entries chain fields via the
	// pure positions.VerifyHashChain rule.
	VerifyChain(ctx context.Context, entityCode string) (positions.ChainReport, error)

	// Backup — consistent DB-and-evidence backup and restoration
	// verification (BL-23). The sqlite adapter implements the full round
	// trip; the pgx adapter reports ErrBackupUnsupported (the reference has
	// no PostgreSQL backup either — operators snapshot with pg_dump).
	Backup(ctx context.Context, targetDir string) (BackupReport, error)
	Restore(ctx context.Context, backup BackupRef, target RestoreTarget) (RestoreReport, error)

	// P5 — the REST/SSE and orchestrator surface. Every command below is ONE
	// transaction; timestamps are arguments (unix seconds for the auth
	// tables, ISO strings elsewhere — the store has no clock). Value types
	// are in p5.go. Methods that write a NOT NULL created_at column take an
	// `at string`: the brief's signatures had no clock for those columns.

	// Auth (core/auth.py, api_auth.py, auth_cli.py). The lookups return rows
	// as stored; password verification, the ACTIVE/is_human checks, session
	// expiry and CSRF are policy (internal/core/auth, internal/api), never a
	// WHERE clause.
	//
	// ReserveLoginBudget is login's budget reservation over its two buckets
	// (peer, user): insert-if-absent, then per bucket the conditional
	// UPDATE of api_auth.login. ErrLoginThrottled (kind LOGIN_THROTTLED)
	// when an UPDATE touches 0 rows, rolling the whole reservation back.
	ReserveLoginBudget(ctx context.Context, buckets [2]string, now int64) error
	PrincipalByKey(ctx context.Context, principalKey string) (Principal, error)
	PrincipalSecret(ctx context.Context, principalID string) (string, error) // kind PRINCIPAL_SECRET_NOT_FOUND when absent
	// RecordLoginFailure is login's failure path: the lock escalation once a
	// bucket carries five failures (locked_until = now + min(900, 30 *
	// 2**min(failures-5, 5))), then the LOGIN_FAIL event for username.
	RecordLoginFailure(ctx context.Context, buckets [2]string, username string, now int64) error
	// CompleteLogin is login's success path (CompleteLoginCommand).
	CompleteLogin(ctx context.Context, cmd CompleteLoginCommand) (AuthSession, error)
	SessionByDigest(ctx context.Context, sessionDigest string) (AuthSession, error) // kind SESSION_NOT_FOUND
	Logout(ctx context.Context, cmd LogoutCommand) error
	// AppendAuthEvent writes one auth_events row; an empty EventID takes the
	// model's default uuid4, OccurredAt must be set.
	AppendAuthEvent(ctx context.Context, ev AuthEvent) error
	AdminOverview(ctx context.Context, now int64) (AdminOverview, error)
	// ProvisionPrincipal returns the principal_id; it refuses a position or
	// kind change and a second password on an existing identity (kind
	// PROVISION_CONFLICT).
	ProvisionPrincipal(ctx context.Context, cmd ProvisionPrincipalCommand) (string, error)
	InsertCredential(ctx context.Context, cred ApiCredential, ev AuthEvent) error
	RevokeCredential(ctx context.Context, credentialID string, ev AuthEvent) error // kind CREDENTIAL_NOT_FOUND
	SetPrincipalStatus(ctx context.Context, principalID, status string) error
	ResetPrincipalSecret(ctx context.Context, principalID, newHash string) error
	TerminateSessions(ctx context.Context, principalID string, now int64) error
	// ResetPassword is reset-password's three writes in one transaction
	// (REQ-0035 review P2-28).
	ResetPassword(ctx context.Context, cmd ResetPasswordCommand) error
	SeedPrincipals(ctx context.Context, rows []Principal) error // insert-if-absent by principal_key
	Principals(ctx context.Context) ([]Principal, error)        // ORDER BY principal_key

	// Monolith workspace (core/monolith.py): the single "monolith" row.
	EnsureWorkspace(ctx context.Context, initialPayload []byte) (payload []byte, revision int64, err error) // insert-if-absent, returns the stored row
	LoadWorkspace(ctx context.Context) (payload, receipts []byte, revision int64, err error)
	SaveWorkspace(ctx context.Context, cmd SaveWorkspaceCommand) (ok bool, err error) // CAS UPDATE … WHERE revision = ExpectedRevision; ok=false when stale

	// Entities / reporting status.
	Entities(ctx context.Context) ([]Entity, error) // ORDER BY entity_code
	// SetReportingStatus is set_reporting_status plus, when ev is non-nil,
	// its outbox event, in one transaction (ev.CreatedAt must be set).
	SetReportingStatus(ctx context.Context, entityCode, status string, ev *OutboxEvent) error

	// Reference data (core/ledger.py). `at` stamps the row's created_at when
	// a row is created.
	// UpsertAccount refuses to change the type, normal balance or control
	// flag of an account with posted lines, and writes audit (when not nil)
	// in the same transaction with the before and after rows as its params.
	UpsertAccount(ctx context.Context, entityCode string, payload ledger.AccountPayload, at string, audit *AuditRecord) (ledger.Account, error)
	ListTaxCodes(ctx context.Context, entityCode string) ([]TaxCode, error)
	UpsertTaxCode(ctx context.Context, entityCode string, code TaxCode, at string) error
	ListCounterparties(ctx context.Context, entityCode, counterpartyType string) ([]ledger.Counterparty, error)
	InsertCounterparty(ctx context.Context, c ledger.Counterparty, at string) error
	EnsurePeriod(ctx context.Context, entityCode, periodCode, at string) (ledger.Period, error)
	// InsertEntities is init_seed_data_if_needed: entities plus their legacy
	// trial-balance rows, only when no entity row exists (otherwise a no-op).
	InsertEntities(ctx context.Context, entities []Entity, trialBalance map[string][]TrialBalanceRow, at string) error

	// Legacy logs (repository.save_personal_split / save_custom_aje and
	// their getters). Rows cross as JSON in the reference's dict shapes
	// (PersonalSplit, CustomAJE); `at` is the row's created_at (the AJE
	// record's own created_at wins when it carries one).
	SavePersonalSplit(ctx context.Context, split []byte, at string) error
	PersonalSplits(ctx context.Context, entityCode string) ([][]byte, error)
	SaveCustomAJE(ctx context.Context, aje []byte, at string) error
	CustomAJEs(ctx context.Context, entityCode string) ([][]byte, error)

	// Legacy ingress proposals (BL-28) — ONE transaction each: a receipt
	// insert-if-absent on the command's ReceiptKey decides replay (the first
	// stored Outcome comes back with Replayed=true and nothing else is
	// written); the first execution inserts the journal, the log row, the
	// optional event and the receipt together.
	ProposeAJE(ctx context.Context, cmd ProposeAJECommand) (ProposeResult, error)
	ProposePersonalSplit(ctx context.Context, cmd ProposePersonalSplitCommand) (ProposeResult, error)

	// Outbox (BL-26/BL-24). Events are enlisted inside the command
	// transaction (SaveJournalCommand.Events, PostVoucherCommand.Events and
	// PostedEventBy); a command never creates delivery rows itself — only
	// the orchestrator's EnsureDeliveries does, and its dispatcher works
	// them through ClaimDueDeliveries and RecordDelivery.
	EnsureDeliveries(ctx context.Context, targets []DeliveryTarget) (int, error)                                                  // insert-if-absent delivery rows for every event matching a target's event_type; returns rows created
	ClaimDueDeliveries(ctx context.Context, now string, leaseSeconds int, limit int) ([]Delivery, error)                          // one tx: due (next_attempt_at <= now, status PENDING) rows leased by moving next_attempt_at = now+lease
	RecordDelivery(ctx context.Context, deliveryID, lease string, ok bool, errText string, at string, nextAttemptAt string) error // fenced by the claim's lease (review P2-16); updates the delivery (DISPATCHED, or PENDING with attempts+1 / FAILED when attempts exhausted) and recomputes the event status per §3.4
	RecentOutboxEvents(ctx context.Context, limit int) ([]OutboxEventRow, error)                                                  // newest first

	// SeedMigrationJournal inserts a POSTED migration voucher and its ledger
	// lines together, without sealing a chain block (the Python reference's
	// migrate_entity_core writes these directly at startup). Used only by the
	// composition bootstrap; ordinary commands use SaveJournal/PostVoucher.
	SeedMigrationJournal(ctx context.Context, entry voucher.Snapshot, at string) error
}

// ErrBackupUnsupported reports an adapter without a store-side backup
// mechanism (PostgreSQL: pg_dump is the operator's tool).
var ErrBackupUnsupported = errors.New("store: backup not supported by this adapter")

// ErrReceiptsTableMissing reports that the command_receipts table does not
// exist — a database predating migration 0007 that was never migrated to it
// (the BL-28 receipts table is new behaviour; see the package doc).
var ErrReceiptsTableMissing = errors.New("store: command_receipts table missing (needs a goose migration)")

// Error is a classified store refusal. Kind mirrors the frozen reference's
// message prefixes (VOUCHER_REVISION_CONFLICT, DOCUMENT_ALREADY_USED, ...)
// and the pure packages' refusal kinds; fixtures pin kinds, not messages.
type Error struct {
	Kind    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == e.Kind {
		return e.Kind
	}
	if len(e.Message) >= len(e.Kind)+2 && e.Message[:len(e.Kind)] == e.Kind && e.Message[len(e.Kind):len(e.Kind)+2] == ": " {
		return e.Message
	}
	return e.Kind + ": " + e.Message
}

// Store refusal kinds not owned by a pure package.
const (
	KindEntityNotFound          = "ENTITY_NOT_FOUND"
	KindVoucherNotFound         = "VOUCHER_NOT_FOUND"
	KindDocumentNotFound        = "DOCUMENT_NOT_FOUND"
	KindDocumentAlreadyUsed     = "DOCUMENT_ALREADY_USED"
	KindDocumentLinked          = "DOCUMENT_LINKED"
	KindDocumentHashRequired    = "DOCUMENT_HASH_REQUIRED"
	KindDocumentHashMismatch    = "DOCUMENT_HASH_MISMATCH"
	KindDocumentHistoryConflict = "DOCUMENT_HISTORY_CONFLICT"
	KindAttachmentNotFound      = "ATTACHMENT_NOT_FOUND"
	KindVoucherCreateConflict   = "VOUCHER_CREATE_CONFLICT"
	KindCOAMissingAccount       = "COA_MISSING_ACCOUNT"
	KindAccountsRequired        = "ACCOUNTS_REQUIRED"
	KindAmountRequired          = "AMOUNT_REQUIRED"
	KindReasonRequired          = "REASON_REQUIRED"
	// KindUnbalancedEntry is the store's posting-gate enforcement of the
	// §3 invariant "every posted entry balances". The frozen reference
	// balanced at draft creation only; the store is the last gate before
	// the chain and refuses what slipped through.
	KindUnbalancedEntry = "UNBALANCED_ENTRY"
)

// NotFound builds the miss error of a single-row lookup.
func NotFound(kind, what string) *Error {
	return &Error{Kind: kind, Message: what + " not found."}
}

// KindOf returns the classified kind of err ("" when unclassified). Kinds
// surface on three shapes: the store's *Error, the posting/voucher packages'
// *voucher.PostingError and the ledger package's sentinel-wrapped
// LedgerError ("kind: message") — the frozen reference raised all of them as
// prefixed message strings, and fixtures pin the kind.
func KindOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	var pe *voucher.PostingError
	if errors.As(err, &pe) {
		return pe.Kind
	}
	if err == nil {
		return ""
	}
	// Ledger kinds wrap a lowercase sentinel with fmt.Errorf("%w: msg") and
	// the message itself opens with the reference's UPPER_SNAKE prefix
	// ("period_locked: PERIOD_LOCKED: 期間 ..."), so scan the leading
	// segments for the upper-snake kind.
	text := err.Error()
	for i := 0; i < 2; i++ {
		j := strings.Index(text, ": ")
		if j < 0 {
			break
		}
		head := text[:j]
		if head != "" && strings.ToUpper(head) == head && !strings.Contains(head, " ") &&
			!strings.Contains(head, "\n") {
			return head
		}
		text = text[j+2:]
	}
	return ""
}

// ---------------------------------------------------------------------------
// Tenant scope (the RLS hook)
// ---------------------------------------------------------------------------

// tenantKey carries the row-level-security scope through a context. The
// reference has no RLS policies yet (ADR-0002 is forward-looking); the pgx
// adapter preserves the mechanism by issuing SET LOCAL app.tenant_id at
// transaction start when a scope is present. The sqlite adapter ignores it.
type tenantKey struct{}

// WithTenant returns a context scoped to one tenant for the pgx adapter's
// SET LOCAL app.tenant_id hook.
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, tenantKey{}, tenantID)
}

// TenantFromContext returns the scoped tenant ID, "" when unscoped.
func TenantFromContext(ctx context.Context) string {
	v, _ := ctx.Value(tenantKey{}).(string)
	return v
}

// ---------------------------------------------------------------------------
// Values
// ---------------------------------------------------------------------------

// Entity mirrors one entities row as the flows read it.
type Entity struct {
	EntityCode         string `json:"entity_code"`
	LegalName          string `json:"legal_name"`
	EntityStructure    string `json:"entity_structure"`
	Jurisdiction       string `json:"jurisdiction"`
	Currency           string `json:"currency"`
	AccountingStandard string `json:"accounting_standard"`
	TaxID              string `json:"tax_id"`
	ReportingStatus    string `json:"reporting_status"`
}

// SaveJournalCommand carries the journal dict wire form (the reference's
// save_journal entry argument). The store loads the persisted row, runs
// posting.PlanSave and applies the plan with conditional writes.
type SaveJournalCommand struct {
	// Entry is the submitted journal dict. A caller holding a loaded
	// voucher passes it back with its revision; the store never infers one.
	Entry voucher.Snapshot
	// At is the caller's clock for the row's created_at on an insert whose
	// dict carries no created_at (the reference's model default evaluates
	// datetime.now; the store takes time as an argument). ISO 8601.
	At string
	// Events are enlisted in the durable outbox (BL-26) inside this
	// command's transaction: written with the journal, rolled back with it.
	// An event with an empty CreatedAt takes At.
	Events []OutboxEvent
	// Receipt, when set, makes this save idempotent (BL-28): the
	// principal/entity/payload receipt is inserted in the same transaction.
	// A present receipt replays its stored outcome and writes nothing.
	Receipt *SaveReceipt
	// Audit, when set, is the mcp_audit_logs row of the tool call this save
	// serves, inserted in the same transaction: the write and its audit row
	// commit or roll back together (C07, REQ-0035 review P1-8).
	Audit *AuditRecord
}

// SaveReceipt is the idempotency receipt a SaveJournal transaction carries
// (BL-28). Outcome is the compact JSON the caller receives on replay; the
// caller constructs it before the save so receipt and journal commit
// together.
type SaveReceipt struct {
	Key     ReceiptKey
	Outcome []byte
}

// SaveJournalResult reports the row's revision after the commit, so the
// caller updates its dict only after success (the reference's contract).
type SaveJournalResult struct {
	// Inserted is true when the entry created a new row (revision 0).
	Inserted bool
	// Revision is the row's revision after the write.
	Revision int64
	// Replayed is true when a matching receipt already existed; Outcome is
	// the first execution's stored outcome and no journal was written.
	Replayed bool
	Outcome  []byte
}

// PostVoucherCommand is the whole posting transaction's input: the voucher to
// seal, the reviewer's submitted snapshot and the approval. The store loads
// everything else (persisted row, chart, periods, original, chain) inside the
// transaction.
type PostVoucherCommand struct {
	// JournalID is the voucher to post.
	JournalID string
	// Submitted is the reviewer's snapshot of the voucher (the posting
	// snapshot guard diffs it against the persisted row).
	Submitted voucher.Snapshot
	// Approver is the human principal the seal records. Posting never
	// approves; the maker-checker and authority rules run upstream.
	Approver posting.Approver
	// PostedAt is the seal timestamp, supplied as an argument (the domain
	// has no clock). ISO 8601.
	PostedAt string
	// Events are enlisted in the durable outbox (BL-26) inside the posting
	// transaction: an event with an empty CreatedAt takes PostedAt.
	Events []OutboxEvent
	// PostedEventBy non-empty makes the adapter write the reference's
	// journal.posted event after the seal (aggregate_id = the journal id,
	// payload posted_by / entry_hash / block_index /
	// trial_balance_columns from the seal); the value is posted_by (the
	// reviewer's agent name). "" writes none.
	PostedEventBy string
}

// PostResult mirrors post_voucher's return dict plus the sealed wire form so
// the caller updates its state only from committed facts.
type PostResult struct {
	EntryHash     string `json:"entry_hash"`
	PrevEntryHash string `json:"prev_entry_hash"`
	BlockIndex    int64  `json:"block_index"`
	Columns       string `json:"columns"`
	LinesWritten  int    `json:"lines_written"`
	// Voucher is the sealed journal dict as committed.
	Voucher voucher.Snapshot `json:"voucher"`
}

// JournalsQuery filters get_journals. Empty strings mean "no filter".
type JournalsQuery struct {
	EntityCode string
	Status     string
}

// LedgerLinesQuery filters ledger.get_lines. Empty strings mean "no filter";
// Limit 0 means unlimited.
type LedgerLinesQuery struct {
	EntityCode     string
	AccountCode    string
	PeriodCode     string
	CounterpartyID string
	Limit          int
}

// ---------------------------------------------------------------------------
// Documents (BL-05)
// ---------------------------------------------------------------------------

// Document mirrors one documents row (the reference's _document_dict).
type Document struct {
	DocumentID       string  `json:"document_id"`
	EntityCode       string  `json:"entity_code"`
	DocType          string  `json:"doc_type"`
	DocDate          string  `json:"doc_date"`
	CounterpartyID   *string `json:"counterparty_id"`
	CounterpartyName string  `json:"counterparty_name"`
	Amount           string  `json:"amount"`
	Currency         string  `json:"currency"`
	Status           string  `json:"status"`
	JournalID        *string `json:"journal_id"`
	Filename         string  `json:"filename"`
	StoredName       string  `json:"stored_name"`
	Mime             string  `json:"mime"`
	Size             int64   `json:"size"`
	SHA256           string  `json:"sha256"`
	UploadedBy       string  `json:"uploaded_by"`
	Note             string  `json:"note"`
	CreatedAt        string  `json:"created_at"`
	PostedAt         *string `json:"posted_at"`
}

// DocumentsQuery filters get_documents. Empty strings mean "no filter".
type DocumentsQuery struct {
	EntityCode string
	Status     string
}

// ClaimDocumentCommand is document_sources.capture's input: the document
// record and the exact bytes behind record.SHA256. The evidence file for the
// record must already sit in the adapter's evidence directory (the reference's
// save_attachment writes it before capture); the store verifies it.
type ClaimDocumentCommand struct {
	Record Document
	// Content is the exact uploaded bytes; sha256(content) must equal
	// Record.SHA256.
	Content []byte
	// At is the command's timestamp (ISO) for created_at and an adoption's
	// posted_at. The store has no clock.
	At string
}

// ClaimResult is capture's result plus the BL-05 duplicate detection.
type ClaimResult struct {
	Document Document
	// DuplicateOf lists the entity's other documents with the same
	// normalized counterparty, amount and doc_date but a different sha256 —
	// candidates for human review as one economic event. Detection only:
	// the claim itself succeeds.
	DuplicateOf []string
}

// ClaimDocumentForVoucherCommand is the document→draft conversion
// (require_unused + insert-draft + link-source, one transaction — the BL-05
// atomicity fix). The reference's position-scope policy stays upstream.
type ClaimDocumentForVoucherCommand struct {
	DocumentID        string
	DebitAccountCode  string
	CreditAccountCode string
	Memo              string
	// Maker is the converting principal (the draft's creator).
	MakerPrincipalKey string
	MakerPrincipalID  string
	// At is the command's timestamp (ISO) for the document's posted_at and
	// the draft's created_at. The store has no clock.
	At string
}

// ConversionResult is the committed conversion: the new draft's ID and the
// document as it now stands (status POSTED — the reference's link_source
// marks conversion, the linked voucher is a DRAFT until posting).
type ConversionResult struct {
	JournalID string
	Document  Document
}

// VoidDocumentCommand is the void endpoint's store half: reason is required
// and a linked document refuses.
type VoidDocumentCommand struct {
	DocumentID string
	Reason     string
}

// ClaimDocumentForProposalCommand is the propose tool's one-transaction
// input: the entity-scoped exact source (its sha256), and the proposal
// draft the tool fully validated upstream (scope policy, line structure,
// balance, evidence record, proposal_json). The store locks the entity,
// runs the source registry's require_unused, inserts the draft and links
// the source — the reference's require_unused + _create_voucher(insert
// path) + link_source inside one entity_transaction.
type ClaimDocumentForProposalCommand struct {
	EntityCode string
	// SourceSHA256 is the verified document digest (the document_sources
	// key; the tool proved the uploaded bytes hash to it).
	SourceSHA256 string
	// Draft is the complete draft journal dict (validated upstream).
	Draft voucher.Snapshot
	// At is the command's timestamp (ISO) for the draft's created_at and
	// the document's posted_at. The store has no clock.
	At string
	// Audit is the tool call's audit row, written in the same transaction.
	Audit *AuditRecord
}

// ---------------------------------------------------------------------------
// Receipts (BL-28)
// ---------------------------------------------------------------------------

// ReceiptKey identifies one command execution: the principal that issued it,
// the entity it acted on and the hash of the canonical JSON command payload.
type ReceiptKey struct {
	PrincipalKey string
	EntityCode   string
	PayloadHash  string // sha256 hex of the canonical payload JSON
}

// String renders the unique receipt key stored in command_receipts.
func (k ReceiptKey) String() string {
	return fmt.Sprintf("%s\n%s\n%s", k.PrincipalKey, k.EntityCode, k.PayloadHash)
}

// PutReceiptCommand records one command outcome under its key.
type PutReceiptCommand struct {
	Key       ReceiptKey
	CommandID string
	// Outcome is the command's outcome snapshot as JSON.
	Outcome string
	// At is the receipt timestamp (ISO). The store has no clock.
	At string
}

// Receipt is one stored command receipt (BL-28): the record a retried
// command resolves with instead of executing again.
type Receipt struct {
	Key       ReceiptKey `json:"key"`
	CommandID string     `json:"command_id"`
	Outcome   string     `json:"outcome"`
	CreatedAt string     `json:"created_at"`
}

// ---------------------------------------------------------------------------
// Audit
// ---------------------------------------------------------------------------

// AuditRecord mirrors one mcp_audit_logs row (save_audit_log's record).
type AuditRecord struct {
	LogID           string  `json:"log_id"`
	Position        string  `json:"position"`
	PrincipalKey    string  `json:"principal_key"`
	Tool            string  `json:"tool"`
	Outcome         string  `json:"outcome"` // OK | REFUSED | DENIED
	ErrorCode       *string `json:"error_code"`
	ErrorMessage    *string `json:"error_message"`
	EntityCode      *string `json:"entity_code"`
	JournalID       *string `json:"journal_id"`
	ParamsJSON      string  `json:"params"`           // redacted; "{}" default
	DocumentSHA256s string  `json:"document_sha256s"` // JSON array; "[]" default
	DurationMs      *int64  `json:"duration_ms"`
	// CreatedAt is the record's timestamp (ISO). The store has no clock.
	CreatedAt string `json:"created_at"`
}

// AuditQuery filters get_audit_logs. Empty strings mean "no filter";
// Limit 0 means the reference's default (200).
type AuditQuery struct {
	EntityCode   string
	Tool         string
	PrincipalKey string
	Limit        int
}

// ResetPasswordCommand changes a principal's password hash, revokes its
// sessions at At and appends Event, all in one transaction.
type ResetPasswordCommand struct {
	PrincipalID  string
	PasswordHash string
	At           int64
	Event        AuthEvent
}
