package positions

import (
	"reflect"
	"testing"
)

// REQ-0035 review P2-10 (SRC-0033): the expense split is checked against
// the caller's scope plus 2190 and 1110 for the payables accountant only.
func TestReviewP210ExpenseSplitScope(t *testing.T) {
	split := []string{"6100", "1420", "2190", "1110"}
	if out := ExpenseSplitOutOfScope(POSITIONS["AP_CLERK"], split); len(out) != 0 {
		t.Fatalf("payables accountant's split lines outside scope: %v", out)
	}
	if out := ExpenseSplitOutOfScope(POSITIONS["AP_CLERK"], []string{"1210"}); !reflect.DeepEqual(out, []string{"1210"}) {
		t.Fatalf("1210 through the split = %v, want refused", out)
	}
	if out := ExpenseSplitOutOfScope(POSITIONS["CASHIER"], split); len(out) == 0 {
		t.Fatal("the cashier may not record the expense split, yet every line passed")
	}
	if len(OutOfScope(POSITIONS["AP_CLERK"], []string{"1110", "2190"})) != 2 {
		t.Fatal("the payables accountant's general scope gained 1110 or 2190")
	}
}
