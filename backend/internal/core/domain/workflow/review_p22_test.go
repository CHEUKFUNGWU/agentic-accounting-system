package workflow

import "testing"

// REQ-0035 review P2-2: allocations accumulate per document across an
// entry's lines. Two lines that each settle the whole of a 100 invoice, or
// the same bill twice, are refused; two partial lines that fit are accepted.
func TestReviewP22AllocationsAccumulatePerDocument(t *testing.T) {
	invoice := Receivable{ID: "INV-100", Customer: "C", IssueDate: "2026-10-01", DueDate: "2026-10-31",
		RevenueAccountCode: "4010", Amount: mustMoneyT(t, "100.0000"), Status: "Open", OriginalEntryID: "JE-1"}
	bill := BillRecord{ID: "BILL-1", Vendor: "V", Amount: mustMoneyT(t, "50.0000"), Status: BillApproved}
	view := SubledgerView{Receivables: []Receivable{invoice}, Payables: []BillRecord{bill}}
	alloc := func(doc, amount string) *Allocation {
		return &Allocation{DocumentID: doc, Amount: mustMoneyT(t, amount)}
	}

	twice := []EntryLine{
		{LineNumber: 1, AccountCode: "1010", Debit: mustMoneyT(t, "200.0000")},
		{LineNumber: 2, AccountCode: AccountReceivablesControl, Credit: mustMoneyT(t, "100.0000"), Allocation: alloc("INV-100", "100.0000")},
		{LineNumber: 3, AccountCode: AccountReceivablesControl, Credit: mustMoneyT(t, "100.0000"), Allocation: alloc("INV-100", "100.0000")},
	}
	if _, err := ValidateControlAllocations(twice, view); errKind(err) != "invalid_allocation" {
		t.Fatalf("invoice allocated twice in full = %v, want invalid_allocation", err)
	}
	partial := []EntryLine{
		{LineNumber: 1, AccountCode: "1010", Debit: mustMoneyT(t, "100.0000")},
		{LineNumber: 2, AccountCode: AccountReceivablesControl, Credit: mustMoneyT(t, "40.0000"), Allocation: alloc("INV-100", "40.0000")},
		{LineNumber: 3, AccountCode: AccountReceivablesControl, Credit: mustMoneyT(t, "60.0000"), Allocation: alloc("INV-100", "60.0000")},
	}
	if _, err := ValidateControlAllocations(partial, view); err != nil {
		t.Fatalf("two partial lines that fit: %v", err)
	}
	billTwice := []EntryLine{
		{LineNumber: 1, AccountCode: AccountPayablesControl, Debit: mustMoneyT(t, "50.0000"), Allocation: alloc("BILL-1", "50.0000")},
		{LineNumber: 2, AccountCode: AccountPayablesControl, Debit: mustMoneyT(t, "50.0000"), Allocation: alloc("BILL-1", "50.0000")},
		{LineNumber: 3, AccountCode: "1010", Credit: mustMoneyT(t, "100.0000")},
	}
	if _, err := ValidateControlAllocations(billTwice, view); errKind(err) != "invalid_allocation" {
		t.Fatalf("bill allocated twice = %v, want invalid_allocation", err)
	}
}
