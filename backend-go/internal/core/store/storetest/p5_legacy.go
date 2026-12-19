package storetest

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// testP5LegacyLogs pins the two legacy logs: rows cross as JSON in the
// reference's dict shape and key order (compact, never HTML-escaped), newest
// first, and the AJE record's own created_at is stored verbatim.
func testP5LegacyLogs(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)
	at := p5At
	later := "2026-10-20T13:00:00+00:00"

	// save_personal_split reads ten keys with split[key]; every one must be
	// present, and only those ten are stored.
	splitA := `{"journal_id": "SPLIT-A", "entity_code": "E1", "description": "Fibre", "gross_amount": "2200.0000", "business_use_pct": "70%", "business_expense_debit": "1386.0000", "recoverable_tax_debit": "154.0000", "personal_amount": "660.0000", "evidence_uri": "s3://agentic-evidence-vault/a.pdf", "created_by": "ap-3way-matcher-agent"}`
	splitB := `{"journal_id": "SPLIT-B", "entity_code": "E1", "description": "R&D <travel>", "gross_amount": "100.0000", "business_use_pct": "50%", "business_expense_debit": "50.0000", "recoverable_tax_debit": "5.0000", "personal_amount": "45.0000", "evidence_uri": "s3://agentic-evidence-vault/b.pdf", "created_by": "ap-3way-matcher-agent"}`
	if err := st.SavePersonalSplit(ctx, []byte(splitA), at); err != nil {
		t.Fatalf("save split A: %v", err)
	}
	if err := st.SavePersonalSplit(ctx, []byte(splitB), at); err != nil {
		t.Fatalf("save split B: %v", err)
	}
	splits, err := st.PersonalSplits(ctx, "E1")
	if err != nil {
		t.Fatalf("personal splits: %v", err)
	}
	if len(splits) != 2 {
		t.Fatalf("personal splits = %d rows, want 2", len(splits))
	}
	// Newest first (id DESC), in get_personal_splits' key order, compact and
	// unescaped ("R&D <travel>" survives as written — FastAPI's encoding).
	wantB := `{"journal_id":"SPLIT-B","entity_code":"E1","description":"R&D <travel>","gross_amount":"100.0000","business_use_pct":"50%","business_expense_debit":"50.0000","recoverable_tax_debit":"5.0000","personal_amount":"45.0000","evidence_uri":"s3://agentic-evidence-vault/b.pdf","created_by":"ap-3way-matcher-agent"}`
	if string(splits[0]) != wantB {
		t.Fatalf("newest split:\n got %s\nwant %s", splits[0], wantB)
	}
	if wantA := `{"journal_id":"SPLIT-A","entity_code":"E1","description":"Fibre","gross_amount":"2200.0000","business_use_pct":"70%","business_expense_debit":"1386.0000","recoverable_tax_debit":"154.0000","personal_amount":"660.0000","evidence_uri":"s3://agentic-evidence-vault/a.pdf","created_by":"ap-3way-matcher-agent"}`; string(splits[1]) != wantA {
		t.Fatalf("older split:\n got %s\nwant %s", splits[1], wantA)
	}
	if other, err := st.PersonalSplits(ctx, "E2"); err != nil || other == nil || len(other) != 0 {
		t.Fatalf("another entity's splits = %v (err %v), want an empty list", other, err)
	}
	// A record a key short is the reference's KeyError.
	if err := st.SavePersonalSplit(ctx, []byte(`{"journal_id": "SPLIT-X", "entity_code": "E1"}`), at); err == nil {
		t.Fatal("a split missing keys was saved")
	}
	if err := st.SavePersonalSplit(ctx, []byte(`[]`), at); err == nil {
		t.Fatal("a non-object was saved as a split")
	}

	// save_custom_aje keeps seven of the record's keys plus created_at; it
	// is a merge by aje_id, and the record's created_at wins over `at`.
	aje := func(id, memo, createdAt string) []byte {
		extra := ""
		if createdAt != "" {
			extra = fmt.Sprintf(`, "created_at": "%s"`, createdAt)
		}
		return []byte(fmt.Sprintf(`{"aje_id": "%s", "entity_code": "E1", "debit_account_code": "6100", "credit_account_code": "2110", "amount": "1800.0000", "statement_ref": "AP", "memo": "%s", "created_by": "tax-clerk", "maker_principal_key": "tax-clerk-01", "owner_position": null%s}`, id, memo, extra))
	}
	if err := st.SaveCustomAJE(ctx, aje("AJE-AAAAAAAA", "CPA review fee", "2026-10-20T11:00:00.500000+00:00"), at); err != nil {
		t.Fatalf("save AJE A: %v", err)
	}
	if err := st.SaveCustomAJE(ctx, aje("AJE-BBBBBBBB", "R&D provision", at), at); err != nil {
		t.Fatalf("save AJE B: %v", err)
	}
	// No created_at in the record: `at` is the fallback the reference fills
	// with now.
	if err := st.SaveCustomAJE(ctx, aje("AJE-CCCCCCCC", "Depreciation", ""), later); err != nil {
		t.Fatalf("save AJE C: %v", err)
	}
	// A merge: the same aje_id amends the stored row, it does not add one.
	if err := st.SaveCustomAJE(ctx, aje("AJE-AAAAAAAA", "CPA review fee (amended)", "2026-10-20T11:00:00.500000+00:00"), at); err != nil {
		t.Fatalf("amend AJE A: %v", err)
	}
	ajes, err := st.CustomAJEs(ctx, "E1")
	if err != nil {
		t.Fatalf("custom AJEs: %v", err)
	}
	if len(ajes) != 3 {
		t.Fatalf("custom AJEs = %d rows, want 3 (a merge amends in place)", len(ajes))
	}
	// Newest first by the stored created_at text; microseconds survive.
	wantOrder := []string{
		`{"aje_id":"AJE-CCCCCCCC","entity_code":"E1","debit_account_code":"6100","credit_account_code":"2110","amount":"1800.0000","statement_ref":"AP","memo":"Depreciation","created_at":"` + later + `"}`,
		`{"aje_id":"AJE-BBBBBBBB","entity_code":"E1","debit_account_code":"6100","credit_account_code":"2110","amount":"1800.0000","statement_ref":"AP","memo":"R&D provision","created_at":"` + at + `"}`,
		`{"aje_id":"AJE-AAAAAAAA","entity_code":"E1","debit_account_code":"6100","credit_account_code":"2110","amount":"1800.0000","statement_ref":"AP","memo":"CPA review fee (amended)","created_at":"2026-10-20T11:00:00.500000+00:00"}`,
	}
	for i, want := range wantOrder {
		if string(ajes[i]) != want {
			t.Fatalf("AJE %d:\n got %s\nwant %s", i, ajes[i], want)
		}
	}
	if other, err := st.CustomAJEs(ctx, "E2"); err != nil || other == nil || len(other) != 0 {
		t.Fatalf("another entity's AJEs = %v (err %v), want an empty list", other, err)
	}
	if err := st.SaveCustomAJE(ctx, []byte(`{"aje_id": "AJE-ZZ", "entity_code": "E1"}`), at); err == nil {
		t.Fatal("an AJE record missing keys was saved")
	}
}

// testP5Proposals pins the BL-28 ingress contract of the two legacy
// proposal entrances: ONE transaction in which the receipt decides replay.
// The first execution writes journal, log row, event and receipt together;
// a retry of the same key returns the FIRST outcome and writes nothing —
// under a concurrent race too, where exactly one of two identical requests
// executes.
func testP5Proposals(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	at := p5At

	entry := func(id string) voucher.Snapshot {
		e := draftSnapshot(id, "E1", "2026-10-28", "AUD", "1800.0000")
		return e
	}
	ajeLog := func(id, memo string) []byte {
		return []byte(fmt.Sprintf(`{"aje_id": "%s", "entity_code": "E1", "debit_account_code": "6100", "credit_account_code": "2110", "amount": "1800.0000", "statement_ref": "AP", "memo": "%s", "created_at": "%s"}`, id, memo, at))
	}
	splitLog := func(id string) []byte {
		return []byte(fmt.Sprintf(`{"journal_id": "%s", "entity_code": "E1", "description": "Mixed expense", "gross_amount": "2200.0000", "business_use_pct": "70%%", "business_expense_debit": "1386.0000", "recoverable_tax_debit": "154.0000", "personal_amount": "660.0000", "evidence_uri": "s3://agentic-evidence-vault/mixed.pdf", "created_by": "ap-3way-matcher-agent"}`, id))
	}
	event := func(id, eventType, aggregate string) *store.OutboxEvent {
		return &store.OutboxEvent{EventID: id, EventType: eventType, EntityCode: "E1",
			AggregateID: aggregate, Payload: []byte(`{"event":"` + id + `"}`), CreatedAt: at}
	}
	outcome := []byte(`{"aje_result":{"status":"AJE_PENDING_REVIEW"},"reporting_pack":{"status":"OK"}}`)

	countJournals := func() int {
		journals, err := st.Journals(ctx, store.JournalsQuery{EntityCode: "E1"})
		if err != nil {
			t.Fatalf("journals: %v", err)
		}
		return len(journals)
	}
	countEvents := func() int {
		events, err := st.RecentOutboxEvents(ctx, 100)
		if err != nil {
			t.Fatalf("outbox events: %v", err)
		}
		return len(events)
	}

	// --- the first execution: everything is written, together.
	key := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1",
		PayloadHash: sha256Hex([]byte(`{"debit_account_code":"6100","credit_account_code":"2110","amount":"1800.0000"}`))}
	res, err := st.ProposeAJE(ctx, store.ProposeAJECommand{ReceiptKey: key, Entry: entry("JV-AJE-1"),
		LogRow: ajeLog("AJE-00000001", "CPA review fee"), Event: event("ev-aje-1", "adjustment.proposed", "AJE-00000001"),
		Outcome: outcome, At: at})
	if err != nil {
		t.Fatalf("propose AJE: %v", err)
	}
	if res.Replayed || res.JournalID != "JV-AJE-1" || !bytes.Equal(res.Outcome, outcome) {
		t.Fatalf("first proposal = %+v, want executed with journal JV-AJE-1 and the caller's outcome", res)
	}
	if snap, err := st.Journal(ctx, "JV-AJE-1"); err != nil || strOf(t, snap["status"]) != "PENDING_CHECKER" {
		t.Fatalf("proposal journal: err %v status %v", err, snap["status"])
	}
	if ajes, err := st.CustomAJEs(ctx, "E1"); err != nil || len(ajes) != 1 || !bytes.Contains(ajes[0], []byte(`"aje_id":"AJE-00000001"`)) {
		t.Fatalf("proposal log row: %s (err %v)", ajes, err)
	}
	if events, err := st.RecentOutboxEvents(ctx, 100); err != nil || len(events) != 1 || events[0].EventID != "ev-aje-1" {
		t.Fatalf("proposal event: %+v (err %v), want ev-aje-1", events, err)
	}
	receipt, err := st.Receipt(ctx, key)
	if err != nil || receipt.CommandID != key.PayloadHash || receipt.Outcome != string(outcome) {
		t.Fatalf("proposal receipt = %+v (err %v), want command_id = payload hash and the outcome", receipt, err)
	}

	// --- the replay: the same key answers with the FIRST outcome, whatever
	// this request carries, and writes nothing.
	replay := store.ProposeAJECommand{ReceiptKey: key, Entry: entry("JV-AJE-2"),
		LogRow:  ajeLog("AJE-00000002", "something else entirely"),
		Event:   event("ev-aje-2", "adjustment.proposed", "AJE-00000002"),
		Outcome: []byte(`{"different": true}`), At: at}
	res, err = st.ProposeAJE(ctx, replay)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !res.Replayed || !bytes.Equal(res.Outcome, outcome) || res.JournalID != "" {
		t.Fatalf("replay = %+v, want replayed with the FIRST outcome", res)
	}
	if _, err := st.Journal(ctx, "JV-AJE-2"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("the replay inserted its journal: %v, want VOUCHER_NOT_FOUND", err)
	}
	if ajes, _ := st.CustomAJEs(ctx, "E1"); len(ajes) != 1 {
		t.Fatalf("the replay wrote a log row: %d rows", len(ajes))
	}
	if n := countEvents(); n != 1 {
		t.Fatalf("the replay wrote an event: %d events", n)
	}

	// --- a proposal never updates an existing journal in place: the
	// save path's own guards refuse, and the receipt rolls back with it.
	loaded := mustReload(t, st, "JV-AJE-1")
	staleKey := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte("stale"))}
	_, err = st.ProposeAJE(ctx, store.ProposeAJECommand{ReceiptKey: staleKey, Entry: entry("JV-AJE-1"),
		LogRow: ajeLog("AJE-00000003", "x"), Outcome: outcome, At: at})
	if store.KindOf(err) != "VOUCHER_REVISION_CONFLICT" {
		t.Fatalf("proposal over an existing journal id: %v, want VOUCHER_REVISION_CONFLICT", err)
	}
	if _, err := st.Receipt(ctx, staleKey); store.KindOf(err) != "RECEIPT_NOT_FOUND" {
		t.Fatalf("a refused proposal kept its receipt: %v, want RECEIPT_NOT_FOUND", err)
	}
	current := store.ProposeAJECommand{ReceiptKey: staleKey, Entry: loaded,
		LogRow: ajeLog("AJE-00000003", "x"), Outcome: outcome, At: at}
	_, err = st.ProposeAJE(ctx, current)
	if store.KindOf(err) != store.KindVoucherCreateConflict {
		t.Fatalf("proposal carrying an existing journal's current revision: %v, want VOUCHER_CREATE_CONFLICT", err)
	}
	if _, err := st.Receipt(ctx, staleKey); store.KindOf(err) != "RECEIPT_NOT_FOUND" {
		t.Fatalf("a refused proposal kept its receipt: %v, want RECEIPT_NOT_FOUND", err)
	}

	// --- an event that cannot be stored rolls the whole proposal back —
	// no journal, no log row, no receipt — so a corrected retry can run.
	badKey := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte("bad-event"))}
	_, err = st.ProposeAJE(ctx, store.ProposeAJECommand{ReceiptKey: badKey, Entry: entry("JV-AJE-9"),
		LogRow: ajeLog("AJE-00000009", "x"), Outcome: outcome, At: at,
		Event: &store.OutboxEvent{EventID: "ev-bad", EventType: "adjustment.proposed", EntityCode: "E1",
			AggregateID: "AJE-00000009", Payload: []byte(`{not json`), CreatedAt: at}})
	if store.KindOf(err) != store.KindOutboxPayloadInvalid {
		t.Fatalf("proposal with an undurable event: %v, want OUTBOX_PAYLOAD_INVALID", err)
	}
	if _, err := st.Journal(ctx, "JV-AJE-9"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("the rolled-back proposal left its journal: %v", err)
	}
	if ajes, _ := st.CustomAJEs(ctx, "E1"); len(ajes) != 1 {
		t.Fatalf("the rolled-back proposal left a log row: %d rows", len(ajes))
	}
	if _, err := st.Receipt(ctx, badKey); store.KindOf(err) != "RECEIPT_NOT_FOUND" {
		t.Fatalf("the rolled-back proposal kept its receipt: %v", err)
	}

	// --- the personal split entrance carries the same contract.
	splitKey := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte("split"))}
	splitOutcome := []byte(`{"maker_result":{"status":"PROPOSED_AWAITING_REVIEW","journal_id":"JV-SPLIT-1"}}`)
	sres, err := st.ProposePersonalSplit(ctx, store.ProposePersonalSplitCommand{ReceiptKey: splitKey,
		Entry: entry("JV-SPLIT-1"), LogRow: splitLog("JV-SPLIT-1"),
		Event:   event("ev-split-1", "adjustment.personal_split_proposed", "JV-SPLIT-1"),
		Outcome: splitOutcome, At: at})
	if err != nil || sres.Replayed || sres.JournalID != "JV-SPLIT-1" {
		t.Fatalf("first split proposal = %+v err %v", sres, err)
	}
	if splits, err := st.PersonalSplits(ctx, "E1"); err != nil || len(splits) != 1 || !bytes.Contains(splits[0], []byte(`"journal_id":"JV-SPLIT-1"`)) {
		t.Fatalf("split log row: %s (err %v)", splits, err)
	}
	sres, err = st.ProposePersonalSplit(ctx, store.ProposePersonalSplitCommand{ReceiptKey: splitKey,
		Entry: entry("JV-SPLIT-2"), LogRow: splitLog("JV-SPLIT-2"),
		Event:   event("ev-split-2", "adjustment.personal_split_proposed", "JV-SPLIT-2"),
		Outcome: []byte(`{"other":1}`), At: at})
	if err != nil || !sres.Replayed || !bytes.Equal(sres.Outcome, splitOutcome) {
		t.Fatalf("split replay = %+v err %v, want replayed with the first outcome", sres, err)
	}
	if _, err := st.Journal(ctx, "JV-SPLIT-2"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("the split replay inserted its journal: %v", err)
	}
	if splits, _ := st.PersonalSplits(ctx, "E1"); len(splits) != 1 {
		t.Fatalf("the split replay wrote a log row: %d rows", len(splits))
	}

	// --- the concurrent same-payload race: two identical requests at once
	// execute exactly once between them; the loser replays the winner's
	// outcome, and the loser's journal, log row and event are never written.
	raceKey := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte("race"))}
	journalsBefore, eventsBefore := countJournals(), countEvents()
	raceCmd := func(n int) store.ProposeAJECommand {
		return store.ProposeAJECommand{ReceiptKey: raceKey, Entry: entry(fmt.Sprintf("JV-RACE-%d", n)),
			LogRow:  ajeLog(fmt.Sprintf("AJE-RACE-%d", n), "race"),
			Event:   event(fmt.Sprintf("ev-race-%d", n), "adjustment.proposed", fmt.Sprintf("AJE-RACE-%d", n)),
			Outcome: outcome, At: at}
	}
	results := make([]store.ProposeResult, 2)
	raceErrs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], raceErrs[i] = st.ProposeAJE(ctx, raceCmd(i))
		}(i)
	}
	close(start)
	wg.Wait()
	executed := -1
	for i, err := range raceErrs {
		if err != nil {
			t.Fatalf("concurrent proposal %d: %v", i, err)
		}
		if !results[i].Replayed {
			if executed >= 0 {
				t.Fatal("both concurrent proposals executed")
			}
			executed = i
		}
	}
	if executed < 0 {
		t.Fatal("neither concurrent proposal executed")
	}
	loser := 1 - executed
	if !results[loser].Replayed || !bytes.Equal(results[loser].Outcome, results[executed].Outcome) {
		t.Fatalf("the losing proposal = %+v, want a replay of the winner's outcome %+v", results[loser], results[executed])
	}
	if got := countJournals(); got != journalsBefore+1 {
		t.Fatalf("the race produced %d journals, want exactly 1", got-journalsBefore)
	}
	if got := countEvents(); got != eventsBefore+1 {
		t.Fatalf("the race produced %d events, want exactly 1", got-eventsBefore)
	}
	if ajes, _ := st.CustomAJEs(ctx, "E1"); len(ajes) != 2 {
		t.Fatalf("AJE log rows after the race = %d, want exactly one more (2)", len(ajes))
	}
	receipt, err = st.Receipt(ctx, raceKey)
	if err != nil || receipt.CommandID != raceKey.PayloadHash {
		t.Fatalf("race receipt = %+v (err %v)", receipt, err)
	}
}

// testP5JournalReceipt pins the BL-28 receipt on the REST voucher-create
// save path: SaveJournal writes the principal/entity/payload receipt in the
// same transaction as the draft. A replay returns the FIRST outcome and
// creates no second journal; a concurrent same-key race yields one journal.
func testP5JournalReceipt(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	mustSeed(t, hooks, "E1")
	at := p5At
	key := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte(`{"memo":"REST replay"}`))}
	outcome := []byte(`{"journal_id":"JV-R1"}`)

	res, err := st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-R1", "E1", "2026-10-28", "AUD", "1800.0000"), At: at,
		Receipt: &store.SaveReceipt{Key: key, Outcome: outcome},
	})
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	if res.Replayed || res.Revision != 0 {
		t.Fatalf("first save = %+v, want inserted revision 0", res)
	}
	// The retry carries different entry bytes under the same key (a
	// replayed HTTP request constructs a fresh id); the receipt still decides.
	freshOutcome := []byte(`{"journal_id":"JV-R2"}`)
	res, err = st.SaveJournal(ctx, store.SaveJournalCommand{
		Entry: draftSnapshot("JV-R2", "E1", "2026-10-28", "AUD", "1800.0000"), At: at,
		Receipt: &store.SaveReceipt{Key: key, Outcome: freshOutcome},
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !res.Replayed || string(res.Outcome) != string(outcome) || res.Revision != 0 {
		t.Fatalf("replay = %+v, want replayed first outcome", res)
	}
	if _, err := st.Journal(ctx, "JV-R2"); store.KindOf(err) != store.KindVoucherNotFound {
		t.Fatalf("replay created JV-R2: %v", err)
	}
	if _, err := st.Journal(ctx, "JV-R1"); err != nil {
		t.Fatalf("first journal missing: %v", err)
	}
	// A concurrent same-key pair: exactly one writes, the other replays.
	raceKey := store.ReceiptKey{PrincipalKey: "ap-clerk-01", EntityCode: "E1", PayloadHash: sha256Hex([]byte(`{"memo":"race"}`))}
	type result struct {
		id  string
		res store.SaveJournalResult
		err error
	}
	ch := make(chan result, 2)
	for i, id := range []string{"JV-R3", "JV-R4"} {
		go func(i int, id string) {
			r, err := st.SaveJournal(ctx, store.SaveJournalCommand{
				Entry: draftSnapshot(id, "E1", "2026-10-28", "AUD", "1800.0000"), At: at,
				Receipt: &store.SaveReceipt{Key: raceKey, Outcome: []byte(fmt.Sprintf(`{"journal_id":"%s"}`, id))},
			})
			ch <- result{id: id, res: r, err: err}
		}(i, id)
	}
	inserted, replayed := 0, 0
	for i := 0; i < 2; i++ {
		r := <-ch
		if r.err != nil {
			t.Fatalf("race save %s: %v", r.id, r.err)
		}
		if r.res.Replayed {
			replayed++
		} else {
			inserted++
		}
	}
	if inserted != 1 || replayed != 1 {
		t.Fatalf("race outcomes inserted/replayed = %d/%d, want 1/1", inserted, replayed)
	}
	for _, id := range []string{"JV-R3", "JV-R4"} {
		_, err := st.Journal(ctx, id)
		if err == nil {
			inserted++
		} else if store.KindOf(err) != store.KindVoucherNotFound {
			t.Fatalf("race journal %s: %v", id, err)
		}
	}
	if inserted != 2 {
		t.Fatalf("race wrote %d journals after the initial one, want exactly 1", inserted-1)
	}
}
