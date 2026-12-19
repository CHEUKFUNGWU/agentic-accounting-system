package storetest

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// testP5Workspace pins the Monolith workspace row: load_workspace's
// insert-if-absent (exactly one creator's payload is stored, under
// concurrency too), and execute_command's compare-and-set (two saves at one
// revision admit exactly one; a stale save changes nothing).
func testP5Workspace(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)

	if _, _, _, err := st.LoadWorkspace(ctx); store.KindOf(err) != store.KindWorkspaceNotFound {
		t.Fatalf("load before the first Ensure: %v, want WORKSPACE_NOT_FOUND", err)
	}

	// The row is created once; later loads return the STORED payload,
	// whatever initial payload they offer.
	seed := []byte(`{"period": "2026-10", "isPeriodLocked": false}`)
	payload, revision, err := st.EnsureWorkspace(ctx, seed)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if revision != 0 || !bytes.Equal(payload, seed) {
		t.Fatalf("first ensure = revision %d payload %q, want 0 and the initial payload", revision, payload)
	}
	payload, revision, err = st.EnsureWorkspace(ctx, []byte(`{"period": "1999-01"}`))
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if revision != 0 || !bytes.Equal(payload, seed) {
		t.Fatalf("second ensure = revision %d payload %q, want the stored row (0, initial payload)", revision, payload)
	}
	loaded, receipts, revision, err := st.LoadWorkspace(ctx)
	if err != nil || revision != 0 || !bytes.Equal(loaded, seed) || string(receipts) != "{}" {
		t.Fatalf("load = revision %d payload %q receipts %q err %v, want the stored row with the reference's empty receipts", revision, loaded, receipts, err)
	}

	// The compare-and-set.
	v1 := []byte(`{"period": "2026-10", "rev": 1}`)
	rc1 := []byte(`{"CMD-1": "digest-1"}`)
	ok, err := st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: 0, Payload: v1, Receipts: rc1})
	if err != nil || !ok {
		t.Fatalf("save at revision 0: ok = %v err = %v, want ok", ok, err)
	}
	loaded, receipts, revision, err = st.LoadWorkspace(ctx)
	if err != nil || revision != 1 || !bytes.Equal(loaded, v1) || !bytes.Equal(receipts, rc1) {
		t.Fatalf("after save: revision %d payload %q receipts %q err %v, want (1, v1, rc1) verbatim", revision, loaded, receipts, err)
	}
	// A stale save changes nothing and reports it.
	ok, err = st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: 0, Payload: []byte(`{"stale": true}`)})
	if err != nil || ok {
		t.Fatalf("stale save: ok = %v err = %v, want ok=false", ok, err)
	}
	if loaded, _, revision, err = st.LoadWorkspace(ctx); err != nil || revision != 1 || !bytes.Equal(loaded, v1) {
		t.Fatalf("a stale save changed the row: revision %d payload %q err %v", revision, loaded, err)
	}

	// Two concurrent saves at the same revision: exactly one commits, and
	// the stored payload is the winner's — whichever it is.
	start := make(chan struct{})
	outs := make([]bool, 2)
	errs := make([]error, 2)
	candidates := [][]byte{[]byte(`{"period": "2026-10", "rev": 2, "who": "a"}`), []byte(`{"period": "2026-10", "rev": 2, "who": "b"}`)}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			outs[i], errs[i] = st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: 1, Payload: candidates[i]})
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent save %d: %v", i, err)
		}
	}
	if outs[0] == outs[1] {
		t.Fatalf("concurrent saves at one revision: ok = %v, want exactly one", outs)
	}
	loaded, _, revision, err = st.LoadWorkspace(ctx)
	if err != nil || revision != 2 || !(bytes.Equal(loaded, candidates[0]) || bytes.Equal(loaded, candidates[1])) {
		t.Fatalf("after the race: revision %d payload %q err %v, want revision 2 and a candidate payload", revision, loaded, err)
	}

	// Concurrent creators: one payload is stored and everybody reads it.
	race, _ := open(t, newStore)
	const creators = 8
	proposals := make([][]byte, creators)
	for i := range proposals {
		proposals[i] = []byte(fmt.Sprintf(`{"period": "2026-10", "creator": %d}`, i))
	}
	got := make([][]byte, creators)
	revs := make([]int64, creators)
	cerrs := make([]error, creators)
	start = make(chan struct{})
	for i := 0; i < creators; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got[i], revs[i], cerrs[i] = race.EnsureWorkspace(ctx, proposals[i])
		}(i)
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, err := range cerrs {
		if err != nil {
			t.Fatalf("concurrent ensure %d: %v", i, err)
		}
		if revs[i] != 0 {
			t.Fatalf("concurrent ensure %d returned revision %d, want 0", i, revs[i])
		}
		if !bytes.Equal(got[i], got[0]) {
			t.Fatalf("creator %d read payload %q while creator 0 read %q — the stored row must be one row", i, got[i], got[0])
		}
		for c, proposal := range proposals {
			if bytes.Equal(got[i], proposal) {
				winner = c
			}
		}
	}
	if winner < 0 {
		t.Fatalf("the stored payload %q is none of the creators'", got[0])
	}
	if p, _, rev, err := race.LoadWorkspace(ctx); err != nil || rev != 0 || !bytes.Equal(p, got[0]) {
		t.Fatalf("after the race: revision %d payload %q err %v, want the one stored row at revision 0", rev, p, err)
	}
}
