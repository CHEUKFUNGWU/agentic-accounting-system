package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
)

func (f fixture) periods(args ...string) (string, error) {
	var out bytes.Buffer
	err := runPeriods(context.Background(), append(args, f.store...), &out, f.now)
	return out.String(), err
}

// A fresh install seeds 2026-09 to 2026-12 only; opening 2027-01 to 2027-03
// lets entries post into January, and a second run changes nothing.
func TestPeriodsOpenRange(t *testing.T) {
	f := sqliteFixture(t)
	checkPeriodsOpenRange(t, f)
}

func checkPeriodsOpenRange(t *testing.T, f fixture) {
	t.Helper()
	ctx := context.Background()
	postable := func() error {
		opened, err := openStore(ctx, f.cfg())
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer opened.store.Close()
		if err := ensureSeeded(ctx, opened.store, f.now); err != nil {
			t.Fatalf("seed: %v", err)
		}
		periods, err := opened.store.Periods(ctx, "AU-OPC-01")
		if err != nil {
			t.Fatalf("periods: %v", err)
		}
		_, err = ledger.AssertPostable("AU-OPC-01", "2027-01", "2027-01-15", periods, false)
		return err
	}
	if err := postable(); err == nil || !strings.Contains(err.Error(), "PERIOD_NOT_OPENED") {
		t.Fatalf("before open: posting into 2027-01 = %v, want PERIOD_NOT_OPENED", err)
	}

	out, err := f.periods("open", "AU-OPC-01", "-from", "2027-01", "-to", "2027-03")
	if err != nil {
		t.Fatalf("open: %v\n%s", err, out)
	}
	for _, want := range []string{
		"2027-01\topened\t2027-01-01 to 2027-01-31",
		"2027-02\topened\t2027-02-01 to 2027-02-28",
		"2027-03\topened\t2027-03-01 to 2027-03-31",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("open output lacks %q:\n%s", want, out)
		}
	}
	if err := postable(); err != nil {
		t.Fatalf("after open: posting into 2027-01 = %v", err)
	}

	// Re-running over stored months changes nothing and says so.
	out, err = f.periods("open", "AU-OPC-01", "-from", "2026-12", "-to", "2027-01")
	if err != nil {
		t.Fatalf("second open: %v\n%s", err, out)
	}
	if strings.Contains(out, "opened") || strings.Count(out, "already exists (OPEN)") != 2 {
		t.Fatalf("second open output:\n%s", out)
	}

	out, err = f.periods("list", "AU-OPC-01")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out, "2027-03\tOPEN\t2027-03-01 to 2027-03-31") || strings.Contains(out, "2027-04") {
		t.Fatalf("list output:\n%s", out)
	}
}

// A period that is no longer OPEN stays as it is: open never reopens it,
// and never opens a new month behind it.
func TestPeriodsOpenLeavesClosedPeriodAsIs(t *testing.T) {
	f := sqliteFixture(t)
	if _, err := f.periods("list", "AU-OPC-01"); err != nil { // seeds the store
		t.Fatalf("list: %v", err)
	}
	// Mark the seeded 2026-09 HARD_CLOSE straight in the table: this test
	// is about the command, not the close workflow.
	db, err := sql.Open("sqlite", filepath.Join(f.store[1], "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fiscal_periods SET status = 'HARD_CLOSE' WHERE period_id = 'AU-OPC-01:2026-09'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	out, err := f.periods("open", "AU-OPC-01", "-from", "2026-09", "-to", "2026-10")
	if err != nil {
		t.Fatalf("open: %v\n%s", err, out)
	}
	if !strings.Contains(out, "2026-09\talready exists (HARD_CLOSE), left as it is") {
		t.Fatalf("open output:\n%s", out)
	}
	out, _ = f.periods("list", "AU-OPC-01")
	if !strings.Contains(out, "2026-09\tHARD_CLOSE\t") {
		t.Fatalf("2026-09 changed after open:\n%s", out)
	}
	// A new month behind the closed one is refused, and the run opens nothing.
	if _, err := f.periods("open", "AU-OPC-01", "-from", "2026-08", "-to", "2027-01"); err == nil ||
		!strings.Contains(err.Error(), "behind a closed period") {
		t.Fatalf("open 2026-08 behind a closed 2026-09: err = %v", err)
	}
	out, _ = f.periods("list", "AU-OPC-01")
	if strings.Contains(out, "2026-08") || strings.Contains(out, "2027-01") {
		t.Fatalf("a refused run stored a period:\n%s", out)
	}
}

// Bad input opens nothing.
func TestPeriodsOpenRefusals(t *testing.T) {
	f := sqliteFixture(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"open", "AU-OPC-01", "-from", "2027-1"}, "YYYY-MM"},
		{[]string{"open", "AU-OPC-01", "-from", "2027-Q1"}, "YYYY-MM"},
		{[]string{"open", "AU-OPC-01", "-from", "2027-13"}, "YYYY-MM"},
		{[]string{"open", "AU-OPC-01", "-from", "0000-01"}, "YYYY-MM"},
		{[]string{"open", "AU-OPC-01", "-from", "2027-03", "-to", "2027-01"}, "-to must be"},
		{[]string{"open", "AU-OPC-01", "-from", "2027-01", "-to", "2028-01"}, "at most 12 months"},
		{[]string{"open", "NO-SUCH-01", "-from", "2027-01"}, "Unknown entity"},
		{[]string{"open", "AU-OPC-01"}, "needs -from"},
		{[]string{"close", "AU-OPC-01"}, "unknown action"},
		{[]string{"list", "NO-SUCH-01"}, "Unknown entity"},
	}
	for _, c := range cases {
		_, err := f.periods(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.args, err, c.want)
		}
	}
	// A full year in one run is allowed; nothing from the refused runs was stored.
	out, _ := f.periods("list", "AU-OPC-01")
	if strings.Contains(out, "2027-") {
		t.Fatalf("a refused run stored a period:\n%s", out)
	}
	if out, err := f.periods("open", "AU-OPC-01", "-from", "2027-01", "-to", "2027-12"); err != nil || strings.Count(out, "\topened\t") != 12 {
		t.Fatalf("twelve months: %v\n%s", err, out)
	}
	_, err := f.periods("open", "AU-OPC-01", "-from", "2027-1")
	if !errors.Is(err, app.ErrOperatorInput) {
		t.Fatalf("refusal is not an operator-input error: %v", err)
	}
}

// The same open/list path on PostgreSQL. Skipped without AAS_TEST_PG_DSN.
func TestPeriodsOpenRangePostgres(t *testing.T) {
	checkPeriodsOpenRange(t, pgFixture(t))
}
