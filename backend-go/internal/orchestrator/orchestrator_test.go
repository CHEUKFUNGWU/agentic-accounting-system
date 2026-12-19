package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store/sqlite"
)

func rawOf(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func freshOutboxStore(t *testing.T, dbPath string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.New(dbPath, sqlite.Options{EvidenceDir: filepath.Join(filepath.Dir(dbPath), "attachments")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return st
}

func migrateAndSeed(t *testing.T, st store.Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := app.Seed(ctx, st, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func saveDraftWithEvent(t *testing.T, st store.Store, journalID, memo string, event *store.OutboxEvent) {
	t.Helper()
	id := journalID
	snap := voucher.Snapshot{
		"journal_id": rawOf(id), "entity_code": rawOf("AU-OPC-01"),
		"period": rawOf("2026-10"), "accounting_date": rawOf("2026-10-18"),
		"currency": rawOf("AUD"), "status": rawOf("DRAFT"),
		"source_module": rawOf("GL_MANUAL"), "memo": rawOf(memo),
		"total_debit": rawOf("200.0000"), "total_credit": rawOf("200.0000"),
		"lines": rawOf([]any{
			map[string]any{"line_number": 1, "account_code": "6100", "debit": "200.0000", "credit": "0.0000", "memo": "test"},
			map[string]any{"line_number": 2, "account_code": "1420", "debit": "0.0000", "credit": "200.0000", "memo": ""},
		}),
		"created_by_principal_key": rawOf("ap-clerk-01"), "created_by_principal_id": rawOf("eeeeeeee-eeee-eeee-eeee-eeeeeeee0003"),
	}
	cmd := store.SaveJournalCommand{Entry: snap, At: "2026-10-20T12:00:00+00:00"}
	if event != nil {
		cmd.Events = []store.OutboxEvent{*event}
	}
	if _, err := st.SaveJournal(context.Background(), cmd); err != nil {
		t.Fatalf("save draft with event: %v", err)
	}
}

// TestBL24FailedDeliveryStaysPendingAndRetries reproduces the BL-24 finding:
// a subscriber answering HTTP 500 must never mark the event DISPATCHED. It
// counts the attempt as a failed PENDING delivery, retries it on the next due
// time, and an event becomes DISPATCHED only when every delivery succeeded.
func TestBL24FailedDeliveryStaysPendingAndRetries(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	dbPath := filepath.Join(t.TempDir(), "ledger.db")
	st := freshOutboxStore(t, dbPath)
	migrateAndSeed(t, st, now)
	t.Cleanup(func() { _ = st.Close() })

	var status atomic.Int64
	status.Store(500)
	var requests atomic.Int64
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer stub.Close()

	event := store.OutboxEvent{
		EventID: "ev-bl24", EventType: "journal.posted", EntityCode: "AU-OPC-01",
		AggregateID: "jv-bl24", Payload: []byte(`{"block_index":1}`),
		CreatedAt: "2026-10-20T12:00:00+00:00",
	}
	saveDraftWithEvent(t, st, "jv-bl24", "BL-24", &event)

	clock := now
	client := &http.Client{Timeout: 2 * time.Second}
	orch := New(st, Options{
		Client: client, Now: func() time.Time { return clock },
		Subscriptions: []Subscription{{SubscriptionID: "sub-bl24", AgentName: "auditor", AgentRole: "AUDITOR_INTERNAL",
			EventType: "journal.posted", TargetURL: stub.URL + "/wakeup", Recommended: "audit"}},
		LeaseSeconds: 30, BatchSize: 10, RetryDelay: 15 * time.Second,
	})
	report, err := orch.DispatchOnce(ctx)
	if err != nil {
		t.Fatalf("dispatch first: %v", err)
	}
	if report.Failed != 1 || report.Sent != 0 || requests.Load() != 1 {
		t.Fatalf("first dispatch = %+v requests=%d, want 1 failed request", report, requests.Load())
	}
	events, err := st.RecentOutboxEvents(ctx, 10)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(events) != 1 || events[0].Status == "DISPATCHED" {
		t.Fatalf("event status after HTTP 500 = %+v, want not DISPATCHED", events)
	}
	// The failed delivery is leased/backed off: no retry is due at the same
	// clock; it becomes due after the retry delay, then succeeds.
	clock = now.Add(5 * time.Second)
	if report, err = orch.DispatchOnce(ctx); err != nil || report.Claimed != 0 {
		t.Fatalf("dispatch before retry = %+v err=%v, want no claim", report, err)
	}
	status.Store(200)
	clock = now.Add(16 * time.Second)
	if report, err = orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("dispatch retry: %v", err)
	}
	if report.Sent != 1 || requests.Load() != 2 {
		t.Fatalf("retry dispatch = %+v requests=%d, want one sent request", report, requests.Load())
	}
	events, err = st.RecentOutboxEvents(ctx, 10)
	if err != nil {
		t.Fatalf("events after success: %v", err)
	}
	if len(events) != 1 || events[0].Status != "DISPATCHED" {
		t.Fatalf("event status after retry = %+v, want DISPATCHED", events)
	}
}

// TestBL26OutboxSurvivesRestart reproduces the BL-26 finding: outbox events
// were process memory and vanished on restart. The Go outbox is committed in
// the same transaction and is still readable after closing and reopening the
// store.
func TestBL26OutboxSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	dbPath := filepath.Join(t.TempDir(), "ledger.db")
	st := freshOutboxStore(t, dbPath)
	migrateAndSeed(t, st, now)
	event := store.OutboxEvent{
		EventID: "ev-bl26", EventType: "journal.posted", EntityCode: "AU-OPC-01",
		AggregateID: "jv-bl26", Payload: []byte(`{"block_index":1}`),
		CreatedAt: "2026-10-20T12:00:00+00:00",
	}
	saveDraftWithEvent(t, st, "jv-bl26", "BL-26", &event)
	if err := st.Close(); err != nil {
		t.Fatalf("close before restart: %v", err)
	}
	reopened := freshOutboxStore(t, dbPath)
	defer reopened.Close()
	events, err := reopened.RecentOutboxEvents(ctx, 10)
	if err != nil {
		t.Fatalf("events after restart: %v", err)
	}
	if len(events) != 1 || events[0].EventID != "ev-bl26" || events[0].EventType != "journal.posted" {
		t.Fatalf("events after restart = %+v, want the committed journal.posted event", events)
	}
}
