package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// p5Sub* are subscription ids of the suite's outbox scenarios.
const (
	p5SubA = "11111111-1111-1111-1111-111111111101"
	p5SubB = "11111111-1111-1111-1111-111111111102"
	p5SubC = "11111111-1111-1111-1111-111111111103"
)

// p5Emit stores one event through set_reporting_status (the cheapest command
// that enlists an event). Its payload carries json.dumps' spacing on purpose:
// a stored payload must come back byte for byte.
func p5Emit(t *testing.T, st store.Store, eventID, eventType, createdAt string) {
	t.Helper()
	err := st.SetReportingStatus(context.Background(), "E1", "READY", &store.OutboxEvent{
		EventID: eventID, EventType: eventType, EntityCode: "E1", AggregateID: "E1-STATUS",
		Payload: []byte(fmt.Sprintf(`{"id": "%s"}`, eventID)), CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatalf("emit %s: %v", eventID, err)
	}
}

func p5Events(t *testing.T, st store.Store) []store.OutboxEventRow {
	t.Helper()
	events, err := st.RecentOutboxEvents(context.Background(), 1000)
	if err != nil {
		t.Fatalf("recent outbox events: %v", err)
	}
	return events
}

func p5EventRow(t *testing.T, st store.Store, eventID string) store.OutboxEventRow {
	t.Helper()
	for _, e := range p5Events(t, st) {
		if e.EventID == eventID {
			return e
		}
	}
	t.Fatalf("event %s is not stored", eventID)
	return store.OutboxEventRow{}
}

func p5EventIDs(events []store.OutboxEventRow) []string {
	ids := make([]string, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.EventID)
	}
	return ids
}

func p5Plus(t *testing.T, iso string, seconds int64) string {
	t.Helper()
	out, err := store.AddSeconds(iso, seconds)
	if err != nil {
		t.Fatalf("AddSeconds(%q, %d): %v", iso, seconds, err)
	}
	return out
}

func p5Claim(t *testing.T, st store.Store, now string, leaseSeconds, limit int) []store.Delivery {
	t.Helper()
	got, err := st.ClaimDueDeliveries(context.Background(), now, leaseSeconds, limit)
	if err != nil {
		t.Fatalf("claim at %s: %v", now, err)
	}
	for _, d := range got {
		if d.DeliveryID == "" || d.EventID == "" || d.SubscriptionID == "" || d.EventType == "" {
			t.Fatalf("a claimed delivery is incomplete: %+v", d)
		}
		if !bytes.Equal(d.EventPayload, d.Payload) {
			t.Fatalf("delivery %s: EventPayload and Payload diverge", d.DeliveryID)
		}
	}
	return got
}

func p5BySub(deliveries []store.Delivery, subscriptionID string) *store.Delivery {
	for i := range deliveries {
		if deliveries[i].SubscriptionID == subscriptionID {
			return &deliveries[i]
		}
	}
	return nil
}

func testP5OutboxEnlistment(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	at := "2026-10-20T12:00:00+00:00"
	at1 := "2026-10-20T12:00:01+00:00"

	// SaveJournal enlists its events in the journal's own transaction: an
	// event with no id gets one, an event with no CreatedAt takes the
	// command's clock, and the payload is stored byte for byte.
	spaced := `{"reviewer": "cpa-griffin", "note": "R&D <provision>"}`
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-O1", "E1", "2026-10-15", "AUD", "10.0000"), At: at,
		Events: []store.OutboxEvent{
			{EventType: "proposal.pending_checker", EntityCode: "E1", AggregateID: "JV-O1", Payload: []byte(spaced)},
			{EventID: "ev-o1b", EventType: "proposal.logged", EntityCode: "E1", AggregateID: "JV-O1",
				Payload: []byte(`{}`), CreatedAt: "2026-10-20T12:00:00.500000+00:00"},
		},
	}); err != nil {
		t.Fatalf("save with events: %v", err)
	}
	events := p5Events(t, st)
	if len(events) != 2 {
		t.Fatalf("events after the save = %d, want 2", len(events))
	}
	first, second := events[1], events[0]
	if len(first.EventID) != 36 {
		t.Fatalf("an event stored without an id came back as %q, want a generated one", first.EventID)
	}
	if first.EventType != "proposal.pending_checker" || first.EntityCode != "E1" || first.AggregateID != "JV-O1" ||
		first.Status != store.OutboxPending || first.CreatedAt != at || string(first.Payload) != spaced {
		t.Fatalf("enlisted event = %+v, want the given fields, the command's clock and the payload verbatim", first)
	}
	// Newest first; microseconds survive the round trip on both dialects, in
	// the tz-aware form the reference's outbox events take.
	if second.EventID != "ev-o1b" || second.CreatedAt != "2026-10-20T12:00:00.500000+00:00" || string(second.Payload) != "{}" {
		t.Fatalf("second enlisted event = %+v", second)
	}

	// A refused save writes no event: they share the journal's transaction.
	stale := draftSnapshot("JV-O1", "E1", "2026-10-15", "AUD", "10.0000")
	stale["revision"] = rawOf(7)
	_, err := st.SaveJournal(ctx, store.SaveJournalCommand{Entry: stale, At: at,
		Events: []store.OutboxEvent{{EventID: "ev-stale", EventType: "proposal.logged", EntityCode: "E1", Payload: []byte(`{}`)}}})
	if store.KindOf(err) != posting.KindVoucherRevisionConflict {
		t.Fatalf("stale save: %v, want VOUCHER_REVISION_CONFLICT", err)
	}
	if events = p5Events(t, st); len(events) != 2 {
		t.Fatalf("a refused save left %d events, want 2", len(events))
	}

	// PostVoucher writes the caller's events and, when PostedEventBy is set,
	// the reference's journal.posted event after the seal.
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-O2", "E1", "2026-10-16", "AUD", "20.0000"), At: at}); err != nil {
		t.Fatalf("save JV-O2: %v", err)
	}
	sealed, err := st.PostVoucher(ctx, store.PostVoucherCommand{
		JournalID: "JV-O2", Submitted: mustReload(t, st, "JV-O2"), Approver: approver, PostedAt: at1,
		PostedEventBy: "cpa-griffin",
		Events: []store.OutboxEvent{{EventID: "ev-o2", EventType: "proposal.approved", EntityCode: "E1",
			AggregateID: "JV-O2", Payload: []byte(`{"by":"cpa-griffin"}`)}},
	})
	if err != nil {
		t.Fatalf("post JV-O2: %v", err)
	}
	if sealed.EntryHash == "" || sealed.BlockIndex < 1 || sealed.Columns == "" {
		t.Fatalf("seal = %+v, want a hash, a block index and the columns", sealed)
	}
	events = p5Events(t, st)
	if len(events) != 4 {
		t.Fatalf("events after the posting = %d, want 4", len(events))
	}
	// The payload is pinned against bytes built here, not with the store's
	// own builder: the reference's four keys in its order, block_index a
	// JSON number.
	wantPayload := `{"posted_by":"cpa-griffin","entry_hash":` + strconv.Quote(sealed.EntryHash) +
		`,"block_index":` + strconv.FormatInt(sealed.BlockIndex, 10) +
		`,"trial_balance_columns":` + strconv.Quote(sealed.Columns) + `}`
	posted := events[0]
	if posted.EventType != "journal.posted" || posted.EntityCode != "E1" || posted.AggregateID != "JV-O2" ||
		posted.Status != store.OutboxPending || posted.CreatedAt != at1 || len(posted.EventID) != 36 ||
		string(posted.Payload) != wantPayload {
		t.Fatalf("journal.posted event = %+v\nwant payload %s", posted, wantPayload)
	}
	if events[1].EventID != "ev-o2" || events[1].CreatedAt != at1 || string(events[1].Payload) != `{"by":"cpa-griffin"}` {
		t.Fatalf("the posting's enlisted event = %+v", events[1])
	}
	if events[2].EventID != "ev-o1b" || events[3].EventType != "proposal.pending_checker" {
		t.Fatalf("older events = %v %v, want ev-o1b then JV-O1's event", events[2], events[3])
	}

	// A refused posting writes no event, journal.posted included.
	_, err = st.PostVoucher(ctx, store.PostVoucherCommand{
		JournalID: "JV-O2", Submitted: mustReload(t, st, "JV-O2"), Approver: approver, PostedAt: at1,
		PostedEventBy: "cpa-griffin",
		Events:        []store.OutboxEvent{{EventID: "ev-refused", EventType: "proposal.approved", EntityCode: "E1", Payload: []byte(`{}`)}}})
	if store.KindOf(err) != posting.KindCannotPost {
		t.Fatalf("second posting: %v, want CANNOT_POST", err)
	}
	if events = p5Events(t, st); len(events) != 4 {
		t.Fatalf("a refused posting left %d events, want 4", len(events))
	}

	// PostedEventBy empty: the caller's events only — no journal.posted.
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-O3", "E1", "2026-10-17", "AUD", "30.0000"), At: at}); err != nil {
		t.Fatalf("save JV-O3: %v", err)
	}
	if _, err := st.PostVoucher(ctx, store.PostVoucherCommand{
		JournalID: "JV-O3", Submitted: mustReload(t, st, "JV-O3"), Approver: approver, PostedAt: at1,
		Events: []store.OutboxEvent{{EventID: "ev-o3", EventType: "proposal.approved", EntityCode: "E1",
			AggregateID: "JV-O3", Payload: []byte(`{"by":"cpa-griffin"}`), CreatedAt: "2026-10-20T12:00:03.500000+00:00"}},
	}); err != nil {
		t.Fatalf("post JV-O3: %v", err)
	}
	events = p5Events(t, st)
	postedCount := 0
	for _, e := range events {
		if e.EventType == "journal.posted" {
			postedCount++
		}
	}
	if len(events) != 5 || postedCount != 1 || events[0].EventID != "ev-o3" ||
		events[0].CreatedAt != "2026-10-20T12:00:03.500000+00:00" {
		t.Fatalf("after posting without PostedEventBy: %d events (%d journal.posted), newest %+v", len(events), postedCount, events[0])
	}

	// An event that cannot be stored refuses the whole command: nothing is
	// written, the journal included. An event is never dropped silently.
	_, err = st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-O4", "E1", "2026-10-18", "AUD", "40.0000"), At: at,
		Events: []store.OutboxEvent{{EventID: "ev-bad", EventType: "proposal.logged", EntityCode: "E1",
			Payload: []byte(`{not json`)}}})
	if store.KindOf(err) != store.KindOutboxPayloadInvalid {
		t.Fatalf("save with an undurable event: %v, want OUTBOX_PAYLOAD_INVALID", err)
	}
	if _, err := st.Journal(ctx, "JV-O4"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("the journal of a refused save: %v, want VOUCHER_NOT_FOUND", err)
	}
	if events = p5Events(t, st); len(events) != 5 {
		t.Fatalf("a refused save left %d events, want 5", len(events))
	}
}

// testP5OutboxDeliveryLifecycle pins the dispatcher's half of the outbox
// (§3.4): the claim's lease, RecordDelivery's two outcomes, the retry
// schedule, exhaustion at the fifth failure, and the event status derived
// from a delivery report.
func testP5OutboxDeliveryLifecycle(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	at := "2026-10-20T12:00:00+00:00"
	p5Emit(t, st, "ev-1", "journal.posted", at)
	p5Emit(t, st, "ev-2", "invoice.received", at)

	// Two subscriptions take journal.posted: one delivery each per event.
	// invoice.received has none: its event stays PENDING, with no delivery.
	targets := []store.DeliveryTarget{{SubscriptionID: p5SubA, EventType: "journal.posted"},
		{SubscriptionID: p5SubB, EventType: "journal.posted"}}
	n, err := st.EnsureDeliveries(ctx, targets)
	if err != nil || n != 2 {
		t.Fatalf("ensure = %d (err %v), want 2 deliveries", n, err)
	}
	if got := p5EventRow(t, st, "ev-1").Status; got != store.OutboxPending {
		t.Fatalf("ev-1 status = %s, want PENDING while its deliveries are undelivered", got)
	}

	// The claim returns the delivery joined with its event, and leases it.
	got := p5Claim(t, st, "2026-10-20T12:00:10+00:00", 60, 10)
	if len(got) != 2 {
		t.Fatalf("claim = %d rows, want 2", len(got))
	}
	bySub := map[string]store.Delivery{}
	for _, d := range got {
		if d.EventID != "ev-1" || d.EventType != "journal.posted" || d.EntityCode != "E1" || d.AggregateID != "E1-STATUS" {
			t.Fatalf("claimed delivery = %+v, want ev-1's envelope", d)
		}
		if string(d.Payload) != `{"id": "ev-1"}` {
			t.Fatalf("delivery payload = %s, want the stored bytes verbatim", d.Payload)
		}
		bySub[d.SubscriptionID] = d
	}
	if len(bySub) != 2 || bySub[p5SubA].DeliveryID == "" || bySub[p5SubB].DeliveryID == "" {
		t.Fatalf("claim covers subscriptions %v, want %s and %s", bySub, p5SubA, p5SubB)
	}

	// Delivered: DISPATCHED. The event follows its LAST delivery.
	if err := st.RecordDelivery(ctx, bySub[p5SubA].DeliveryID, bySub[p5SubA].Lease, true, "", "2026-10-20T12:00:11+00:00", ""); err != nil {
		t.Fatalf("record delivery: %v", err)
	}
	if got := p5EventRow(t, st, "ev-1").Status; got != store.OutboxPending {
		t.Fatalf("ev-1 status = %s, want PENDING with one delivery still outstanding", got)
	}
	if err := st.RecordDelivery(ctx, bySub[p5SubB].DeliveryID, bySub[p5SubB].Lease, true, "", "2026-10-20T12:00:12+00:00", ""); err != nil {
		t.Fatalf("record delivery: %v", err)
	}
	if got := p5EventRow(t, st, "ev-1").Status; got != store.OutboxDispatched {
		t.Fatalf("ev-1 status = %s, want DISPATCHED once every delivery is", got)
	}
	if got := p5EventRow(t, st, "ev-2").Status; got != store.OutboxPending {
		t.Fatalf("ev-2 status = %s, want PENDING: an event nobody subscribes to is never dispatched", got)
	}

	// A report on a delivery that is no longer PENDING (a superseded lease)
	// is a no-op: a settled delivery is never re-queued.
	if err := st.RecordDelivery(ctx, bySub[p5SubA].DeliveryID, bySub[p5SubA].Lease, false, "late failure",
		"2026-10-20T12:00:13+00:00", "2026-10-20T12:00:30+00:00"); err != nil {
		t.Fatalf("late failure on a settled delivery: %v, want a no-op", err)
	}
	if got := p5EventRow(t, st, "ev-1").Status; got != store.OutboxDispatched {
		t.Fatalf("ev-1 status = %s after a late report, want DISPATCHED unchanged", got)
	}

	// A failed delivery waits for exactly next_attempt_at, counts the
	// attempt, and gives up on the fifth. The error text may exceed the
	// column's width (500 characters, not bytes).
	p5Emit(t, st, "ev-3", "journal.posted", at)
	if n, err := st.EnsureDeliveries(ctx, targets); err != nil || n != 2 {
		t.Fatalf("ensure ev-3 = %d (err %v), want 2", n, err)
	}
	base := "2026-10-20T12:01:00+00:00"
	for attempt := 1; attempt <= 5; attempt++ {
		now := p5Plus(t, base, int64(attempt-1)*10)
		if attempt > 1 {
			if early := p5Claim(t, st, p5Plus(t, now, -1), 60, 10); p5BySub(early, p5SubA) != nil {
				t.Fatalf("attempt %d: the failed delivery was due one second BEFORE its next_attempt_at", attempt)
			}
		}
		claimed := p5Claim(t, st, now, 60, 10)
		row := p5BySub(claimed, p5SubA)
		if row == nil {
			t.Fatalf("attempt %d: subscription %s not claimed (%d rows)", attempt, p5SubA, len(claimed))
		}
		next := p5Plus(t, base, int64(attempt)*10)
		if err := st.RecordDelivery(ctx, row.DeliveryID, row.Lease, false, strings.Repeat("錯", 600), now, next); err != nil {
			t.Fatalf("attempt %d: record failure: %v", attempt, err)
		}
		want := store.OutboxPending
		if attempt == 5 {
			want = store.OutboxFailed
		}
		if got := p5EventRow(t, st, "ev-3").Status; got != want {
			t.Fatalf("ev-3 status after failed attempt %d = %s, want %s", attempt, got, want)
		}
	}

	// FAILED outranks DISPATCHED: delivering the other copy clears nothing.
	late := p5Claim(t, st, p5Plus(t, base, 100), 60, 10)
	if len(late) != 1 || late[0].SubscriptionID != p5SubB || late[0].EventID != "ev-3" {
		t.Fatalf("claim for %s = %+v, want exactly ev-3's delivery", p5SubB, late)
	}
	if err := st.RecordDelivery(ctx, late[0].DeliveryID, late[0].Lease, true, "", p5Plus(t, base, 101), ""); err != nil {
		t.Fatalf("record delivery: %v", err)
	}
	if got := p5EventRow(t, st, "ev-3").Status; got != store.OutboxFailed {
		t.Fatalf("ev-3 status = %s, want FAILED to survive the other delivery's success", got)
	}
	// A FAILED delivery is never retried; nothing here is due again.
	if got := p5Claim(t, st, "2030-01-01T00:00:00+00:00", 60, 10); len(got) != 0 {
		t.Fatalf("claim long after = %d rows, want 0: %v", len(got), p5DeliveryIDs(got))
	}
}

func p5DeliveryIDs(deliveries []store.Delivery) []string {
	ids := make([]string, 0, len(deliveries))
	for _, d := range deliveries {
		ids = append(ids, d.DeliveryID)
	}
	return ids
}

// p5ClaimConcurrent runs two claims at the same instant.
func p5ClaimConcurrent(t *testing.T, st store.Store, now string, leaseSeconds, limit int) ([]store.Delivery, []store.Delivery) {
	t.Helper()
	start := make(chan struct{})
	out := make([][]store.Delivery, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			out[i], errs[i] = st.ClaimDueDeliveries(context.Background(), now, leaseSeconds, limit)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent claim %d: %v", i, err)
		}
	}
	return out[0], out[1]
}

// testP5OutboxClaimRace pins the dispatcher under concurrency and
// EnsureDeliveries' insert-if-absent: two workers never hold the same
// delivery, together they take everything that is due, and nothing is due
// again before its lease ends.
func testP5OutboxClaimRace(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	for i := 0; i < 12; i++ {
		p5Emit(t, st, fmt.Sprintf("ev-j%02d", i), "journal.posted", p5At)
	}
	p5Emit(t, st, "ev-r0", "proposal.rejected", p5At)
	p5Emit(t, st, "ev-r1", "proposal.rejected", p5At)
	p5Emit(t, st, "ev-i0", "invoice.received", p5At)

	// A subscription takes every stored event of its type.
	targets := []store.DeliveryTarget{{SubscriptionID: p5SubA, EventType: "journal.posted"},
		{SubscriptionID: p5SubB, EventType: "proposal.rejected"}}
	if n, err := st.EnsureDeliveries(ctx, targets); err != nil || n != 14 {
		t.Fatalf("ensure = %d (err %v), want 14 deliveries (12 + 2)", n, err)
	}
	// Insert-if-absent: a second run creates nothing.
	if n, err := st.EnsureDeliveries(ctx, targets); err != nil || n != 0 {
		t.Fatalf("second ensure = %d (err %v), want 0", n, err)
	}
	if n, err := st.EnsureDeliveries(ctx, nil); err != nil || n != 0 {
		t.Fatalf("ensure with no targets = %d (err %v), want 0", n, err)
	}
	// A later subscription receives the whole backlog of its type.
	third := []store.DeliveryTarget{{SubscriptionID: p5SubC, EventType: "journal.posted"}}
	if n, err := st.EnsureDeliveries(ctx, third); err != nil || n != 12 {
		t.Fatalf("ensure for a third subscription = %d (err %v), want 12", n, err)
	}
	// An event stored after a run is picked up by the next one.
	p5Emit(t, st, "ev-j99", "journal.posted", p5At)
	if n, err := st.EnsureDeliveries(ctx, targets); err != nil || n != 1 {
		t.Fatalf("ensure after a new event = %d (err %v), want 1", n, err)
	}
	if n, err := st.EnsureDeliveries(ctx, third); err != nil || n != 1 {
		t.Fatalf("ensure after a new event (third) = %d (err %v), want 1", n, err)
	}
	const total = 28 // 13 journal.posted x 2 subscriptions + 2 proposal.rejected

	// Two workers claim at once with room for 10 each: disjoint sets.
	now := "2026-10-20T12:05:00+00:00"
	a, b := p5ClaimConcurrent(t, st, now, 60, 10)
	if len(a) != 10 || len(b) != 10 {
		t.Fatalf("concurrent claims took %d and %d rows, want 10 and 10", len(a), len(b))
	}
	seen := map[string]bool{}
	for _, d := range append(append([]store.Delivery{}, a...), b...) {
		if seen[d.DeliveryID] {
			t.Fatalf("delivery %s was handed to both workers", d.DeliveryID)
		}
		seen[d.DeliveryID] = true
	}
	// The rest is still claimable; then nothing is, until the leases end.
	rest := p5Claim(t, st, now, 60, 100)
	if len(rest) != total-20 {
		t.Fatalf("claim for the remainder = %d rows, want %d", len(rest), total-20)
	}
	for _, d := range rest {
		if seen[d.DeliveryID] {
			t.Fatalf("delivery %s was handed out twice", d.DeliveryID)
		}
		seen[d.DeliveryID] = true
	}
	if len(seen) != total {
		t.Fatalf("%d distinct deliveries were handed out, want %d", len(seen), total)
	}
	if again := p5Claim(t, st, now, 60, 100); len(again) != 0 {
		t.Fatalf("claim inside the lease = %d rows, want 0", len(again))
	}
	// At the lease's end every undelivered row is due again.
	all := p5Claim(t, st, p5Plus(t, now, 60), 60, 100)
	if len(all) != total {
		t.Fatalf("claim at the lease's end = %d rows, want %d", len(all), total)
	}
	for _, id := range p5DeliveryIDs(all) {
		if !seen[id] {
			t.Fatalf("delivery %s appeared that no earlier claim held", id)
		}
	}
}

// testP5OutboxRecentOrder pins the events endpoint's list: newest first,
// insertion order among equals, the limit and its default, and the REST
// dict each row renders as.
func testP5OutboxRecentOrder(t *testing.T, newStore func(t *testing.T) store.Store) {
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	for i := 1; i <= 5; i++ {
		p5Emit(t, st, fmt.Sprintf("ev-o%d", i), "journal.posted", p5At)
	}
	p5Emit(t, st, "ev-late", "journal.posted", p5Plus(t, p5At, 1))
	p5Emit(t, st, "ev-early", "journal.posted", p5Plus(t, p5At, -1))

	want := []string{"ev-late", "ev-o5", "ev-o4", "ev-o3", "ev-o2", "ev-o1", "ev-early"}
	if got := p5EventIDs(p5Events(t, st)); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order = %v, want %v (newest first, insertion order among equals)", got, want)
	}
	if got := p5EventIDs(mustRecent(t, st, 2)); strings.Join(got, ",") != "ev-late,ev-o5" {
		t.Fatalf("limit 2 = %v", got)
	}
	// A non-positive limit is the endpoint's default (the newest 100).
	for _, limit := range []int{0, -1} {
		if got := mustRecent(t, st, limit); len(got) != 7 {
			t.Fatalf("limit %d returned %d rows, want all 7", limit, len(got))
		}
	}
	// The REST dict (main.py get_journals' recent_outbox_events): the
	// reference's key order, compact — the stored payload (json.dumps'
	// spacing and all) is rendered as FastAPI renders the parsed dict.
	wire, err := p5EventRow(t, st, "ev-late").MarshalJSON()
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	wantWire := `{"event_id":"ev-late","event_type":"journal.posted","entity_code":"E1","aggregate_id":"E1-STATUS",` +
		`"status":"PENDING","created_at":"2026-10-20T12:00:01+00:00","payload":{"id":"ev-late"}}`
	if string(wire) != wantWire {
		t.Fatalf("REST form:\n got %s\nwant %s", wire, wantWire)
	}
}

func mustRecent(t *testing.T, st store.Store, limit int) []store.OutboxEventRow {
	t.Helper()
	events, err := st.RecentOutboxEvents(context.Background(), limit)
	if err != nil {
		t.Fatalf("recent outbox events(%d): %v", limit, err)
	}
	return events
}

// testP5OutboxArguments pins the dispatcher API's refusals. The store has no
// clock: a failed delivery's next attempt and a claim's lease and bound are
// the caller's to supply.
func testP5OutboxArguments(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)
	at := p5At

	if events, err := st.RecentOutboxEvents(ctx, 10); err != nil || events == nil || len(events) != 0 {
		t.Fatalf("events on a fresh store = %v (err %v), want an empty list", events, err)
	}
	if err := st.RecordDelivery(ctx, "no-such-delivery", "", true, "", at, ""); store.KindOf(err) != store.KindDeliveryNotFound {
		t.Fatalf("record on an unknown delivery: %v, want DELIVERY_NOT_FOUND", err)
	}
	if err := st.RecordDelivery(ctx, "no-such-delivery", "", false, "boom", at, ""); err == nil {
		t.Fatal("a failed delivery with no next_attempt_at was recorded")
	}
	if _, err := st.ClaimDueDeliveries(ctx, at, 0, 10); err == nil {
		t.Fatal("a claim without a lease was accepted")
	}
	if _, err := st.ClaimDueDeliveries(ctx, at, 60, 0); err == nil {
		t.Fatal("a claim with no bound was accepted")
	}
	if _, err := st.ClaimDueDeliveries(ctx, "not a timestamp", 60, 10); err == nil {
		t.Fatal("a claim at a non-timestamp was accepted")
	}
	if _, err := st.EnsureDeliveries(ctx, []store.DeliveryTarget{{SubscriptionID: p5SubA}}); err == nil {
		t.Fatal("a target with no event type was accepted")
	}
	if _, err := st.EnsureDeliveries(ctx, []store.DeliveryTarget{{EventType: "journal.posted"}}); err == nil {
		t.Fatal("a target with no subscription was accepted")
	}
}

// testP5OutboxHelpers pins the pure helpers the outbox types carry — the
// canonical payload bytes, the REST form, the stored-payload rules and the
// ISO arithmetic the dispatcher does. No store: they are the same for both
// adapters.
func testP5OutboxHelpers(t *testing.T) {
	// The journal.posted payload: the reference's keys in its order,
	// compact, block_index a JSON number, no HTML escaping.
	got, err := store.PostedEventPayload("cpa-griffin", "9f2c", 1, "period_op")
	if err != nil || string(got) != `{"posted_by":"cpa-griffin","entry_hash":"9f2c","block_index":1,"trial_balance_columns":"period_op"}` {
		t.Fatalf("PostedEventPayload = %s (err %v)", got, err)
	}
	got, err = store.PostedEventPayload("R&D <controller>", "h", 407, "")
	if err != nil || string(got) != `{"posted_by":"R&D <controller>","entry_hash":"h","block_index":407,"trial_balance_columns":""}` {
		t.Fatalf("PostedEventPayload = %s (err %v), want the text unescaped and the index a number", got, err)
	}

	// The REST dict; the payload is compacted in place, key order kept.
	row := store.OutboxEventRow{OutboxEvent: store.OutboxEvent{EventID: "ev-1", EventType: "journal.posted",
		EntityCode: "E1", AggregateID: "JV-1", CreatedAt: "2026-10-20T12:00:00+00:00",
		Payload: []byte(`{ "b": 1, "a": [ true, null, "R&D <x>", { "k": "v" } ] }`)}, Status: "PENDING"}
	want := `{"event_id":"ev-1","event_type":"journal.posted","entity_code":"E1","aggregate_id":"JV-1","status":"PENDING",` +
		`"created_at":"2026-10-20T12:00:00+00:00","payload":{"b":1,"a":[true,null,"R&D <x>",{"k":"v"}]}}`
	wire, err := row.MarshalJSON()
	if err != nil || string(wire) != want {
		t.Fatalf("REST form = %s (err %v)\nwant %s", wire, err, want)
	}
	// The same bytes through the encoder a response writer uses
	// (SetEscapeHTML(false), the MCP registry's). A plain json.Marshal would
	// re-escape <, > and & inside ANY custom marshaler's output — a property
	// of encoding/json, which is why the reference form never goes through
	// one.
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(row); err != nil || !bytes.Equal(bytes.TrimRight(out.Bytes(), "\n"), []byte(want)) {
		t.Fatalf("REST form through an encoder = %s (err %v)\nwant %s", out.Bytes(), err, wire)
	}
	row.Payload = nil
	if wire, err = row.MarshalJSON(); err != nil || !bytes.HasSuffix(wire, []byte(`,"payload":{}}`)) {
		t.Fatalf("REST form of an empty payload = %s (err %v), want the reference's {}", wire, err)
	}
	row.Payload = []byte(`{not json`)
	if _, err = row.MarshalJSON(); err == nil {
		t.Fatal("a row whose payload is not JSON was rendered")
	}

	// CompactJSON: FastAPI's encoding — key order and number tokens kept.
	if got, err = store.CompactJSON([]byte("{ \"z\": 1, \"a\": [ 1.50, \"x\" ] }")); err != nil ||
		string(got) != `{"z":1,"a":[1.50,"x"]}` {
		t.Fatalf("CompactJSON = %s (err %v)", got, err)
	}
	if _, err = store.CompactJSON([]byte(`{`)); err == nil {
		t.Fatal("CompactJSON accepted invalid JSON")
	}

	// OutboxPayload: verbatim, {} for an empty one, refused when not JSON.
	if got, err = store.OutboxPayload(nil); err != nil || string(got) != "{}" {
		t.Fatalf("OutboxPayload(nil) = %s (err %v)", got, err)
	}
	if got, err = store.OutboxPayload([]byte(" \n")); err != nil || string(got) != "{}" {
		t.Fatalf("OutboxPayload(blank) = %s (err %v)", got, err)
	}
	if got, err = store.OutboxPayload([]byte(`{ "a": 1 }`)); err != nil || string(got) != `{ "a": 1 }` {
		t.Fatalf("OutboxPayload = %s (err %v), want the bytes verbatim", got, err)
	}
	if _, err = store.OutboxPayload([]byte(`{not json`)); store.KindOf(err) != store.KindOutboxPayloadInvalid {
		t.Fatalf("OutboxPayload(not JSON) = %v, want OUTBOX_PAYLOAD_INVALID", err)
	}

	// OutboxISO: datetime.now(timezone.utc).isoformat() — tz-aware UTC,
	// microseconds only when nonzero, whatever zone it was stored in.
	identity := func(s string) (string, error) { return s, nil }
	for in, want := range map[string]string{
		"2026-10-20T12:00:00":        "2026-10-20T12:00:00+00:00",
		"2026-10-20T12:00:00.500000": "2026-10-20T12:00:00.500000+00:00",
		"2026-10-20T12:00:00.000000": "2026-10-20T12:00:00+00:00",
		"2026-10-20T20:00:00+08:00":  "2026-10-20T12:00:00+00:00",
	} {
		if iso, err := store.OutboxISO(in, identity); err != nil || iso != want {
			t.Fatalf("OutboxISO(%q) = %q (err %v), want %q", in, iso, err, want)
		}
	}
	// … through each adapter's own stored-timestamp reader: the same wire
	// string from the SQLite DATETIME form and from PostgreSQL's timestamptz
	// text form.
	for _, c := range []struct {
		stored string
		read   func(string) (string, error)
	}{
		{"2026-10-20 12:00:00.250000", store.SQLiteToISO},
		{"2026-10-20 12:00:00.250000+00", store.PGToISO},
	} {
		if iso, err := store.OutboxISO(c.stored, c.read); err != nil || iso != "2026-10-20T12:00:00.250000+00:00" {
			t.Fatalf("OutboxISO(%q) = %q (err %v), want 2026-10-20T12:00:00.250000+00:00", c.stored, iso, err)
		}
	}
	if _, err = store.OutboxISO("not a timestamp", identity); err == nil {
		t.Fatal("OutboxISO accepted a non-timestamp")
	}
	failing := func(string) (string, error) { return "", errors.New("boom") }
	if _, err = store.OutboxISO("2026-10-20T12:00:00", failing); err == nil {
		t.Fatal("OutboxISO swallowed the reader's error")
	}

	// AddSeconds: the dispatcher's clock arithmetic, in the same form.
	for _, c := range []struct {
		iso, want string
		seconds   int64
	}{
		{"2026-10-20T12:00:00+00:00", "2026-10-20T12:01:00+00:00", 60},
		{"2026-10-20T12:00:00.500000+00:00", "2026-10-20T11:58:30.500000+00:00", -90},
		{"2026-10-20T12:00:00Z", "2026-10-23T12:00:00+00:00", 3 * 86400},
		{"2026-12-31T23:59:59+00:00", "2027-01-01T00:00:00+00:00", 1},
	} {
		if moved, err := store.AddSeconds(c.iso, c.seconds); err != nil || moved != c.want {
			t.Fatalf("AddSeconds(%q, %d) = %q (err %v), want %q", c.iso, c.seconds, moved, err, c.want)
		}
	}
	if _, err = store.AddSeconds("not a timestamp", 1); err == nil {
		t.Fatal("AddSeconds accepted a non-timestamp")
	}

	// ClipRunes counts characters, the rule of the VARCHAR(n) columns.
	if store.ClipRunes("short", 10) != "short" || store.ClipRunes("abcdefgh", 3) != "abc" ||
		store.ClipRunes("錯誤錯誤錯", 4) != "錯誤錯誤" {
		t.Fatalf("ClipRunes = %q %q %q, want short / abc / 錯誤錯誤",
			store.ClipRunes("short", 10), store.ClipRunes("abcdefgh", 3), store.ClipRunes("錯誤錯誤錯", 4))
	}

	// TaxCodeRow: upsert_tax_code's model after its or-chains.
	fresh := store.TaxCodeRow(nil, "E1", store.TaxCode{TaxCode: " au_gst_10 ", Rate: "0.100000"})
	if fresh.EntityCode != "E1" || fresh.TaxCodeID != "E1:AU_GST_10" || fresh.TaxCode != "AU_GST_10" ||
		fresh.Description != "AU_GST_10" || fresh.TaxMechanism != "VAT_GST_CREDIT" || fresh.Rate != "0.100000" ||
		fresh.RecoverablePct != "1.0000" || fresh.StatutoryReturnBox != "" || fresh.TaxAccountCode != nil || fresh.Jurisdiction != "" {
		t.Fatalf("a new tax code row = %+v, want the or-chain defaults", fresh)
	}
	existing := store.TaxCode{Jurisdiction: "AU", Description: "GST 10%", TaxMechanism: "VAT_GST_CREDIT",
		Rate: "0.100000", RecoverablePct: "1.0000", TaxAccountCode: strPtr("2210")}
	updated := store.TaxCodeRow(&existing, "E1", store.TaxCode{TaxCode: "au_gst_10"})
	if updated.Jurisdiction != "AU" || updated.Description != "GST 10%" || updated.Rate != "0.100000" ||
		updated.TaxMechanism != "VAT_GST_CREDIT" || updated.RecoverablePct != "1.0000" ||
		updated.TaxAccountCode == nil || *updated.TaxAccountCode != "2210" {
		t.Fatalf("an updated tax code row = %+v, want the stored values kept (jurisdiction included)", updated)
	}

	// The legacy records' decoders: every key the reference reads must be
	// present and a string; created_at falls back to the caller's clock.
	split := `{"journal_id": "J1", "entity_code": "E1", "description": "R&D", "gross_amount": "100.0000", ` +
		`"business_use_pct": "50%", "business_expense_debit": "50.0000", "recoverable_tax_debit": "5.0000", ` +
		`"personal_amount": "45.0000", "evidence_uri": "s3://vault/x.pdf", "created_by": "ap-clerk", "extra": 1}`
	decoded, err := store.DecodePersonalSplit([]byte(split))
	if err != nil || decoded.JournalID != "J1" || decoded.Description != "R&D" || decoded.EvidenceURI != "s3://vault/x.pdf" || decoded.CreatedBy != "ap-clerk" {
		t.Fatalf("DecodePersonalSplit = %+v (err %v)", decoded, err)
	}
	if _, err = store.DecodePersonalSplit([]byte(strings.Replace(split, `"created_by": "ap-clerk", `, "", 1))); err == nil {
		t.Fatal("a split without created_by decoded")
	}
	if _, err = store.DecodePersonalSplit([]byte(strings.Replace(split, `"100.0000"`, `100`, 1))); err == nil {
		t.Fatal("a split with a numeric gross_amount decoded")
	}
	if _, err = store.DecodePersonalSplit([]byte(`[]`)); err == nil {
		t.Fatal("a non-object decoded as a split")
	}
	aje := `{"aje_id": "A1", "entity_code": "E1", "debit_account_code": "6100", "credit_account_code": "2110", ` +
		`"amount": "1800.0000", "statement_ref": "AP", "memo": "m", "owner_position": null`
	decodedAje, err := store.DecodeCustomAJE([]byte(aje+`}`), p5At)
	if err != nil || decodedAje.AJEID != "A1" || decodedAje.CreatedAt != p5At {
		t.Fatalf("DecodeCustomAJE without created_at = %+v (err %v), want the caller's clock", decodedAje, err)
	}
	decodedAje, err = store.DecodeCustomAJE([]byte(aje+`, "created_at": "2026-10-20T11:00:00.500000+00:00"}`), p5At)
	if err != nil || decodedAje.CreatedAt != "2026-10-20T11:00:00.500000+00:00" {
		t.Fatalf("DecodeCustomAJE with created_at = %+v (err %v), want the record's verbatim", decodedAje, err)
	}
	decodedAje, err = store.DecodeCustomAJE([]byte(aje+`, "created_at": null}`), p5At)
	if err != nil || decodedAje.CreatedAt != p5At {
		t.Fatalf("DecodeCustomAJE with a null created_at = %+v (err %v), want the caller's clock", decodedAje, err)
	}
	if _, err = store.DecodeCustomAJE([]byte(strings.Replace(aje, `"memo": "m", `, "", 1)+`}`), p5At); err == nil {
		t.Fatal("an AJE without memo decoded")
	}
}

// DraftSnapshot is draftSnapshot for the adapters' own test files (package
// sqlite, package pgx), which cannot reach the suite's unexported helpers.
func DraftSnapshot(journalID, entity, date, currency, amount string) voucher.Snapshot {
	return draftSnapshot(journalID, entity, date, currency, amount)
}

// AssertOutboxFailsClosed pins what a database that predates migration 0009
// and was never migrated gets from the outbox surface. st must be open on a
// schema at goose version 8 (each adapter's own test prepares one) and
// seedEntity gives it the entity the commands name:
//
//   - every outbox read and the dispatcher answer ErrOutboxTablesMissing;
//   - a command that would enlist an event is refused the same way and
//     writes NOTHING — a journal is never saved without its events, a seal
//     never commits without its journal.posted event (fail closed: an event
//     is never dropped silently);
//   - commands that enlist nothing keep working on the older schema;
//   - the store's own Migrate applies 0009, after which the refused commands
//     run and the refused seal is shown to have left no block behind.
func AssertOutboxFailsClosed(t *testing.T, st store.Store, seedEntity func() error) {
	t.Helper()
	ctx := context.Background()
	if err := seedEntity(); err != nil {
		t.Fatalf("seed entity: %v", err)
	}
	missing := func(err error) bool { return errors.Is(err, store.ErrOutboxTablesMissing) }
	at := p5At
	event := func(id string) store.OutboxEvent {
		return store.OutboxEvent{EventID: id, EventType: "period.reviewed_and_locked", EntityCode: "E1",
			AggregateID: "E1-2026-10", Payload: []byte(`{}`), CreatedAt: at}
	}
	statusEvent := event("ev-status")
	journalEvents := []store.OutboxEvent{event("ev-journal")}
	sealedDraft := DraftSnapshot("JV-PRE-SEAL", "E1", "2026-10-16", "AUD", "20.0000")
	seal := store.PostVoucherCommand{JournalID: "JV-PRE-SEAL", Approver: approver, PostedAt: at,
		PostedEventBy: "cpa-griffin"}

	// The reads and the dispatcher.
	if _, err := st.RecentOutboxEvents(ctx, 10); !missing(err) {
		t.Fatalf("RecentOutboxEvents on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}
	if _, err := st.ClaimDueDeliveries(ctx, at, 60, 10); !missing(err) {
		t.Fatalf("ClaimDueDeliveries on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}
	if _, err := st.EnsureDeliveries(ctx, []store.DeliveryTarget{
		{SubscriptionID: p5SubA, EventType: "journal.posted"}}); !missing(err) {
		t.Fatalf("EnsureDeliveries on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}

	// Commands that enlist nothing keep working on the older schema.
	// A status other than the sign-off lock: a locked entity refuses
	// postings (REQ-0035 review P2-14), and the postings below must run.
	if err := st.SetReportingStatus(ctx, "E1", "IN_REVIEW", nil); err != nil {
		t.Fatalf("a status change without an event on a pre-0009 database: %v", err)
	}
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: DraftSnapshot("JV-PRE-PLAIN", "E1", "2026-10-15", "AUD", "10.0000"), At: at}); err != nil {
		t.Fatalf("a save without events on a pre-0009 database: %v", err)
	}
	plain, err := st.Journal(ctx, "JV-PRE-PLAIN")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, err := st.PostVoucher(ctx, store.PostVoucherCommand{
		JournalID: "JV-PRE-PLAIN", Submitted: plain, Approver: approver, PostedAt: at}); err != nil {
		t.Fatalf("a posting without events on a pre-0009 database: %v", err)
	}

	// A command that would enlist an event is refused and writes nothing.
	if err := st.SetReportingStatus(ctx, "E1", "READY", &statusEvent); !missing(err) {
		t.Fatalf("a status change with an event on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}
	if e, err := st.Entity(ctx, "E1"); err != nil || e.ReportingStatus != "IN_REVIEW" {
		t.Fatalf("a refused status change wrote the status: %+v (err %v)", e, err)
	}
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: DraftSnapshot("JV-PRE-EVT", "E1", "2026-10-16", "AUD", "15.0000"), At: at, Events: journalEvents}); !missing(err) {
		t.Fatalf("a save with an event on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}
	if _, err := st.Journal(ctx, "JV-PRE-EVT"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("the refused save left its journal: %v, want VOUCHER_NOT_FOUND", err)
	}
	// A seal never commits without its journal.posted event.
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{Entry: sealedDraft, At: at}); err != nil {
		t.Fatalf("save JV-PRE-SEAL: %v", err)
	}
	seal.Submitted = mustReload(t, st, "JV-PRE-SEAL")
	if _, err := st.PostVoucher(ctx, seal); !missing(err) {
		t.Fatalf("a posting with PostedEventBy on a pre-0009 database: %v, want ErrOutboxTablesMissing", err)
	}
	if snap, err := st.Journal(ctx, "JV-PRE-SEAL"); err != nil || strOf(t, snap["status"]) != "PENDING_CHECKER" {
		t.Fatalf("the refused seal committed: status %v (err %v), want PENDING_CHECKER", snap["status"], err)
	}

	// The store's own Migrate applies 0009 (goose_db_version is present),
	// and the refused commands then run.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate from version 8: %v", err)
	}
	if err := st.SetReportingStatus(ctx, "E1", "READY", &statusEvent); err != nil {
		t.Fatalf("a status change with an event after Migrate: %v", err)
	}
	if _, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: DraftSnapshot("JV-PRE-EVT", "E1", "2026-10-16", "AUD", "15.0000"), At: at, Events: journalEvents}); err != nil {
		t.Fatalf("a save with an event after Migrate: %v", err)
	}
	sealed, err := st.PostVoucher(ctx, seal)
	if err != nil {
		t.Fatalf("a posting with PostedEventBy after Migrate: %v", err)
	}
	if sealed.BlockIndex != 2 {
		t.Fatalf("the seal is block %d, want 2 — the refused seal must have left no block behind", sealed.BlockIndex)
	}
	wantTypes := []string{"journal.posted", "period.reviewed_and_locked", "period.reviewed_and_locked"}
	wantIDs := []string{"", "ev-journal", "ev-status"}
	events := p5Events(t, st)
	if len(events) != len(wantTypes) {
		t.Fatalf("events after Migrate = %v, want the three the refused commands carry", p5EventIDs(events))
	}
	for i, e := range events {
		if e.EventType != wantTypes[i] || (wantIDs[i] != "" && e.EventID != wantIDs[i]) || e.Status != store.OutboxPending {
			t.Fatalf("event %d = %+v, want %s %s", i, e, wantTypes[i], wantIDs[i])
		}
	}
}

// testP5OutboxLeaseFencing: an outcome counts only under the lease that
// claimed it, so a worker whose lease expired and was re-claimed cannot
// overwrite the newer claim; and every claim counts as an attempt, so a
// delivery whose worker keeps crashing reaches FAILED (REQ-0035 review
// P2-16).
func testP5OutboxLeaseFencing(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	at := "2026-10-20T12:00:00+00:00"
	p5Emit(t, st, "ev-f", "journal.posted", at)
	if n, err := st.EnsureDeliveries(ctx, []store.DeliveryTarget{{SubscriptionID: p5SubA, EventType: "journal.posted"}}); err != nil || n != 1 {
		t.Fatalf("ensure = %d (%v), want 1", n, err)
	}
	first := p5BySub(p5Claim(t, st, at, 60, 10), p5SubA)
	if first == nil {
		t.Fatal("first claim took nothing")
	}
	// The first worker stalls past its lease; a second worker claims.
	second := p5BySub(p5Claim(t, st, p5Plus(t, at, 61), 60, 10), p5SubA)
	if second == nil || second.Lease == first.Lease {
		t.Fatalf("re-claim after the lease = %+v, want a new lease", second)
	}
	// The stale worker's failure report changes nothing.
	if err := st.RecordDelivery(ctx, first.DeliveryID, first.Lease, false, "stale", p5Plus(t, at, 62), p5Plus(t, at, 70)); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordDelivery(ctx, second.DeliveryID, second.Lease, true, "", p5Plus(t, at, 63), ""); err != nil {
		t.Fatal(err)
	}
	if got := p5EventRow(t, st, "ev-f").Status; got != store.OutboxDispatched {
		t.Fatalf("event after the current lease's success = %s, want DISPATCHED", got)
	}

	// A worker that crashes on every claim: five claims, then FAILED.
	p5Emit(t, st, "ev-c", "journal.posted", at)
	if _, err := st.EnsureDeliveries(ctx, []store.DeliveryTarget{{SubscriptionID: p5SubA, EventType: "journal.posted"}}); err != nil {
		t.Fatal(err)
	}
	now := p5Plus(t, at, 1000)
	for claim := 1; claim <= 5; claim++ {
		if p5BySub(p5Claim(t, st, now, 60, 10), p5SubA) == nil {
			t.Fatalf("claim %d took nothing", claim)
		}
		now = p5Plus(t, now, 61)
	}
	if got := p5Claim(t, st, now, 60, 10); len(got) != 0 {
		t.Fatalf("sixth claim = %d rows, want none: the delivery used its five attempts", len(got))
	}
	if got := p5EventRow(t, st, "ev-c").Status; got != store.OutboxFailed {
		t.Fatalf("event after five crashed attempts = %s, want FAILED", got)
	}
}
