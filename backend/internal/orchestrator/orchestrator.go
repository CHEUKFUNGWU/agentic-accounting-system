package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// Subscription is one agent-team webhook rule (the reference's
// AgentSubscriptionRule). It maps an event type to the agent endpoint that
// is woken by it.
type Subscription struct {
	SubscriptionID string
	AgentName      string
	AgentRole      string
	EventType      string
	TargetURL      string
	Recommended    string
}

// DefaultSubscriptions is the frozen default agent team's webhook rules
// (event_bus.py's _default_agent_team_subscriptions).
var DefaultSubscriptions = []Subscription{
	{"11111111-1111-1111-1111-111111111101", "ap-3way-matcher-agent", "MAKER_AP", "invoice.received", "http://127.0.0.1:8101/agents/ap-maker/wakeup", "propose_three_way_match_bill"},
	{"11111111-1111-1111-1111-111111111102", "bank-reconciliation-agent", "MAKER_BANK_REC", "bank_feed.imported", "http://127.0.0.1:8102/agents/bank-rec/wakeup", "propose_bank_reconciliation"},
	{"11111111-1111-1111-1111-111111111103", "close-and-consolidation-agent", "MAKER_CLOSE_CONSOL", "period.soft_closed", "http://127.0.0.1:8103/agents/close-consol/wakeup", "global-month-end-close-sop"},
	{"11111111-1111-1111-1111-111111111104", "controller-reviewer-agent", "CHECKER_CONTROLLER", "proposal.pending_checker", "http://127.0.0.1:8104/agents/controller-checker/wakeup", "review_and_approve_proposal"},
	{"11111111-1111-1111-1111-111111111105", "continuous-internal-auditor-agent", "AUDITOR_INTERNAL", "journal.posted", "http://127.0.0.1:8105/agents/internal-auditor/wakeup", "statutory-tax-audit-sop"},
}

// Options configures a dispatcher over the durable outbox.
type Options struct {
	Client        *http.Client
	Now           func() time.Time
	Subscriptions []Subscription
	LeaseSeconds  int
	BatchSize     int
	RetryDelay    time.Duration
}

// Orchestrator turns the durable outbox into deliveries and dispatches them
// to each subscribed agent's webhook. A failed delivery stays PENDING with
// its attempt count and a future next_attempt_at (BL-24); the store marks an
// event DISPATCHED only when every delivery for it is DISPATCHED.
type Orchestrator struct {
	store         store.Store
	client        *http.Client
	now           func() time.Time
	subscriptions []Subscription
	leaseSeconds  int
	batchSize     int
	retryDelay    time.Duration
}

func New(st store.Store, opts Options) *Orchestrator {
	o := &Orchestrator{
		store: st, client: opts.Client, now: opts.Now, subscriptions: opts.Subscriptions,
		leaseSeconds: opts.LeaseSeconds, batchSize: opts.BatchSize, retryDelay: opts.RetryDelay,
	}
	if o.client == nil {
		o.client = &http.Client{Timeout: 3 * time.Second}
	}
	if o.now == nil {
		o.now = func() time.Time { return time.Now().UTC() }
	}
	if len(o.subscriptions) == 0 {
		o.subscriptions = DefaultSubscriptions
	}
	if o.leaseSeconds <= 0 {
		o.leaseSeconds = 30
	}
	if o.batchSize <= 0 {
		o.batchSize = 100
	}
	if o.retryDelay <= 0 {
		o.retryDelay = 15 * time.Second
	}
	return o
}

func (o *Orchestrator) iso(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05") + "+00:00"
}

func (o *Orchestrator) Targets() []store.DeliveryTarget {
	out := make([]store.DeliveryTarget, 0, len(o.subscriptions))
	for _, s := range o.subscriptions {
		out = append(out, store.DeliveryTarget{SubscriptionID: s.SubscriptionID, EventType: s.EventType})
	}
	return out
}

// Ensure creates the missing per-subscriber delivery rows for all events.
func (o *Orchestrator) Ensure(ctx context.Context) error {
	_, err := o.store.EnsureDeliveries(ctx, o.Targets())
	return err
}

// DispatchReport is one dispatch pass's counters.
type DispatchReport struct {
	Claimed int
	Sent    int
	Failed  int
}

// DispatchOnce claims due deliveries, POSTs each envelope, and records the
// outcome. A non-2xx response (including HTTP 500) is a failure, never a
// dispatch.
func (o *Orchestrator) DispatchOnce(ctx context.Context) (DispatchReport, error) {
	var report DispatchReport
	if err := o.Ensure(ctx); err != nil {
		return report, err
	}
	now := o.now().UTC()
	claimed, err := o.store.ClaimDueDeliveries(ctx, o.iso(now), o.leaseSeconds, o.batchSize)
	if err != nil {
		return report, err
	}
	report.Claimed = len(claimed)
	for _, d := range claimed {
		sub := o.subscription(d.SubscriptionID)
		if sub == nil {
			// A delivery with no matching rule cannot be sent; count it as a
			// failure so it never masquerades as dispatched.
			next := o.iso(now.Add(o.retryDelay))
			if err := o.store.RecordDelivery(ctx, d.DeliveryID, d.Lease, false, "unknown subscription", o.iso(now), next); err != nil {
				return report, err
			}
			report.Failed++
			continue
		}
		if err := o.send(ctx, *sub, d); err != nil {
			next := o.iso(now.Add(o.retryDelay))
			if rerr := o.store.RecordDelivery(ctx, d.DeliveryID, d.Lease, false, err.Error(), o.iso(now), next); rerr != nil {
				return report, rerr
			}
			report.Failed++
			continue
		}
		if err := o.store.RecordDelivery(ctx, d.DeliveryID, d.Lease, true, "", o.iso(now), ""); err != nil {
			return report, err
		}
		report.Sent++
	}
	return report, nil
}

func (o *Orchestrator) subscription(id string) *Subscription {
	for i := range o.subscriptions {
		if o.subscriptions[i].SubscriptionID == id {
			return &o.subscriptions[i]
		}
	}
	return nil
}

func (o *Orchestrator) send(ctx context.Context, sub Subscription, d store.Delivery) error {
	payload := d.Payload
	if len(payload) == 0 {
		payload = []byte(`{}`)
	}
	var payloadValue any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(&payloadValue); err != nil {
		return fmt.Errorf("dispatch: payload: %w", err)
	}
	envelope := map[string]any{
		"event_id": d.EventID, "event_type": d.EventType, "entity_code": d.EntityCode,
		"aggregate_id": d.AggregateID, "target_agent": sub.AgentName,
		"target_role": sub.AgentRole, "mcp_stateless_endpoint": "http://localhost:8000/mcp",
		"recommended_mcp_action": sub.Recommended, "payload": payloadValue,
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.TargetURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("dispatch: subscriber answered HTTP %s", strconv.Itoa(resp.StatusCode))
	}
	return nil
}
