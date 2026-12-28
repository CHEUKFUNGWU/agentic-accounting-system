# Agentic Accounting System backend

The Go backend (`aasd`): REST and SSE under `/api/v1`, one MCP surface per position under `/mcp/<position>/`, the hash-chained ledger, the durable outbox and the local operator commands. It replaced the Python reference implementation at the REQ-0035 P6 cutover on 2026-12-25 ([ADR-0002](../03-planning/adr-0002-backend-golang-migration.md), [P6 evidence](../07-reviews/2026-12-24-req-0035-p6-phase-evidence.md)). The external contracts the migration froze still hold: REST `/api/v1`, MCP `/mcp/<position>/`, the database schema and the hash-chain format. Interfaces are specified in the [work package design](../05-requirements/req-0035-backend-go-migration/design.md).

Comments that name `backend/app/...` Python files refer to the deleted reference. Read them in the history before the cutover (`git show 94365a8:backend/app/<file>`).

## Commands

| Purpose | Command (from `backend/`) |
| --- | --- |
| Build | `go build ./...` |
| Vet | `go vet ./...` |
| Test (SQLite half always runs) | `go test ./...` |
| Test both databases | `AAS_TEST_PG_DSN=postgres://localhost/aas_req0035_test?sslmode=disable go test ./...` |
| Formatting check | `gofmt -l .` (must print nothing) |
| Run the server | `go run ./cmd/aasd` |
| Build one static binary | `CGO_ENABLED=0 go build -trimpath ./cmd/aasd` |

Standards: gofmt-clean, `go vet` clean, no new dependencies without a
recorded reason. `shopspring/decimal` may be imported only inside
`internal/core/money` (enforced by a test).

## Layout

```
cmd/aasd/             composition root (config, wiring, lifespan)
migrations/           goose SQL migrations 0001..0009, embedded (P2)
fixtures/             golden fixtures + divergences.yaml (expected-divergence registry)
internal/
  core/money/         exact-decimal value type; Python Decimal parity rules
  core/chain/         hash chain: canonicalization, append, verify (P2)
  core/domain/        pure accounting rules, no I/O (P1)
    voucher/ posting/ ledger/ positions/ workflow/ reporting/ localization/
  core/store/         the Store seam: interface + pgx and sqlite adapters (P2)
  mcpserver/          MCP tool implementations: shared bodies over Store +
                      pure domain, frozen tool metadata (P4, delivered)
  mcproles/           per-position streamable-HTTP servers (go-sdk), the
                      aas1. credential wall with argon2 verification, the
                      exposure matrix and per-call audit (P4, delivered)
  api/                REST/SSE adapters (P5)
  app/                application services composed by the composition root
  orchestrator/       durable outbox + dispatcher (P5)
  fixture/            golden-fixture harness + divergence registry
```

## Running

`go run ./cmd/aasd` (or the built `aasd` binary) serves `/api/v1` and `/mcp/<position>/` on `127.0.0.1:8000`.

| Setting | Flag | Environment |
| --- | --- | --- |
| Listen address | `-addr` | `AASD_ADDR` |
| Data directory (SQLite company file and evidence) | `-data-dir` | `AGENTIC_ACCOUNTING_DATA_DIR`; default is the OS application-data folder |
| SQLite file, evidence folder | `-db`, `-evidence-dir` | |
| PostgreSQL instead of SQLite | `-database-url` | `DATABASE_URL` |
| Cookie `Secure` flag | | `AAS_COOKIE_SECURE=false` for local HTTP only |
| Allowed browser origins | | `AAS_ALLOWED_ORIGINS` |

For local development with the frontend dev server:

```sh
AAS_COOKIE_SECURE=false AAS_ALLOWED_ORIGINS=http://localhost:5173,http://127.0.0.1:5173 go run ./cmd/aasd
```

## Accounts and agent keys

`aasd auth` is the local, trusted-operator account command. Pass the same store flags as the server (`-data-dir`, `-db`, `-database-url`, `-evidence-dir`). There is no registration endpoint, default password or automatically issued key.

```sh
# People: the first password, and recovery
go run ./cmd/aasd auth create-user cpa-griffin -position CPA_ADVISOR
go run ./cmd/aasd auth create-user your-admin-login -position ADMIN -name "System administrator"
go run ./cmd/aasd auth reset-password cpa-griffin -reason "Operator-verified recovery"

# Agents: create, issue a key, rotate, revoke
go run ./cmd/aasd auth create-agent second-ar-agent -position AR_CLERK -name "Second AR agent"
go run ./cmd/aasd auth issue-key ar-clerk-01 -days 90
go run ./cmd/aasd auth revoke-key CREDENTIAL_ID -reason "Replaced during rotation"

# Access removal
go run ./cmd/aasd auth suspend PRINCIPAL_KEY -reason "Access removed"
go run ./cmd/aasd auth terminate-sessions HUMAN_PRINCIPAL_KEY -reason "Lost device"
```

A fresh install seeds its human principals (`cpa-griffin`, `founder-director-01`) without a password, so nobody can sign in until `create-user` gives each person their first one. Passwords are read from the terminal with echo off (12–256 characters, asked twice), never from the command line; with piped input the first two lines are the password and its confirmation. `create-user` refuses an identity that already has a password or a different position or kind; `reset-password` signs that person out everywhere.

`issue-key` prints `{"credentialId": ..., "token": "aas1...."}` once. Store the token in the agent's secret store and connect with `Authorization: Bearer <token>` to the matching `/mcp/<position>/` surface. Issue the replacement before revoking the old key for uninterrupted rotation; `revoke-key` takes the credential ID, not the token. `suspend` disables both sessions and keys of a person or an agent. Every command records an auth event.

## Accounting periods

Posting into a month needs a stored period for it (`PERIOD_NOT_OPENED` otherwise), and a fresh install seeds only 2026-09 to 2026-12. `aasd periods` is the local operator command that opens more months; it takes the same store flags as the server.

```sh
go run ./cmd/aasd periods open AU-OPC-01 -from 2027-01             # one month
go run ./cmd/aasd periods open AU-OPC-01 -from 2027-01 -to 2027-12 # a range, at most 12 months
go run ./cmd/aasd periods list AU-OPC-01
```

A month that already exists is left as it is and reported with its status, so a closed or locked period is never reopened, and a new month that would come before a closed or locked one is refused. Nothing opens future months automatically. A signed-in person can also open one month with `POST /api/v1/entities/{entity}/periods`.

## Migrations

The goose set is one shared history per dialect; `migrations/README.md` is
the authority (history table, reconciliation decisions, adoption of an
existing Python ledger).

| Version | Adds | Surface |
| --- | --- | --- |
| 0001..0006 | The rename/additive walk to the frozen Python schema | Fixture-equality: the end state must equal `fixtures/chainparity/python_ledger.db` |
| 0007 | `command_receipts` (BL-28 idempotency receipts) | NEW behaviour, outside the fixture comparison |
| 0008 | The six auth tables of `core/auth.py` (P4's credential wall) | NEW behaviour, outside the fixture comparison |
| 0009 | `outbox_events`, `outbox_deliveries` (BL-26 durable outbox; BL-24 failed deliveries) | NEW behaviour, outside the fixture comparison |

0009's tables are written only by the store adapters: an event is enlisted
inside the command transaction that causes it (`SaveJournalCommand.Events`,
`PostVoucherCommand.Events` / `PostedEventBy`), so a rolled-back command
never leaves an event behind. A database that was never migrated to 0009
fails closed on the first enlisting command with `store.ErrOutboxTablesMissing`.
Two columns differ from the P5 design sketch on purpose — the payload column
is verbatim `json` (not `jsonb`) on PostgreSQL, and events carry a `seq`
insertion counter; both are recorded in `migrations/README.md`, note 6.

## Golden fixtures

The fixtures were generated from the Python reference, which was deleted at
the P6 cutover (see [tools/README.md](tools/README.md)); they are now this
backend's frozen golden baseline. Go tests replay them and must match the
recorded outputs exactly (`internal/fixture`). Comparison runs over
one canonical JSON form on both sides (sorted keys, number tokens preserved,
no HTML escaping), so any value difference fails — `1.500` and `1.5` are
different strings and neither is ever parsed as a float. Known defects from
SRC-0026 are never fixtures: they are expected divergences registered in
`fixtures/divergences.yaml` — one entry per finding, scoped to that finding's
reproduction scenario, each naming a Go regression test, all mechanically
validated. Accounting invariants and control-matrix counterexamples are never
exempt.

## Dual-database matrix

The same suite runs against SQLite and PostgreSQL (ADR-0001 §6). SQLite runs
everywhere; PostgreSQL needs `AAS_TEST_PG_DSN` pointing at a disposable
database. Money is TEXT/VARCHAR on BOTH databases — the effective schema
(the reference's `core/db.py`) stores exact decimal strings, so they cross the
store byte-identical and parse only at the domain boundary; floats never
appear in a money path.
