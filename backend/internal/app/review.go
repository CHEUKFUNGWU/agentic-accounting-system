package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// ReviewResult mirrors mcp_server.review_and_approve_proposal's result dict.
type ReviewResult struct {
	Status      string
	Action      string
	EntryStatus string
	Reason      string
	Conflict    bool
	StatusCode  int
	Journal     voucher.Snapshot
	EntryHash   string
	Note        string
}

// ReviewService owns the maker-checker approval policy shared by the REST and
// legacy ingress paths, using the persistence seam for identity lookups and
// transactional posting.
type ReviewService struct {
	Store store.Store
	Now   func() time.Time
	NewID func() string
}

func (s *ReviewService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}
func (s *ReviewService) newID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return NewUUID()
}

type reviewAuthority struct {
	identity positions.AgentIdentity
	position positions.Position
	preparer positions.Position
	makerRow store.Principal
}

func parseMoneyStrict(s string) (money.Money, error) {
	if s == "" {
		return money.Parse("0")
	}
	return money.Parse(s)
}

// authorize mirrors reviewer.authorize_review.
func (s *ReviewService) authorize(ctx context.Context, key string, journal voucher.Snapshot, authenticatedID string) (reviewAuthority, string) {
	actor, err := s.Store.PrincipalByKey(ctx, key)
	if err != nil || actor.Status != "ACTIVE" {
		return reviewAuthority{}, "UNKNOWN_REVIEWER_PRINCIPAL: active reviewer identity required"
	}
	if _, ok := positions.POSITIONS[actor.PositionID]; !ok {
		return reviewAuthority{}, "UNKNOWN_REVIEWER_PRINCIPAL: active reviewer identity required"
	}
	if authenticatedID != "" && authenticatedID != actor.PrincipalID {
		return reviewAuthority{}, "REVIEWER_IDENTITY_MISMATCH: principal key and ID disagree"
	}
	makerKey := ""
	_ = json.Unmarshal(journal["created_by_principal_key"], &makerKey)
	maker, err := s.Store.PrincipalByKey(ctx, makerKey)
	if err != nil || maker.Status != "ACTIVE" {
		return reviewAuthority{}, "UNKNOWN_PREPARER_POSITION: missing, inactive or mismatched creator identity"
	}
	if _, ok := positions.POSITIONS[maker.PositionID]; !ok {
		return reviewAuthority{}, "UNKNOWN_PREPARER_POSITION: missing, inactive or mismatched creator identity"
	}
	if maker.PrincipalID != principalIDFromSnap(journal, "created_by_principal_id") {
		return reviewAuthority{}, "UNKNOWN_PREPARER_POSITION: missing, inactive or mismatched creator identity"
	}
	if actor.PrincipalID == maker.PrincipalID {
		return reviewAuthority{}, "SOD_MAKER_CHECKER_VIOLATION: maker cannot review their own voucher"
	}
	pos := positions.POSITIONS[actor.PositionID]
	pos.IsHuman = actor.IsHuman
	prep := positions.POSITIONS[maker.PositionID]
	prep.IsHuman = maker.IsHuman
	if !prep.CanPrepare {
		return reviewAuthority{}, "SOD_POSITION_VIOLATION: creator position cannot prepare vouchers"
	}
	if !positions.MayReview(pos, prep) {
		req := positions.RequiredReviewer(prep)
		return reviewAuthority{}, fmt.Sprintf("SOD_POSITION_VIOLATION: %s cannot review %s; requires %s",
			pos.PositionID, prep.PositionID, req.PositionID)
	}
	if !actor.IsHuman {
		return reviewAuthority{}, HumanReviewerRequired
	}
	role := positions.RoleCheckerController
	if pos.PositionID == "CPA_ADVISOR" {
		role = positions.RoleHumanCPA
	}
	maxAmt, err := parseMoneyStrict(actor.MaxAutoApproveFuncAmount)
	if err != nil {
		return reviewAuthority{}, "INVALID_PRINCIPAL_THRESHOLD"
	}
	minConf, err := parseMoneyStrict(actor.MinConfidenceThreshold)
	if err != nil {
		return reviewAuthority{}, "INVALID_PRINCIPAL_THRESHOLD"
	}
	return reviewAuthority{
		identity: positions.AgentIdentity{
			PrincipalID: actor.PrincipalID, AgentName: actor.DisplayName, Role: role,
			MaxAutoApproveFuncAmount: maxAmt, MinConfidenceThreshold: minConf,
		},
		position: pos, preparer: prep, makerRow: maker,
	}, ""
}

func principalIDFromSnap(s voucher.Snapshot, key string) string {
	var out string
	_ = json.Unmarshal(s[key], &out)
	return out
}

func snapCopy(s voucher.Snapshot) voucher.Snapshot {
	out := make(voucher.Snapshot, len(s))
	for k, v := range s {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func snapPut(s voucher.Snapshot, key string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic("app: snapshot encode: " + err.Error())
	}
	s[key] = b
}

func snapStringValue(s voucher.Snapshot, key string) string {
	if raw, ok := s[key]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	return ""
}

func snapBoolKeyExists(s voucher.Snapshot, key string) bool {
	_, ok := s[key]
	return ok
}

func eventPayload(v map[string]any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("app: event payload encode: " + err.Error())
	}
	return b
}

// Review mirrors review_and_approve_proposal for action APPROVE or REJECT.
func (s *ReviewService) Review(ctx context.Context, actorKey, actorID, journalID, action, rejectionReason string) (ReviewResult, error) {
	action = strings.ToUpper(action)
	if action != "APPROVE" && action != "REJECT" {
		return ReviewResult{Status: "ERROR", Reason: "INVALID_VERDICT: verdict must be APPROVE / REJECT", StatusCode: 400}, nil
	}
	journal, err := s.Store.Journal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return ReviewResult{Status: "ERROR", Reason: fmt.Sprintf("Journal entry '%s' not found.", journalID)}, nil
		}
		return ReviewResult{}, err
	}
	currentStatus := snapStringValue(journal, "status")
	if currentStatus != string(voucher.StatusPendingChecker) && currentStatus != string(voucher.StatusAwaitingCPA) {
		return ReviewResult{Status: "ERROR", Conflict: true,
			Reason: fmt.Sprintf("CANNOT_REVIEW_FINALIZED_JOURNAL: Journal '%s' is already in status '%s'. Cannot review multiple times.", journalID, currentStatus)}, nil
	}
	authority, authErr := s.authorize(ctx, actorKey, journal, actorID)
	if authErr != "" {
		return ReviewResult{Status: "ERROR", Reason: authErr, StatusCode: 403}, nil
	}
	reviewer := authority.identity
	// An escalated voucher waits for the CPA: a second controller with a
	// higher limit cannot post it past the escalation (review P1-5). Any
	// authorized reviewer may still reject it.
	if action == "APPROVE" && currentStatus == string(voucher.StatusAwaitingCPA) && reviewer.Role != positions.RoleHumanCPA {
		return ReviewResult{Status: "ERROR", StatusCode: 403,
			Reason: "CPA_REVIEW_REQUIRED: Journal '" + journalID + "' is awaiting the CPA; only the CPA can approve it."}, nil
	}
	entityCode := snapStringValue(journal, "entity_code")
	entity, err := s.Store.Entity(ctx, entityCode)
	if err != nil {
		return ReviewResult{}, err
	}
	if entity.ReportingStatus == "REVIEWED_AND_LOCKED" {
		return ReviewResult{Status: "ERROR", Reason: fmt.Sprintf("PERIOD_CUTOFF_VIOLATION: Cannot review entries for locked entity '%s'", entityCode)}, nil
	}
	now := s.now()

	if action == "REJECT" {
		rejected := snapCopy(journal)
		snapPut(rejected, "status", "REJECTED")
		snapPut(rejected, "reject_reason", rejectionReason)
		if rejectionReason != "" {
			snapPut(rejected, "ai_reasoning_summary", "REJECTED: "+rejectionReason)
		}
		ev := store.OutboxEvent{
			EventID: s.newID(), EventType: "proposal.rejected", EntityCode: entityCode,
			AggregateID: journalID,
			Payload:     eventPayload(map[string]any{"rejected_by": reviewer.AgentName, "reason": rejectionReason}),
			CreatedAt:   pyISO(now),
		}
		res, err := s.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: rejected, At: pyISO(now), Events: []store.OutboxEvent{ev}})
		if err != nil {
			if conflictErr(err) {
				return ReviewResult{Status: "ERROR", Reason: err.Error(), Conflict: true}, nil
			}
			return ReviewResult{}, err
		}
		snapPut(rejected, "revision", res.Revision)
		return ReviewResult{Status: "SUCCESS", Action: "REJECTED", EntryStatus: "REJECTED", Journal: rejected}, nil
	}

	createdByID := snapStringValue(journal, "created_by_principal_id")
	if createdByID == "" {
		return ReviewResult{Status: "ERROR", Reason: "Journal missing created_by_principal_id."}, nil
	}
	totalDebit, err := parseMoneyStrict(snapStringValue(journal, "total_debit"))
	if err != nil {
		return ReviewResult{Status: "ERROR", Reason: "INVALID_AMOUNT"}, nil
	}
	// A voucher without a confidence score has no basis for auto-posting:
	// treat it as zero so it escalates (fail closed, review P1-5).
	confidenceStr := snapStringValue(journal, "ai_confidence_score")
	if !snapBoolKeyExists(journal, "ai_confidence_score") || confidenceStr == "" {
		confidenceStr = "0.0000"
	}
	confidence, err := parseMoneyStrict(confidenceStr)
	if err != nil {
		return ReviewResult{Status: "ERROR", Reason: "INVALID_AMOUNT"}, nil
	}
	newStatus, err := positions.EvaluateApprovalTransition(createdByID, reviewer, totalDebit, confidence, false)
	if err != nil {
		return ReviewResult{Status: "ERROR", Reason: err.Error()}, nil
	}
	submitted := snapCopy(journal)
	snapPut(submitted, "approved_by_principal_key", actorKey)
	snapPut(submitted, "approved_by_principal_id", reviewer.PrincipalID)
	snapPut(submitted, "status", string(newStatus))

	if newStatus == positions.JournalPosted {
		postRes, err := s.Store.PostVoucher(ctx, store.PostVoucherCommand{
			JournalID: journalID, Submitted: submitted,
			Approver:      posting.Approver{PrincipalID: reviewer.PrincipalID, PrincipalKey: actorKey},
			PostedAt:      pyISO(now),
			PostedEventBy: reviewer.AgentName,
		})
		if err != nil {
			conflict := conflictErr(err)
			return ReviewResult{Status: "ERROR", Reason: err.Error(), Conflict: conflict}, nil
		}
		return ReviewResult{
			Status: "SUCCESS", Action: "APPROVED", EntryStatus: "POSTED",
			Journal: postRes.Voucher, EntryHash: postRes.EntryHash,
		}, nil
	}
	// Approval outside the reviewer's auto-approve scope escalates.
	ev := store.OutboxEvent{
		EventID: s.newID(), EventType: "proposal.awaiting_cpa", EntityCode: entityCode,
		AggregateID: journalID,
		Payload:     eventPayload(map[string]any{"reviewer": reviewer.AgentName, "reason": "Outside this position's auto-approve scope"}),
		CreatedAt:   pyISO(now),
	}
	res, err := s.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: submitted, At: pyISO(now), Events: []store.OutboxEvent{ev}})
	if err != nil {
		if conflictErr(err) {
			return ReviewResult{Status: "ERROR", Reason: err.Error(), Conflict: true}, nil
		}
		return ReviewResult{}, err
	}
	snapPut(submitted, "revision", res.Revision)
	return ReviewResult{
		Status: "SUCCESS", Action: "AWAITING_CPA", EntryStatus: "AWAITING_CPA",
		Journal: submitted, Note: "Exceeds the auto-approve scope for this position; escalated to Human CPA.",
	}, nil
}

func conflictErr(err error) bool {
	if err == nil {
		return false
	}
	switch store.KindOf(err) {
	case "VOUCHER_REVISION_CONFLICT", "VOUCHER_STATE_CONFLICT", "VOUCHER_IMMUTABLE",
		"REVERSAL_CONFLICT", "CANNOT_POST_FINALIZED_JOURNAL":
		return true
	}
	var pe *voucher.PostingError
	if errors.As(err, &pe) {
		switch pe.Kind {
		case "VOUCHER_REVISION_CONFLICT", "VOUCHER_STATE_CONFLICT", "VOUCHER_IMMUTABLE",
			"REVERSAL_CONFLICT", "CANNOT_POST_FINALIZED_JOURNAL":
			return true
		}
	}
	return false
}

// HumanReviewerRequired is the refusal an agent's review gets, here and at
// the REST door (REQ-0035 review P2-23).
const HumanReviewerRequired = "HUMAN_REVIEWER_REQUIRED: agents may pre-review and advise; approval, rejection and escalation require a human reviewer"
