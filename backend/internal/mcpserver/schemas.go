package mcpserver

// Code for the tool metadata table below is GENERATED from the frozen
// reference: tools/gen_mcp_fixtures.py surfaces_*.json (list_tools captures written by the generator) captured
// FastMCP list_tools() per position (name, description, inputSchema);
// the input schemas are the versioned contract of ADR-0001 D1 and must
// not drift. Edit the reference and re-capture, never hand-tweak.
// After the P6 cutover no reference is left to re-capture from; the one
// change since is the optional idempotency_key on create_voucher,
// reverse_voucher and raise_exception (REQ-0035 review P2-19), re-baselined
// in the surfaces_*.json recordings and listed in the review record.
// Registration order per position follows mcp_roles.build_role_server.

// toolSpec is one tool's frozen metadata.
type toolSpec struct {
	Name        string
	Description string
	InputSchema string // compact JSON schema, captured verbatim
}

// toolSpecs carries every tool the shared implementations serve, keyed by
// the frozen tool name.
var toolSpecs = map[string]toolSpec{
	"attach_evidence": {
		Name:        "attach_evidence",
		Description: "Attach a source document to a draft voucher (content-addressed by sha256).",
		InputSchema: "{\"properties\":{\"journal_id\":{\"title\":\"Journal Id\",\"type\":\"string\"},\"filename\":{\"title\":\"Filename\",\"type\":\"string\"},\"content_base64\":{\"title\":\"Content Base64\",\"type\":\"string\"},\"mime\":{\"default\":\"\",\"title\":\"Mime\",\"type\":\"string\"}},\"required\":[\"journal_id\",\"filename\",\"content_base64\"],\"title\":\"attach_evidenceArguments\",\"type\":\"object\"}",
	},
	"create_voucher": {
		Name:        "create_voucher",
		Description: "\nRecord a journal voucher (\u8a18\u8cec\u6191\u8b49).\n\nOnly accounts inside your position's scope are accepted; anything\noutside must be prepared by the position that owns it.\n\nbasis declares how the entry was derived and is REQUIRED:\n  TEMPLATE / RECURRING / MATCHED  - machine-verifiable, derived by rule\n  EXTRACTED                       - read off a document, needs confirmation\n  JUDGEMENT                       - accrual, allocation, classification\n  MANUAL                          - hand-typed with no derivation\nFor JUDGEMENT you must also declare what you were unsure about.\n\nlines: [{\"account_code\",\"debit\",\"credit\",\"memo\",\"counterparty\"}]\nattachments: [{\"filename\",\"content_base64\",\"mime\"}] \u2014 at least one is\nrequired before the voucher can be submitted for review.\n",
		InputSchema: "{\"properties\":{\"accounting_date\":{\"title\":\"Accounting Date\",\"type\":\"string\"},\"memo\":{\"title\":\"Memo\",\"type\":\"string\"},\"basis\":{\"title\":\"Basis\",\"type\":\"string\"},\"lines\":{\"items\":{\"additionalProperties\":true,\"type\":\"object\"},\"title\":\"Lines\",\"type\":\"array\"},\"uncertain\":{\"anyOf\":[{\"items\":{\"type\":\"string\"},\"type\":\"array\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Uncertain\"},\"attachments\":{\"anyOf\":[{\"items\":{\"additionalProperties\":{\"type\":\"string\"},\"type\":\"object\"},\"type\":\"array\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Attachments\"},\"idempotency_key\":{\"anyOf\":[{\"type\":\"string\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Idempotency Key\"}},\"required\":[\"accounting_date\",\"memo\",\"basis\",\"lines\"],\"title\":\"create_voucherArguments\",\"type\":\"object\"}",
	},
	"get_account_ledger": {
		Name:        "get_account_ledger",
		Description: "General ledger for one account: opening, posted movements, running balance, closing.",
		InputSchema: "{\"properties\":{\"account_code\":{\"title\":\"Account Code\",\"type\":\"string\"},\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"required\":[\"account_code\"],\"title\":\"get_account_ledgerArguments\",\"type\":\"object\"}",
	},
	"get_agent_activity": {
		Name:        "get_agent_activity",
		Description: "Every tool call an agent made, with identity, parameters and whether it was refused.",
		InputSchema: "{\"properties\":{\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"},\"tool\":{\"default\":\"\",\"title\":\"Tool\",\"type\":\"string\"},\"principal_key\":{\"default\":\"\",\"title\":\"Principal Key\",\"type\":\"string\"},\"limit\":{\"default\":50,\"title\":\"Limit\",\"type\":\"integer\"}},\"title\":\"get_agent_activityArguments\",\"type\":\"object\"}",
	},
	"get_pending_reviews": {
		Name:        "get_pending_reviews",
		Description: "Vouchers waiting for this position. Never includes your own work.",
		InputSchema: "{\"properties\":{\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"title\":\"get_pending_reviewsArguments\",\"type\":\"object\"}",
	},
	"get_reporting_pack": {
		Name:        "get_reporting_pack",
		Description: "Three-statement schedule pack (trial balance, P&L, B/S, cash flow, lead schedules).",
		InputSchema: "{\"properties\":{\"period\":{\"title\":\"Period\",\"type\":\"string\"},\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"required\":[\"period\"],\"title\":\"get_reporting_packArguments\",\"type\":\"object\"}",
	},
	"get_unreviewed_agent_entries": {
		Name:        "get_unreviewed_agent_entries",
		Description: "Posted entries whose preparer AND reviewer were machines, with no human in the loop.",
		InputSchema: "{\"properties\":{\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"title\":\"get_unreviewed_agent_entriesArguments\",\"type\":\"object\"}",
	},
	"get_voucher": {
		Name:        "get_voucher",
		Description: "Fetch one voucher with its lines, attachments and review notes.",
		InputSchema: "{\"properties\":{\"journal_id\":{\"title\":\"Journal Id\",\"type\":\"string\"}},\"required\":[\"journal_id\"],\"title\":\"get_voucherArguments\",\"type\":\"object\"}",
	},
	"list_accounts": {
		Name:        "list_accounts",
		Description: "List the chart-of-accounts entries this position is allowed to see.",
		InputSchema: "{\"properties\":{\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"title\":\"list_accountsArguments\",\"type\":\"object\"}",
	},
	"list_exceptions": {
		Name:        "list_exceptions",
		Description: "The human queue: exceptions raised by bots.",
		InputSchema: "{\"properties\":{\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"},\"status\":{\"default\":\"OPEN\",\"title\":\"Status\",\"type\":\"string\"}},\"title\":\"list_exceptionsArguments\",\"type\":\"object\"}",
	},
	"list_vouchers": {
		Name:        "list_vouchers",
		Description: "List vouchers. status: DRAFT / PENDING_CHECKER / POSTED / REJECTED / REVERSED, or empty for all.",
		InputSchema: "{\"properties\":{\"status\":{\"default\":\"\",\"title\":\"Status\",\"type\":\"string\"},\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"}},\"title\":\"list_vouchersArguments\",\"type\":\"object\"}",
	},
	"propose_entry_from_document": {
		Name:        "propose_entry_from_document",
		Description: "\nPropose a journal entry from a source document. This is the path to\nprefer whenever a receipt, invoice or bank slip exists.\n\ndocument: {\"filename\", \"content_base64\", \"mime\"}\ndocument_kind: invoice | receipt | bank_slip | statement | contract\nextracted_fields: what you read off the document (vendor, amount, date, tax\u2026)\ndeclared_sha256: the sha256 of the document you read; verified against\n                 the uploaded bytes, so the proposal is bound to one\n                 specific piece of paper\nproposed_lines: [{\"account_code\",\"debit\",\"credit\",\"memo\",\"counterparty\"}]\nuncertain: anything you could not determine \u2014 say so, it is not a failure\n",
		InputSchema: "{\"properties\":{\"accounting_date\":{\"title\":\"Accounting Date\",\"type\":\"string\"},\"memo\":{\"title\":\"Memo\",\"type\":\"string\"},\"document\":{\"additionalProperties\":{\"type\":\"string\"},\"title\":\"Document\",\"type\":\"object\"},\"document_kind\":{\"title\":\"Document Kind\",\"type\":\"string\"},\"extracted_fields\":{\"additionalProperties\":true,\"title\":\"Extracted Fields\",\"type\":\"object\"},\"declared_sha256\":{\"title\":\"Declared Sha256\",\"type\":\"string\"},\"proposed_lines\":{\"items\":{\"additionalProperties\":true,\"type\":\"object\"},\"title\":\"Proposed Lines\",\"type\":\"array\"},\"uncertain\":{\"anyOf\":[{\"items\":{\"type\":\"string\"},\"type\":\"array\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Uncertain\"},\"matched_to\":{\"default\":\"\",\"title\":\"Matched To\",\"type\":\"string\"}},\"required\":[\"accounting_date\",\"memo\",\"document\",\"document_kind\",\"extracted_fields\",\"declared_sha256\",\"proposed_lines\"],\"title\":\"propose_entry_from_documentArguments\",\"type\":\"object\"}",
	},
	"raise_exception": {
		Name:        "raise_exception",
		Description: "Hand something to a human instead of guessing.",
		InputSchema: "{\"properties\":{\"subject\":{\"title\":\"Subject\",\"type\":\"string\"},\"detail\":{\"default\":\"\",\"title\":\"Detail\",\"type\":\"string\"},\"journal_id\":{\"default\":\"\",\"title\":\"Journal Id\",\"type\":\"string\"},\"entity_code\":{\"default\":\"AU-OPC-01\",\"title\":\"Entity Code\",\"type\":\"string\"},\"idempotency_key\":{\"anyOf\":[{\"type\":\"string\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Idempotency Key\"}},\"required\":[\"subject\"],\"title\":\"raise_exceptionArguments\",\"type\":\"object\"}",
	},
	"resolve_exception": {
		Name:        "resolve_exception",
		Description: "Close an exception with a note explaining what was done.",
		InputSchema: "{\"properties\":{\"exception_id\":{\"title\":\"Exception Id\",\"type\":\"string\"},\"note\":{\"title\":\"Note\",\"type\":\"string\"}},\"required\":[\"exception_id\",\"note\"],\"title\":\"resolve_exceptionArguments\",\"type\":\"object\"}",
	},
	"reverse_voucher": {
		Name:        "reverse_voucher",
		Description: "Create a mirror-image voucher that reverses a posted one. Nothing is ever deleted.",
		InputSchema: "{\"properties\":{\"journal_id\":{\"title\":\"Journal Id\",\"type\":\"string\"},\"reason\":{\"title\":\"Reason\",\"type\":\"string\"},\"idempotency_key\":{\"anyOf\":[{\"type\":\"string\"},{\"type\":\"null\"}],\"default\":null,\"title\":\"Idempotency Key\"}},\"required\":[\"journal_id\",\"reason\"],\"title\":\"reverse_voucherArguments\",\"type\":\"object\"}",
	},
	"submit_voucher": {
		Name:        "submit_voucher",
		Description: "Submit a draft voucher for review. Refused without at least one attachment.",
		InputSchema: "{\"properties\":{\"journal_id\":{\"title\":\"Journal Id\",\"type\":\"string\"}},\"required\":[\"journal_id\"],\"title\":\"submit_voucherArguments\",\"type\":\"object\"}",
	},
	"void_voucher": {
		Name:        "void_voucher",
		Description: "Void a draft or rejected voucher. The number is kept, never reused.",
		InputSchema: "{\"properties\":{\"journal_id\":{\"title\":\"Journal Id\",\"type\":\"string\"},\"reason\":{\"title\":\"Reason\",\"type\":\"string\"}},\"required\":[\"journal_id\",\"reason\"],\"title\":\"void_voucherArguments\",\"type\":\"object\"}",
	},
	"whoami": {
		Name:        "whoami",
		Description: "Return this bot's position, account scope and capabilities.",
		InputSchema: "{\"properties\":{},\"title\":\"whoamiArguments\",\"type\":\"object\"}",
	},
}
