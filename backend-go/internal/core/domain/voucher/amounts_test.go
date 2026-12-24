package voucher

import "testing"

func TestValidateLineAmounts(t *testing.T) {
	cases := []struct {
		name, debit, credit, kind string
	}{
		{"plain", "200.0000", "", ""},
		{"empty_is_zero", "", "", ""},
		{"trailing_zeros_past_four", "10.000000", "", ""},
		{"exponent", "1E+2", "", ""},
		{"nan", "NaN", "", KindLineInvalidAmount},
		{"infinity", "Infinity", "", KindLineInvalidAmount},
		{"text", "ten", "", KindLineInvalidAmount},
		{"credit_text", "", "abc", KindLineInvalidAmount},
		{"too_exact", "10.00001", "", KindLineTooPrecise},
		{"too_exact_credit", "", "0.00005", KindLineTooPrecise},
		{"out_of_range", "1234567890123456789012345.6789", "", KindLineInvalidAmount},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateLineAmounts([]RawLine{{AccountCode: "6100"}, {AccountCode: "1420", Debit: c.debit, Credit: c.credit}})
			if c.kind == "" {
				if err != nil {
					t.Fatalf("got %v, want accepted", err)
				}
				return
			}
			ve, ok := err.(*VoucherError)
			if !ok || ve.Kind != c.kind {
				t.Fatalf("got %#v, want %s", err, c.kind)
			}
			if want := "第 2 行"; len(ve.Message) < len(want) || ve.Message[:len(want)] != want {
				t.Fatalf("message %q does not name line 2", ve.Message)
			}
		})
	}
}
