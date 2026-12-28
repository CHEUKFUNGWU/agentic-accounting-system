package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

const periodsUsage = `usage:
  aasd periods open <entity-code> -from <YYYY-MM> [-to <YYYY-MM>] [store flags]
  aasd periods list <entity-code> [store flags]

open opens each month from -from to -to (inclusive; -to defaults to -from)
for one entity, at most 12 months in one run, so entries can post into
them. A month that already exists is left as it is: a closed or locked
period is never reopened, and no new month may come before one that is
no longer OPEN. list prints every stored period and its status.

Like "aasd auth", this is a local operator command: it opens the store the
server would use. Agents cannot reach it; they only have their MCP tools.

store flags (same as the server): -data-dir, -db, -database-url, -evidence-dir
`

// runPeriods is the local operator's fiscal-period command (REQ-0035 review
// P2-4 follow-up): a fresh install only seeds four months, and posting into
// a month with no stored period is refused.
func runPeriods(ctx context.Context, args []string, out io.Writer, now time.Time) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(out, periodsUsage)
		return errors.New("missing action")
	}
	action, rest := args[0], args[1:]
	var entity string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		entity, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("aasd periods "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, periodsUsage) }
	cfg := storeFlags(fs)
	from := fs.String("from", "", "first month to open, YYYY-MM (open)")
	to := fs.String("to", "", "last month to open, YYYY-MM; defaults to -from (open)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if entity == "" {
		entity = fs.Arg(0)
	}
	if entity == "" {
		fmt.Fprint(out, periodsUsage)
		return errors.New("missing entity code")
	}
	switch action {
	case "open":
		if *from == "" {
			fmt.Fprint(out, periodsUsage)
			return errors.New("open needs -from")
		}
	case "list":
	default:
		fmt.Fprint(out, periodsUsage)
		return fmt.Errorf("unknown action %q", action)
	}

	opened, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer opened.store.Close()
	if err := ensureSeeded(ctx, opened.store, now.UTC()); err != nil {
		return err
	}

	if action == "list" {
		periods, err := opened.store.Periods(ctx, entity)
		if err != nil {
			return err
		}
		if len(periods) == 0 {
			if _, err := opened.store.Entity(ctx, entity); err != nil {
				if store.KindOf(err) == store.KindEntityNotFound {
					return fmt.Errorf("%w: Unknown entity %s.", app.ErrOperatorInput, entity)
				}
				return err
			}
		}
		for _, p := range periods {
			fmt.Fprintf(out, "%s\t%s\t%s to %s\n", p.PeriodCode, p.Status, p.StartDate, p.EndDate)
		}
		return nil
	}

	results, err := app.OpenPeriods(ctx, opened.store, entity, *from, *to, now.UTC())
	for _, r := range results {
		if r.Created {
			fmt.Fprintf(out, "%s\topened\t%s to %s\n", r.Period.PeriodCode, r.Period.StartDate, r.Period.EndDate)
		} else {
			fmt.Fprintf(out, "%s\talready exists (%s), left as it is\n", r.Period.PeriodCode, r.Period.Status)
		}
	}
	return err
}
