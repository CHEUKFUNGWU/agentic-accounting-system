package api

import "net/http"

// routes registers the frozen REST/SSE surface. Handlers stay thin: each is
// an adapter over app services, the store seam and pure domain packages.
func (s *Server) routes() {
	r := s.mux
	r.Post("/api/v1/auth/login", s.handleLogin)
	r.Get("/api/v1/auth/me", s.handleMe)
	r.Post("/api/v1/auth/logout", s.handleLogout)
	r.Get("/api/v1/admin/overview", s.handleAdminOverview)

	r.Get("/api/v1/system/overview", s.handleSystemOverview)
	r.Get("/api/v1/principals", s.handlePrincipals)
	r.Get("/api/v1/mcp/surfaces", s.handleMCPSurfaces)
	r.Get("/api/v1/audit/agent-activity", s.handleAgentActivity)
	r.Get("/api/v1/audit/no-human-review", s.handleNoHumanReview)
	r.Get("/api/v1/desktop/company-file", s.handleDesktopCompanyFile)
	r.Post("/api/v1/desktop/backup", s.handleDesktopBackup)

	r.Get("/api/v1/entities/{entityCode}/accounts", s.handleAccounts)
	r.Get("/api/v1/entities/{entityCode}/chart-of-accounts", s.handleChart)
	r.Put("/api/v1/entities/{entityCode}/chart-of-accounts/{accountCode}", s.handlePutAccount)
	r.Get("/api/v1/entities/{entityCode}/tax-codes", s.handleTaxCodes)
	r.Get("/api/v1/entities/{entityCode}/counterparties", s.handleCounterparties)
	r.Get("/api/v1/entities/{entityCode}/periods", s.handlePeriods)
	r.Post("/api/v1/entities/{entityCode}/periods", s.handleOpenPeriod)
	r.Post("/api/v1/entities/{entityCode}/periods/{period}/close", s.handleClosePeriod)
	r.Get("/api/v1/entities/{entityCode}/trial-balance-proof", s.handleTrialBalanceProof)

	r.Get("/api/v1/ledger/trial-balance", s.handleTrialBalance)
	r.Get("/api/v1/ledger/accounts/{accountCode}", s.handleAccountLedger)
	r.Get("/api/v1/ledger/cash-flow-breakdown", s.handleCashFlowBreakdown)
	r.Get("/api/v1/ledger/journals", s.handleLedgerJournals)

	r.Get("/api/v1/reporting/{entityCode}/{period}", s.handleReportingPack)
	r.Post("/api/v1/reporting/aje", s.handleReportingAJE)
	r.Post("/api/v1/reporting/{entityCode}/{period}/lock", s.handleReportingLock)
	r.Post("/api/v1/webhooks/personal-expense-split", s.handlePersonalExpenseSplit)

	r.Get("/api/v1/vouchers", s.handleListVouchers)
	r.Post("/api/v1/vouchers", s.handleCreateVoucher)
	r.Get("/api/v1/vouchers/{journalID}", s.handleGetVoucher)
	r.Put("/api/v1/vouchers/{journalID}", s.handleUpdateVoucher)
	r.Post("/api/v1/vouchers/{journalID}/submit", s.handleSubmitVoucher)
	r.Post("/api/v1/vouchers/{journalID}/approve", s.handleApproveVoucher)
	r.Post("/api/v1/vouchers/{journalID}/reject", s.handleRejectVoucher)
	r.Post("/api/v1/vouchers/{journalID}/void", s.handleVoidVoucher)
	r.Post("/api/v1/vouchers/{journalID}/reverse", s.handleReverseVoucher)
	r.Post("/api/v1/vouchers/{journalID}/attachments", s.handleUploadAttachment)
	r.Delete("/api/v1/vouchers/{journalID}/attachments/{storedName}", s.handleDetachAttachment)
	r.Get("/api/v1/attachments/{entityCode}/{storedName}", s.handleDownloadAttachment)
	r.Get("/api/v1/journals/pending", s.handlePendingJournals)
	r.Post("/api/v1/journals/{journalID}/review", s.handleReviewJournal)

	r.Get("/api/v1/exceptions", s.handleListExceptions)
	r.Post("/api/v1/exceptions/{exceptionID}/resolve", s.handleResolveException)
	r.Get("/api/v1/documents", s.handleListDocuments)
	r.Post("/api/v1/documents", s.handleCreateDocument)
	r.Post("/api/v1/documents/{documentID}/to-voucher", s.handleDocumentToVoucher)
	r.Post("/api/v1/documents/{documentID}/void", s.handleVoidDocument)
	r.Get("/api/v1/documents/{documentID}/file", s.handleDownloadDocument)

	r.Get("/api/v1/monolith/workspace", s.handleMonolithWorkspace)
	r.Post("/api/v1/monolith/commands", s.handleMonolithCommand)
	r.Get("/api/v1/monolith/trial-balance", s.handleMonolithTrialBalance)

	r.Get("/api/v1/events/stream", s.handleEventsStream)

	// Catch-all inside /api/v1 for paths that are recognized only after
	// routing (kept last so concrete routes win).
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeDetail(w, http.StatusNotFound, "Not Found")
	})
}
