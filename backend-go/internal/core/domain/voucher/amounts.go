package voucher

import (
	"strconv"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/money"
)

// Strict amount checks (REQ-0035 P6, owner decision of 2026-12-24 on
// P6-CX-01 and P6-CX-02). ParseLines stays the frozen reference port, which
// lets a non-numeric amount escape as a decimal error (answered 500) and
// rounds amounts past four places without saying so. Every surface that
// takes voucher lines from a caller runs ValidateLineAmounts first, so those
// inputs are refused with a line-numbered VoucherError instead: control C01
// wants precision explicit, never silently changed.

const (
	KindLineInvalidAmount = "LINE_INVALID_AMOUNT" // 金額不是有效的數字
	KindLineTooPrecise    = "LINE_TOO_PRECISE"    // 金額超過四位小數
)

// ValidateLineAmounts refuses, in line order, an amount that is not a finite
// decimal string, does not fit the reference's 28-digit context at four
// places, or carries a non-zero digit past the fourth decimal place. An
// empty amount stays allowed: it means zero, as in the reference.
func ValidateLineAmounts(raw []RawLine) error {
	for i, r := range raw {
		idx := i + 1
		for _, side := range []struct{ value, label string }{{r.Debit, "借方"}, {r.Credit, "貸方"}} {
			if err := validateAmount(idx, side.label, side.value); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateAmount(idx int, label, value string) error {
	if value == "" {
		return nil
	}
	m, err := money.Parse(value)
	if err != nil {
		return &VoucherError{
			Kind:    KindLineInvalidAmount,
			Message: "第 " + strconv.Itoa(idx) + " 行" + label + "金額不是有效的數字。",
		}
	}
	q, err := m.Round(4, money.RoundHalfEven)
	if err != nil {
		return &VoucherError{
			Kind:    KindLineInvalidAmount,
			Message: "第 " + strconv.Itoa(idx) + " 行" + label + "金額超出支援的範圍。",
		}
	}
	if q.Cmp(m) != 0 {
		return &VoucherError{
			Kind:    KindLineTooPrecise,
			Message: "第 " + strconv.Itoa(idx) + " 行" + label + "金額超過四位小數；請輸入最多四位小數的金額。",
		}
	}
	return nil
}
