package posting

import (
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
)

// KindUnbalancedEntry refuses a projection that breaks the §3 invariants.
const KindUnbalancedEntry = "UNBALANCED_ENTRY"

// checkRowInvariants holds the projected rows to the invariants doc.go says
// posting owns (REQ-0035 review P2-3), so an exported projection cannot
// write rows the upstream checks would have refused: every row is one-sided
// and non-negative in both currencies, the functional sides balance, and the
// header totals equal the line totals.
func checkRowInvariants(j Journal, rows []Row) error {
	var zero, txDebit, txCredit, funcDebit, funcCredit money.Money
	for _, r := range rows {
		amounts := make([]money.Money, 0, 4)
		for _, v := range []string{r.TxDebit, r.TxCredit, r.FuncDebit, r.FuncCredit} {
			m, err := money.Parse(v)
			if err != nil {
				return refusal(KindUnbalancedEntry, fmt.Sprintf("line %d has an unreadable amount %q.", r.LineNumber, v))
			}
			if m.Cmp(zero) < 0 {
				return refusal(KindUnbalancedEntry, fmt.Sprintf("line %d has a negative amount.", r.LineNumber))
			}
			amounts = append(amounts, m)
		}
		if (!amounts[0].IsZero() && !amounts[1].IsZero()) || (!amounts[2].IsZero() && !amounts[3].IsZero()) {
			return refusal(KindUnbalancedEntry, fmt.Sprintf("line %d carries both a debit and a credit.", r.LineNumber))
		}
		txDebit, txCredit = txDebit.Add(amounts[0]), txCredit.Add(amounts[1])
		funcDebit, funcCredit = funcDebit.Add(amounts[2]), funcCredit.Add(amounts[3])
	}
	if !funcDebit.Equal(funcCredit) {
		return refusal(KindUnbalancedEntry, fmt.Sprintf("functional debits %s do not equal credits %s.",
			funcDebit.String(), funcCredit.String()))
	}
	if !j.TotalDebit.Equal(txDebit) || !j.TotalCredit.Equal(txCredit) {
		return refusal(KindUnbalancedEntry, fmt.Sprintf("header totals %s / %s do not equal the lines %s / %s.",
			j.TotalDebit.String(), j.TotalCredit.String(), txDebit.String(), txCredit.String()))
	}
	return nil
}
