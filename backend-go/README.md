# backend-go

Go reimplementation of the Python backend under `backend/` (REQ-0035,
[ADR-0002](../03-planning/adr-0002-backend-golang-migration.md)). The Python
backend stays the frozen golden reference until P6; external contracts are
frozen (REST `/api/v1`, MCP `/mcp/<role>`, database schema, hash-chain
format). Directory layout follows the ADR-0002 D5 mirror; interfaces are
specified in the [work package design](../05-requirements/req-0035-backend-go-migration/design.md).

## Commands

| Purpose | Command (from `backend-go/`) |
| --- | --- |
| Build | `go build ./...` |
| Vet | `go vet ./...` |
| Test (SQLite half always runs) | `go test ./...` |
| Test both databases | `AAS_TEST_PG_DSN=postgres://localhost/aas_req0035_test?sslmode=disable go test ./...` |
| Formatting check | `gofmt -l .` (must print nothing) |
| Regenerate golden fixtures | `cd ../backend && uv run python ../backend-go/tools/gen_fixtures.py` |
| Regenerate the P4 MCP surface fixtures | `cd ../backend && env -u DATABASE_URL uv run python ../backend-go/tools/gen_mcp_fixtures.py` |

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

## Running and the first sign-in

`go run ./cmd/aasd` serves `/api/v1` and `/mcp/<role>` on `127.0.0.1:8000`
(`-addr`, `-data-dir`, `-db`, `-database-url`, `-evidence-dir`). A fresh
install seeds its human principals (`cpa-griffin`, `founder-director-01`)
without a password, so nobody can sign in until the local operator issues
the first one:

```sh
go run ./cmd/aasd auth create-user cpa-griffin -position CPA_ADVISOR
go run ./cmd/aasd auth reset-password cpa-griffin -reason "forgotten"
```

This is the Go port of the reference's `backend/app/auth_cli.py` password
paths. Pass the same store flags as the server. The password is read from
the terminal with echo off (12–256 characters, asked twice), never from the
command line; with piped input the first two lines are the password and its
confirmation. `create-user` refuses an identity that already has a password
or a different position or kind; `reset-password` revokes every session of
that person and records a `PASSWORD_RESET` auth event with the reason.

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

The frozen Python reference generates fixtures; Go tests replay them and must
match the recorded outputs exactly (`internal/fixture`). Comparison runs over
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
(`backend/app/core/db.py`) stores exact decimal strings, so they cross the
store byte-identical and parse only at the domain boundary; floats never
appear in a money path.
