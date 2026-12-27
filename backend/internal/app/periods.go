package app

import (
	"context"
	"regexp"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// MaxPeriodsPerRun caps one "aasd periods open" run at a fiscal year of
// months, so a typo in -to cannot open years of future periods at once.
const MaxPeriodsPerRun = 12

var monthCode = regexp.MustCompile(`^[1-9][0-9]{3}-(0[1-9]|1[0-2])$`)

// OpenedPeriod is one month an OpenPeriods run looked at: Created is false
// when the period was already stored, and then Period is as stored,
// whatever its status.
type OpenedPeriod struct {
	Period  ledger.Period
	Created bool
}

// OpenPeriods is the local operator's "aasd periods open": it opens every
// month from `from` to `to` (both YYYY-MM, inclusive) for one entity, the
// same way POST /api/v1/entities/{entity}/periods does for one month
// (REQ-0035 review P2-4: posting needs a stored period). A month that is
// already stored is left exactly as it is, so a closed or locked period is
// never reopened, and no new month may sit behind a period that is no
// longer OPEN. Nothing is opened unless every input is valid.
func OpenPeriods(ctx context.Context, st store.Store, entityCode, from, to string, now time.Time) ([]OpenedPeriod, error) {
	if to == "" {
		to = from
	}
	if !monthCode.MatchString(from) || !monthCode.MatchString(to) {
		return nil, refuse("Periods are months written YYYY-MM, for example 2027-01.")
	}
	if to < from {
		return nil, refuse("-to must be the same month as -from or later.")
	}
	codes := []string{from}
	for codes[len(codes)-1] != to {
		if len(codes) == MaxPeriodsPerRun {
			return nil, refuse("Open at most 12 months in one run.")
		}
		next, err := ledger.NextPeriodCode(codes[len(codes)-1])
		if err != nil {
			return nil, err
		}
		codes = append(codes, next)
	}
	if _, err := st.Entity(ctx, entityCode); err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			return nil, refuse("Unknown entity " + entityCode + ".")
		}
		return nil, err
	}
	existing, err := st.Periods(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	stored := make(map[string]bool, len(existing))
	for _, p := range existing {
		stored[p.PeriodCode] = true
	}
	// A new month behind a period that is no longer OPEN would let entries
	// post behind a close, so the whole run is refused.
	for _, code := range codes {
		if stored[code] {
			continue
		}
		span, err := ledger.PeriodBounds(code)
		if err != nil {
			return nil, err
		}
		for _, p := range existing {
			if p.Status != "OPEN" && span.End <= p.EndDate {
				return nil, refuse(code + " is not after " + p.PeriodCode + ", which is " + p.Status +
					". Opening it would let entries post behind a closed period.")
			}
		}
	}
	at := pyISO(now)
	out := make([]OpenedPeriod, 0, len(codes))
	for _, code := range codes {
		p, err := st.EnsurePeriod(ctx, entityCode, code, at)
		if err != nil {
			return out, err
		}
		out = append(out, OpenedPeriod{Period: p, Created: !stored[code]})
	}
	return out, nil
}
