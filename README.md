# Agentic Accounting System product workspace

This repository manages product knowledge, requirements, versions, acceptance, and retrospectives alongside the application source code.

## Current workspace stage

- The English product workflow, directory structure, and collaboration rules are established.
- Roadmap candidates are registered in the requirement pool. Individual requirement definitions and version commitments remain unapproved.
- Existing application documentation is retained below. Its claims are not automatically approved product baselines or release evidence.

## Workspace entry points

| Task | Entry point |
| --- | --- |
| Read collaboration rules and workflow | [AGENTS.md](AGENTS.md), [Rules](00-rules/README.md) |
| Register discussions, documents, and other inputs | [Raw inputs](01-inputs/README.md) |
| Find product background and terminology | [Product knowledge](02-product/README.md) |
| Explore the problem space, module map, and decisions | [Planning](03-planning/README.md) |
| Review the product roadmap and release gates | [Draft roadmap](03-planning/product-roadmap.md), [Accounting controls](03-planning/accounting-control-matrix.md), [UX workflows](03-planning/ux-workflow-blueprint.md) |
| View or register candidate requirements | [Requirement pool](04-requirement-pool/README.md) |
| Define and advance an individual requirement | [Requirement work packages](05-requirements/README.md) |
| Plan and track a version | [Versions](06-versions/README.md) |
| Record reviews, acceptance, and retrospectives | [Reviews](07-reviews/README.md) |
| Find shared assets | [Assets](90-assets/README.md) |
| Find closed or superseded materials | [Archive](99-archive/README.md) |
| Open the adopted Monolith UI | [Frontend entry points and verification](docs/monolith-ui.md) |
| Read backend setup instructions | [Backend README](backend/README.md) |
| Set up human logins and agent credentials | [Authentication setup and implementation scope](docs/auth-implementation.md) |

## Application overview

An enterprise-grade **Agentic Accounting System** tailored for **SMEs (中小企)**, **OPCs (One-Person Companies / 一人有限公司 / Single-Director Pty Ltd / Single-Member LLC)**, and **Sole Proprietors (個體工商戶 / 獨資東主 / Sole Traders)** across **China, Hong Kong, Singapore, Australia, North America, and Europe**.

Instead of heavyweight group consolidation, this architecture focuses deeply on **Standalone Entity Bookkeeping**, **Mixed Personal/Business Expense Apportionment (`公私混用拆分`)**, **Owner/Director Loan Compliance (`股東/董事往來內控`)**, and automated generation of **CPA-grade Standalone Three Financial Statement Working Papers (`單體三大報表底稿：延伸試算表 ETB + 明細底稿 W/P A~EQ + 損益表 + 資產負債表 + 現金流量表`)** via **Stateless Streamable HTTP MCP** and a **Hybrid Event-Driven Orchestrator**.

### Core Highlights

1. **Automated Standalone Three Financial Statement Working Paper Engine (`三大報表底稿引擎`)**:
   - **Extended Trial Balance (`ETB 延伸試算表總底稿`)**: Tracks `Opening Balance` $\rightarrow$ `Period Operational DR/CR` $\rightarrow$ `Unadjusted Trial Balance` $\rightarrow$ `Month-End Adjusting Entries (AJE)` $\rightarrow$ `Adjusted Trial Balance (ATB)` $\rightarrow$ deterministic split into `Income Statement (P&L)` and `Balance Sheet (B/S)` columns with Working Paper references (`W/P Ref`).
   - **Lead Schedules (`明細底稿 W/P A ~ W/P EQ`)**:
     - `W/P A`: Cash & Bank Reconciliation Schedule
     - `W/P B`: Accounts Receivable & Aging Schedule
     - `W/P C`: Prepayments & Input VAT/GST Recoverable Schedule
     - `W/P DD / E`: Director's Loan / Owner's Drawings Schedule (with automated commingling & statutory tax risk detection)
     - `W/P F`: Fixed Assets & Accumulated Depreciation Roll-Forward Schedule
     - `W/P AA`: Accounts Payable & Accrued Expenses Schedule
     - `W/P CC`: Statutory Taxes Payable Schedule (GST/VAT, PAYG/1099 Withholding, Income Tax Provision)
     - `W/P EQ`: Owner's Capital / Share Capital & Retained Earnings Roll-Forward Schedule
   - **Three Primary Statements (`損益表 + 資產負債表 + 現金流量表`)**:
     - **Income Statement (`W/P PL-SUMMARY`)**: Multi-step Revenue, Cost of Sales, Gross Profit & Margin %, Operating Expenses, EBITDA, Depreciation, EBT, Tax Provision, and Net Profit.
     - **Balance Sheet (`W/P BS-SUMMARY`)**: Enforces $\text{Total Assets} \equiv \text{Total Liabilities} + \text{Total Equity}$ (`Variance == 0.0000`).
     - **Dual-Method Cash Flow Statement (`W/P CFS-SUMMARY`)**: Simultaneously computes both the **Indirect Method** (IFRS IAS 7 / US GAAP ASC 230) and **Direct Method** (PRC CAS / 《小企業會計準則》), verifying $\text{Opening Cash} + \text{Net Cash Change} \equiv \text{Ending Balance Sheet Cash (`W/P A`)}$.

2. **OPC, Sole Proprietor & SME Specific Guardrails Across 6 Regions**:
   - **Mixed Personal/Business Expense Split (`propose_expense_with_personal_split`)**: Automatically splits home office, internet, vehicle, travel, or corporate card receipts into **Business Deductible %** (with proportional VAT/GST credit) and **Personal %** (routed to `2190 Director's Loan` or `3200 Owner's Drawings` with `0%` tax credit).
   - **Australia (`AU`)**: AASB Tier 2, ATO **Division 7A** Debit Director Loan warning, **47% No-ABN PAYG Withholding**, $20k Instant Asset Write-Off, and BAS (`G1/1A/1B/W1/W2`).
   - **Mainland China (`CN`)**: 《小企業會計準則》 / PRC CAS, **Article 23 of PRC Company Law (新公司法第23條一人公司財產混同連帶責任)** commingling check, Golden Tax Phase IV 20-digit Digital Fapiao check, and Small-Scale Taxpayer (`小規模納稅人`) VAT relief.
   - **Hong Kong (`HK`)**: SME-FRS / HKFRS, **Companies Ordinance Cap. 622 s.380 Director's Loan disclosure**, Territorial Source (`ONSHORE` vs. `OFFSHORE`), and Two-Tiered Profits Tax (`8.25%` / `16.5%`).
   - **Singapore (`SG`)**: SFRS for Small Entities, IRAS **Start-Up Tax Exemption (SUTE)** / Partial Tax Exemption, 9% GST & Reverse Charge, and InvoiceNow (Peppol).
   - **North America (`US`/`CA`)**: US Single-Member LLC (**IRS Schedule C**) vs. S-Corp, Multi-State Sales & Consumer Use Tax accrual, 24% IRS 1099 Backup Withholding; Canada CCPC Small Business Deduction & GST/HST/PST.
   - **Europe (`EU`/`UK`)**: IFRS / FRS 102 Section 1A / FRS 105, **UK CTA 2010 s.455 (33.75% overdrawn Director's Loan tax)**, EU Intra-Community Reverse Charge, VIES & SAF-T.

3. **Stateless Streamable HTTP MCP + Event-Driven Agent Orchestrator**:
   - Built on the official MCP Go SDK (stateless streamable HTTP, one surface per position) following the [MCP Streamable HTTP Specification (2026-07-28)](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports), paired with a durable transactional outbox: events commit in the same transaction as the command that causes them.

### Application repository structure

```text
agentic-accounting-system/
├── README.md                          # Overview & quickstart
├── docs/
│   ├── ARCHITECTURE.md                # SME/OPC/Sole Trader architecture & 3-Statement Working Paper Engine
│   ├── UML.md                         # Mermaid UML diagrams (Component, Class, Sequence, State Machine)
│   └── ERD.md                         # Mermaid ERD & data dictionary (ETB, Lead Schedules, 3 Statements, W/P DD)
├── database/
│   └── schema.sql                     # PostgreSQL 16+ DDL, Working Paper tables & balance proof triggers
├── backend/                           # Go backend (aasd); see backend/README.md
│   ├── go.mod
│   ├── cmd/aasd/                      # Server and local operator commands (aasd auth, aasd periods)
│   ├── migrations/                    # goose SQL migrations, SQLite and PostgreSQL
│   ├── fixtures/                      # Golden fixtures and the expected-divergence registry
│   └── internal/
│       ├── api/                       # REST/SSE under /api/v1
│       ├── mcpserver/, mcproles/      # MCP tools and the per-position surfaces /mcp/<position>/
│       ├── core/domain/               # Pure accounting rules: vouchers, posting, ledger, positions, reporting, localization
│       ├── core/store/                # Store seam with SQLite and PostgreSQL adapters
│       └── orchestrator/              # Durable outbox and dispatcher
└── frontend/
    ├── package.json                   # TypeScript + React (Vite) configuration
    ├── tsconfig.json                  # Strict TypeScript configuration
    └── src/
        ├── types/
        │   └── accounting.ts          # TypeScript interfaces for ETB, 3 Statements, Lead Schedules & Compliance
        ├── api/
        │   └── client.ts              # REST API client (/api/v1)
        └── components/
            └── AgentGovernanceDashboard.tsx # Interactive 3-Statement Working Paper, ETB & Lead Schedule UI
```

## License

The core system (backend, MCP servers and frontend) is licensed under the GNU Affero General Public License v3.0 or later (`AGPL-3.0-or-later`); see [LICENSE](LICENSE). Integration packages for third parties, such as MCP tool definitions, client SDKs and ChatGPT or Claude plugin packages, will be licensed under Apache-2.0 when they are published separately. See [ADR-0001 O1](03-planning/adr-0001-agent-first-mcp-architecture.md) and [SRC-0023](01-inputs/2026-10-24-license-decision.md).
