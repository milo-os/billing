// SPDX-License-Identifier: AGPL-3.0-only

package ledger

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

var now = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func day(month time.Month, d int) *metav1.Time {
	t := metav1.Date(2026, month, d, 1, 0, 0, 0, time.UTC)
	return &t
}

type invoiceOption func(*billingv1alpha1.Invoice)

func invoice(name, number string, phase billingv1alpha1.InvoicePhase, issued *metav1.Time, total, paid, due string, opts ...invoiceOption) billingv1alpha1.Invoice {
	inv := billingv1alpha1.Invoice{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "organization-acme"},
		Status: billingv1alpha1.InvoiceStatus{
			Phase:        phase,
			CurrencyCode: "USD",
			Number:       number,
			IssuedAt:     issued,
			Total:        total,
			AmountPaid:   paid,
			AmountDue:    due,
		},
	}
	for _, opt := range opts {
		opt(&inv)
	}
	return inv
}

func paidBy(id string, at *metav1.Time, amount string, method billingv1alpha1.InvoicePaymentMethodType) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		inv.Status.Payments = append(inv.Status.Payments, billingv1alpha1.InvoicePayment{
			ID: id, Status: billingv1alpha1.InvoicePaymentStatusSucceeded, Amount: amount, Time: *at,
			Method: &billingv1alpha1.InvoicePaymentMethod{Type: method},
		})
	}
}

func failed(id string, at *metav1.Time, amount string) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		inv.Status.Payments = append(inv.Status.Payments, billingv1alpha1.InvoicePayment{
			ID: id, Status: billingv1alpha1.InvoicePaymentStatusFailed, Amount: amount, Time: *at,
			FailureReason: billingv1alpha1.DeclineReasonInsufficientFunds,
		})
	}
}

func credited(amount string) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) { inv.Status.CreditsApplied = amount }
}

func voided(at *metav1.Time, reason billingv1alpha1.InvoiceVoidReason) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		inv.Status.VoidedAt = at
		inv.Status.VoidReason = reason
	}
}

func dueOn(at *metav1.Time) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) { inv.Status.DueDate = at }
}

func creditNote(id string, at *metav1.Time, amount string, voidedAt *metav1.Time) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		cn := billingv1alpha1.InvoiceCreditNote{
			ID: id, Number: "CN-" + id, Status: billingv1alpha1.InvoiceCreditNoteStatusIssued, Amount: amount, IssuedAt: *at,
			Reason: billingv1alpha1.InvoiceCreditReasonOrderChange,
		}
		if voidedAt != nil {
			cn.Status, cn.VoidedAt = billingv1alpha1.InvoiceCreditNoteStatusVoid, voidedAt
		}
		inv.Status.CreditNotes = append(inv.Status.CreditNotes, cn)
	}
}

func refund(id string, status billingv1alpha1.InvoiceRefundStatus, at *metav1.Time, amount, payment, creditNote string) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		inv.Status.Refunds = append(inv.Status.Refunds, billingv1alpha1.InvoiceRefund{
			ID: id, Status: status, Amount: amount, Time: *at, PaymentID: payment, CreditNoteID: creditNote,
			Reason: billingv1alpha1.InvoiceCreditReasonRequestedByCustomer,
		})
	}
}

func dispute(id string, status billingv1alpha1.InvoiceDisputeStatus, opened, closed *metav1.Time, amount, payment string) invoiceOption {
	return func(inv *billingv1alpha1.Invoice) {
		inv.Status.Disputes = append(inv.Status.Disputes, billingv1alpha1.InvoiceDispute{
			ID: id, Status: status, Amount: amount, OpenedAt: *opened, ClosedAt: closed, PaymentID: payment, Reason: "fraudulent",
		})
	}
}

// number is an entry's invoice number, or "-" for an entry with no invoice.
func number(e usagev1alpha1.LedgerEntry) string {
	if e.InvoiceRef == nil {
		return "-"
	}
	return e.InvoiceRef.Number
}

// lines renders a ledger's entries one per line, for comparing whole
// ledgers in a test.
func lines(status usagev1alpha1.BillingAccountLedgerStatus) string {
	var b strings.Builder
	for _, e := range status.Entries {
		how := ""
		if e.Payment != nil && e.Payment.MethodType != "" {
			how = " " + e.Payment.MethodType
		}
		fmt.Fprintf(&b, "%s %s %s %s -> %s%s\n", e.Time.UTC().Format("Jan 2"), e.Type, number(e), e.Amount, e.Balance, how)
	}
	return b.String()
}

// The account in the staff portal's ledger mockup: a first invoice with
// a setup fee, a part payment paid off late, credit applied, a staff charge, an
// invoice issued and voided, and two invoices still open.
func TestBuild(t *testing.T) {
	invoices := []billingv1alpha1.Invoice{
		invoice("ba-2026-11", "1042-0006", billingv1alpha1.InvoicePhaseOpen, day(time.December, 1), "8341.80", "0", "8341.80"),
		invoice("ba-2026-08", "1042-0001", billingv1alpha1.InvoicePhasePaid, day(time.September, 1), "15700.00", "15700.00", "0",
			paidBy("pay_1", day(time.September, 24), "15700.00", billingv1alpha1.InvoicePaymentMethodBankTransfer)),
		invoice("ba-2026-09", "1042-0002", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "7027.57", "7027.57", "0",
			paidBy("pay_2", day(time.October, 29), "5000.00", billingv1alpha1.InvoicePaymentMethodBankTransfer),
			paidBy("pay_3", day(time.November, 6), "2027.57", billingv1alpha1.InvoicePaymentMethodBankTransfer)),
		invoice("ba-2026-10", "1042-0003", billingv1alpha1.InvoicePhasePastDue, day(time.November, 1), "7354.22", "0", "6854.22",
			credited("500.00")),
		invoice("ba-charge-a", "1042-0004", billingv1alpha1.InvoicePhasePaid, day(time.November, 3), "450.00", "450.00", "0",
			failed("pay_4", day(time.November, 10), "450.00"),
			paidBy("pay_5", day(time.November, 12), "450.00", billingv1alpha1.InvoicePaymentMethodCard)),
		invoice("ba-charge-b", "1042-0005", billingv1alpha1.InvoicePhaseVoid, day(time.November, 20), "300.00", "0", "0",
			voided(day(time.November, 21), billingv1alpha1.InvoiceVoidReasonVoided)),
	}

	got := Build(Account{Invoices: invoices}, now)

	want := `Sep 1 Invoice 1042-0001 15700.00 -> 15700.00
Sep 24 Payment 1042-0001 -15700.00 -> 0.00 BankTransfer
Oct 1 Invoice 1042-0002 7027.57 -> 7027.57
Oct 29 Payment 1042-0002 -5000.00 -> 2027.57 BankTransfer
Nov 1 Invoice 1042-0003 7354.22 -> 9381.79
Nov 1 Credit 1042-0003 -500.00 -> 8881.79
Nov 3 Invoice 1042-0004 450.00 -> 9331.79
Nov 6 Payment 1042-0002 -2027.57 -> 7304.22 BankTransfer
Nov 12 Payment 1042-0004 -450.00 -> 6854.22 Card
Nov 20 Invoice 1042-0005 300.00 -> 7154.22
Nov 21 Void 1042-0005 -300.00 -> 6854.22
Dec 1 Invoice 1042-0006 8341.80 -> 15196.02
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Balance != "15196.02" || got.OpeningBalance != "0.00" {
		t.Errorf("balance %s, opening %s; want 15196.02 and 0.00", got.Balance, got.OpeningBalance)
	}
	wantTotals := usagev1alpha1.LedgerTotals{Invoiced: "39173.59", Paid: "23177.57", Credited: "500.00", CreditNotes: "0.00", Refunded: "0.00", Disputed: "0.00", Voided: "300.00", Adjusted: "0.00"}
	if got.Totals != wantTotals {
		t.Errorf("totals %+v, want %+v", got.Totals, wantTotals)
	}
	if got.BalanceMismatch != "" {
		t.Errorf("balance mismatch %q, want none: 8341.80 + 6854.22 is still due", got.BalanceMismatch)
	}
	if got.Currency != "USD" || got.Truncated || !got.RetrievedAt.Time.Equal(now) {
		t.Errorf("currency %q, truncated %v, retrieved %v", got.Currency, got.Truncated, got.RetrievedAt)
	}
}

func TestBuild_Empty(t *testing.T) {
	got := Build(Account{}, now)
	if got.Entries != nil || got.Balance != "0" || got.OpeningBalance != "0" || got.BalanceMismatch != "" {
		t.Errorf("empty ledger: %+v", got)
	}
}

// Amounts keep the precision the invoices are written in, so a currency
// with three decimal places isn't rounded to two: the entries a reader adds
// up come to the balance, and a small mismatch isn't reported as zero.
func TestBuild_ThreeDecimalCurrency(t *testing.T) {
	kwd := func(inv billingv1alpha1.Invoice) billingv1alpha1.Invoice {
		inv.Status.CurrencyCode = "KWD"
		return inv
	}
	invoices := []billingv1alpha1.Invoice{
		kwd(invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseOpen, day(time.October, 1), "0.004", "0", "0.004")),
		kwd(invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhaseOpen, day(time.October, 2), "0.004", "0", "0.004")),
		kwd(invoice("ba-c", "1-0003", billingv1alpha1.InvoicePhasePaid, day(time.October, 3), "12.345", "12.340", "0",
			credited("0.005"),
			paidBy("pay_1", day(time.October, 4), "12.340", billingv1alpha1.InvoicePaymentMethodBankTransfer))),
		kwd(invoice("ba-d", "1-0004", billingv1alpha1.InvoicePhaseVoid, day(time.October, 5), "1.001", "0", "0",
			voided(day(time.October, 6), billingv1alpha1.InvoiceVoidReasonVoided))),
		// Paid, but only part of it is accounted for: 0.001 is missing.
		kwd(invoice("ba-e", "1-0005", billingv1alpha1.InvoicePhasePaid, day(time.October, 7), "0.010", "0.009", "0",
			paidBy("pay_2", day(time.October, 8), "0.009", billingv1alpha1.InvoicePaymentMethodCard))),
	}

	got := Build(Account{Invoices: invoices}, now)

	want := `Oct 1 Invoice 1-0001 0.004 -> 0.004
Oct 2 Invoice 1-0002 0.004 -> 0.008
Oct 3 Invoice 1-0003 12.345 -> 12.353
Oct 3 Credit 1-0003 -0.005 -> 12.348
Oct 4 Payment 1-0003 -12.340 -> 0.008 BankTransfer
Oct 5 Invoice 1-0004 1.001 -> 1.009
Oct 6 Void 1-0004 -1.001 -> 0.008
Oct 7 Invoice 1-0005 0.010 -> 0.018
Oct 8 Payment 1-0005 -0.009 -> 0.009 Card
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.OpeningBalance != "0.000" || got.Balance != "0.009" {
		t.Errorf("opening %s, balance %s; want 0.000 and 0.009", got.OpeningBalance, got.Balance)
	}
	wantTotals := usagev1alpha1.LedgerTotals{Invoiced: "13.364", Paid: "12.349", Credited: "0.005", CreditNotes: "0.000", Refunded: "0.000", Disputed: "0.000", Voided: "1.001", Adjusted: "0.000"}
	if got.Totals != wantTotals {
		t.Errorf("totals %+v, want %+v", got.Totals, wantTotals)
	}
	// 0.008 is due on the two open invoices, so the balance is 0.001 over.
	if got.BalanceMismatch != "0.001" {
		t.Errorf("balance mismatch %q, want 0.001", got.BalanceMismatch)
	}

	// The entries add up to the balance as written, with no rounding.
	sum := new(big.Rat)
	for _, e := range got.Entries {
		amount, ok := new(big.Rat).SetString(e.Amount)
		if !ok {
			t.Fatalf("entry amount %q isn't a decimal", e.Amount)
		}
		sum.Add(sum, amount)
		if sum.FloatString(3) != e.Balance {
			t.Errorf("entries add up to %s after %s %s, but its balance says %s", sum.FloatString(3), e.Type, number(e), e.Balance)
		}
	}
}

// A currency without decimal places is written without any, and an amount
// written with fewer places than the others is padded to match them.
func TestBuild_KeepsInvoicePrecision(t *testing.T) {
	jpy := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseOpen, day(time.October, 1), "1500", "0", "1500")
	jpy.Status.CurrencyCode = "JPY"
	got := Build(Account{Invoices: []billingv1alpha1.Invoice{jpy}}, now)
	if got.Entries[0].Amount != "1500" || got.Balance != "1500" || got.OpeningBalance != "0" || got.Totals.Paid != "0" {
		t.Errorf("zero-decimal ledger: %+v", got)
	}

	// The provider writes a paid invoice's amountDue as "0".
	usd := invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "10.50", "10.50", "0",
		paidBy("pay_1", day(time.October, 2), "10.5", billingv1alpha1.InvoicePaymentMethodCard))
	got = Build(Account{Invoices: []billingv1alpha1.Invoice{usd}}, now)
	if got.Entries[1].Amount != "-10.50" || got.Balance != "0.00" {
		t.Errorf("mixed precision: payment %s, balance %s; want -10.50 and 0.00", got.Entries[1].Amount, got.Balance)
	}
}

// An object a provider has created and not yet given a status isn't an
// invoice anyone owes.
func TestBuild_SkipsUnissued(t *testing.T) {
	draft := billingv1alpha1.Invoice{ObjectMeta: metav1.ObjectMeta{Name: "ba-2026-12"}}
	draft.Status.Total = "120.00"
	got := Build(Account{Invoices: []billingv1alpha1.Invoice{draft}}, now)
	if len(got.Entries) != 0 || got.Balance != "0" {
		t.Errorf("unissued invoice counted: %+v", got)
	}
}

// Invoices from before providers reported issue times and payments still
// add up: the object's creation time stands in for the issue time, and
// amountPaid is one payment at paidAt.
func TestBuild_LegacyInvoice(t *testing.T) {
	inv := invoice("ba-2026-06", "", billingv1alpha1.InvoicePhasePaid, nil, "42.10", "42.10", "0")
	inv.CreationTimestamp = *day(time.July, 1)
	inv.Status.PaidAt = day(time.July, 2)
	open := invoice("ba-2026-07", "", billingv1alpha1.InvoicePhaseOpen, nil, "10.00", "", "")
	open.CreationTimestamp = *day(time.August, 1)

	got := Build(Account{Invoices: []billingv1alpha1.Invoice{open, inv}}, now)

	want := `Jul 1 Invoice  42.10 -> 42.10
Jul 2 Payment  -42.10 -> 0.00
Aug 1 Invoice  10.00 -> 10.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Entries[1].Payment != nil {
		t.Errorf("a payment worked out from amountPaid has no detail, got %+v", got.Entries[1].Payment)
	}
	if got.BalanceMismatch != "" {
		t.Errorf("balance mismatch %q: an open invoice without amountDue owes its total", got.BalanceMismatch)
	}
}

// A void or a write-off takes off only what was still open, after credit
// and payments.
func TestBuild_VoidAfterPartPayment(t *testing.T) {
	written := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseVoid, day(time.October, 1), "1000.00", "250.00", "0",
		credited("100.00"),
		paidBy("pay_1", day(time.October, 9), "250.00", billingv1alpha1.InvoicePaymentMethodCard),
		voided(day(time.November, 30), billingv1alpha1.InvoiceVoidReasonUncollectible))
	// Voided before providers reported when: it closes at its last entry.
	legacy := invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhaseVoid, day(time.October, 5), "80.00", "0", "0")

	got := Build(Account{Invoices: []billingv1alpha1.Invoice{written, legacy}}, now)

	want := `Oct 1 Invoice 1-0001 1000.00 -> 1000.00
Oct 1 Credit 1-0001 -100.00 -> 900.00
Oct 5 Invoice 1-0002 80.00 -> 980.00
Oct 5 Void 1-0002 -80.00 -> 900.00
Oct 9 Payment 1-0001 -250.00 -> 650.00 Card
Nov 30 WriteOff 1-0001 -650.00 -> 0.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Totals.Voided != "730.00" {
		t.Errorf("voided total %s, want 730.00", got.Totals.Voided)
	}
}

// A paid invoice whose payments don't cover it, such as one that was
// refunded or credited outside the ledger's view, shows up as a mismatch
// instead of a balance that's quietly wrong.
func TestBuild_BalanceMismatch(t *testing.T) {
	inv := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "100.00", "60.00", "0",
		paidBy("pay_1", day(time.October, 2), "60.00", billingv1alpha1.InvoicePaymentMethodCard))

	got := Build(Account{Invoices: []billingv1alpha1.Invoice{inv}}, now)

	if got.Balance != "40.00" || got.BalanceMismatch != "40.00" {
		t.Errorf("balance %s, mismatch %q; want 40.00 and 40.00", got.Balance, got.BalanceMismatch)
	}
}

func TestBuild_Truncated(t *testing.T) {
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	invoices := make([]billingv1alpha1.Invoice, 0, MaxEntries)
	for i := range MaxEntries {
		issued := metav1.NewTime(start.Add(time.Duration(i) * 24 * time.Hour))
		paidAt := metav1.NewTime(issued.Add(time.Hour))
		invoices = append(invoices, invoice(fmt.Sprintf("ba-%04d", i), fmt.Sprintf("1-%04d", i), billingv1alpha1.InvoicePhasePaid, &issued, "10.00", "10.00", "0",
			paidBy(fmt.Sprintf("pay_%d", i), &paidAt, "10.00", billingv1alpha1.InvoicePaymentMethodCard)))
	}
	// One more, unpaid, so the oldest entry left out is an invoice whose
	// payment is still in.
	last := metav1.NewTime(start.Add(MaxEntries * 24 * time.Hour))
	invoices = append(invoices, invoice("ba-last", "1-last", billingv1alpha1.InvoicePhaseOpen, &last, "10.00", "0", "10.00"))

	got := Build(Account{Invoices: invoices}, now)

	if !got.Truncated || len(got.Entries) != MaxEntries {
		t.Fatalf("truncated %v with %d entries, want true with %d", got.Truncated, len(got.Entries), MaxEntries)
	}
	// 2001 entries, so the oldest 1001 are left out: 501 invoices and 500
	// payments, which leaves one invoice of 10.00 owed.
	if got.OpeningBalance != "10.00" || got.Balance != "10.00" || got.BalanceMismatch != "" {
		t.Errorf("opening %s, balance %s, mismatch %q; want 10.00, 10.00 and none", got.OpeningBalance, got.Balance, got.BalanceMismatch)
	}
	if first := got.Entries[0]; first.Type != usagev1alpha1.LedgerEntryPayment || first.Balance != "0.00" {
		t.Errorf("first entry %+v, want the payment that clears the opening balance", first)
	}
}

// Credit notes take their amount off what an invoice charged, whether it's
// refunded, credited to the customer's balance, or taken off an invoice
// before it's paid. A refund made without one is taken off the same way, so
// the invoice still settles. A voided credit note puts its amount back.
func TestBuild_CreditNotesAndRefunds(t *testing.T) {
	invoices := []billingv1alpha1.Invoice{
		// Paid, then credited and refunded with a credit note.
		invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "100.00", "100.00", "0",
			paidBy("pay_1", day(time.October, 2), "100.00", billingv1alpha1.InvoicePaymentMethodCard),
			creditNote("cn_1", day(time.October, 5), "30.00", nil),
			refund("re_1", billingv1alpha1.InvoiceRefundStatusSucceeded, day(time.October, 5), "30.00", "pay_1", "cn_1")),
		// Paid, then refunded in part without a credit note. A pending
		// refund hasn't returned anything yet.
		invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhasePaid, day(time.October, 8), "50.00", "50.00", "0",
			paidBy("pay_2", day(time.October, 10), "50.00", billingv1alpha1.InvoicePaymentMethodCard),
			refund("re_2", billingv1alpha1.InvoiceRefundStatusSucceeded, day(time.October, 12), "20.00", "pay_2", ""),
			refund("re_3", billingv1alpha1.InvoiceRefundStatusPending, day(time.October, 13), "5.00", "pay_2", "")),
		// Credited before it was paid: what's due is lower.
		invoice("ba-c", "1-0003", billingv1alpha1.InvoicePhaseOpen, day(time.October, 14), "200.00", "0", "150.00",
			creditNote("cn_2", day(time.October, 15), "50.00", nil)),
		// Paid, then credited in full to the customer's balance.
		invoice("ba-d", "1-0004", billingv1alpha1.InvoicePhasePaid, day(time.October, 16), "80.00", "80.00", "0",
			paidBy("pay_3", day(time.October, 17), "80.00", billingv1alpha1.InvoicePaymentMethodCard),
			creditNote("cn_3", day(time.October, 20), "80.00", nil)),
		// Credited, then the credit note was voided.
		invoice("ba-e", "1-0005", billingv1alpha1.InvoicePhaseOpen, day(time.October, 24), "40.00", "0", "40.00",
			creditNote("cn_4", day(time.October, 25), "10.00", day(time.October, 26))),
	}

	got := Build(Account{Invoices: invoices, CustomerBalance: "-80.00"}, now)

	want := `Oct 1 Invoice 1-0001 100.00 -> 100.00
Oct 2 Payment 1-0001 -100.00 -> 0.00 Card
Oct 5 CreditNote 1-0001 -30.00 -> -30.00
Oct 5 Refund 1-0001 30.00 -> 0.00
Oct 8 Invoice 1-0002 50.00 -> 50.00
Oct 10 Payment 1-0002 -50.00 -> 0.00 Card
Oct 12 Refund 1-0002 20.00 -> 20.00
Oct 12 RefundCredit 1-0002 -20.00 -> 0.00
Oct 14 Invoice 1-0003 200.00 -> 200.00
Oct 15 CreditNote 1-0003 -50.00 -> 150.00
Oct 16 Invoice 1-0004 80.00 -> 230.00
Oct 17 Payment 1-0004 -80.00 -> 150.00 Card
Oct 20 CreditNote 1-0004 -80.00 -> 70.00
Oct 24 Invoice 1-0005 40.00 -> 110.00
Oct 25 CreditNote 1-0005 -10.00 -> 100.00
Oct 26 CreditNoteVoid 1-0005 10.00 -> 110.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	// 150.00 and 40.00 are due, and the customer has 80.00 of credit.
	if got.Balance != "110.00" || got.BalanceMismatch != "" || got.CustomerBalance != "-80.00" {
		t.Errorf("balance %s, mismatch %q, customer balance %s; want 110.00, none and -80.00", got.Balance, got.BalanceMismatch, got.CustomerBalance)
	}
	if got.Totals.CreditNotes != "180.00" || got.Totals.Refunded != "50.00" || got.Totals.Paid != "230.00" {
		t.Errorf("totals %+v, want credit notes 180.00, refunded 50.00, paid 230.00", got.Totals)
	}
	if s := got.Entries[2].Source; s == nil || s.ID != "cn_1" || s.Number != "CN-cn_1" || s.Reason != "OrderChange" {
		t.Errorf("credit note source %+v", s)
	}
	if s := got.Entries[7].Source; s == nil || s.ID != "re_2" || s.PaymentID != "pay_2" {
		t.Errorf("refund credit source %+v, want the refund's", s)
	}
}

// A credit note on a paid invoice that was settled outside the provider,
// such as a refund by bank transfer, comes with a refund for the
// out-of-band part. That refund has the credit note's ID and no payment, and
// it puts back what the credit note took off, so the account doesn't show
// credit it doesn't hold.
func TestBuild_OutOfBandCreditNote(t *testing.T) {
	paid := func(opts ...invoiceOption) []billingv1alpha1.Invoice {
		opts = append([]invoiceOption{
			paidBy("pay_1", day(time.October, 2), "120.00", billingv1alpha1.InvoicePaymentMethodCard),
			creditNote("cn_1", day(time.October, 5), "40.00", nil),
		}, opts...)
		return []billingv1alpha1.Invoice{
			invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "120.00", "120.00", "0", opts...),
		}
	}

	got := Build(Account{Invoices: paid(
		refund("cn_1-out-of-band", billingv1alpha1.InvoiceRefundStatusSucceeded, day(time.October, 5), "40.00", "", "cn_1"),
	), CustomerBalance: "0"}, now)

	want := `Oct 1 Invoice 1-0001 120.00 -> 120.00
Oct 2 Payment 1-0001 -120.00 -> 0.00 Card
Oct 5 CreditNote 1-0001 -40.00 -> -40.00
Oct 5 Refund 1-0001 40.00 -> 0.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Balance != "0.00" || got.BalanceMismatch != "" {
		t.Errorf("balance %s, mismatch %q; want 0.00 and none", got.Balance, got.BalanceMismatch)
	}
	if got.Totals.CreditNotes != "40.00" || got.Totals.Refunded != "40.00" {
		t.Errorf("totals %+v, want credit notes 40.00 and refunded 40.00", got.Totals)
	}
	if s := got.Entries[3].Source; s == nil || s.ID != "cn_1-out-of-band" || s.PaymentID != "" {
		t.Errorf("refund source %+v, want the out-of-band refund with no payment", s)
	}

	// Had the provider left the refund out, the account would show 40.00 of
	// credit it doesn't hold, and the check would catch it.
	got = Build(Account{Invoices: paid(), CustomerBalance: "0"}, now)
	if got.Balance != "-40.00" || got.BalanceMismatch != "-40.00" {
		t.Errorf("without the refund: balance %s, mismatch %q; want -40.00 and -40.00", got.Balance, got.BalanceMismatch)
	}
}

// A chargeback takes the disputed amount back when it opens, and gives it
// back when it's won or writes it off when it's lost. An inquiry moves no
// money. While a chargeback is open its amount is owed.
func TestBuild_Disputes(t *testing.T) {
	invoices := []billingv1alpha1.Invoice{
		invoice("ba-x", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.October, 20), "40.00", "40.00", "0",
			paidBy("pay_x", day(time.October, 21), "40.00", billingv1alpha1.InvoicePaymentMethodCard),
			dispute("dp_lost", billingv1alpha1.InvoiceDisputeStatusLost, day(time.November, 6), day(time.November, 25), "40.00", "pay_x")),
		invoice("ba-y", "1-0002", billingv1alpha1.InvoicePhasePaid, day(time.November, 1), "100.00", "100.00", "0",
			paidBy("pay_y", day(time.November, 2), "100.00", billingv1alpha1.InvoicePaymentMethodCard),
			dispute("dp_inquiry", billingv1alpha1.InvoiceDisputeStatusInquiry, day(time.November, 3), nil, "100.00", "pay_y"),
			dispute("dp_open", billingv1alpha1.InvoiceDisputeStatusOpen, day(time.November, 10), nil, "100.00", "pay_y")),
		invoice("ba-z", "1-0003", billingv1alpha1.InvoicePhasePaid, day(time.November, 3), "60.00", "60.00", "0",
			paidBy("pay_z", day(time.November, 4), "60.00", billingv1alpha1.InvoicePaymentMethodCard),
			dispute("dp_won", billingv1alpha1.InvoiceDisputeStatusWon, day(time.November, 5), day(time.November, 20), "60.00", "pay_z")),
	}

	got := Build(Account{Invoices: invoices}, now)

	want := `Oct 20 Invoice 1-0001 40.00 -> 40.00
Oct 21 Payment 1-0001 -40.00 -> 0.00 Card
Nov 1 Invoice 1-0002 100.00 -> 100.00
Nov 2 Payment 1-0002 -100.00 -> 0.00 Card
Nov 3 Invoice 1-0003 60.00 -> 60.00
Nov 4 Payment 1-0003 -60.00 -> 0.00 Card
Nov 5 Dispute 1-0003 60.00 -> 60.00
Nov 6 Dispute 1-0001 40.00 -> 100.00
Nov 10 Dispute 1-0002 100.00 -> 200.00
Nov 20 DisputeWon 1-0003 -60.00 -> 140.00
Nov 25 DisputeLost 1-0001 -40.00 -> 100.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Balance != "100.00" || got.BalanceMismatch != "" {
		t.Errorf("balance %s, mismatch %q; want 100.00 under the open chargeback, and none", got.Balance, got.BalanceMismatch)
	}
	if got.Totals.Disputed != "140.00" || got.Totals.Voided != "40.00" {
		t.Errorf("totals %+v, want disputed 140.00 and voided 40.00", got.Totals)
	}
}

// Changes to the customer's balance that aren't tied to an invoice are
// entries of their own, and credit on the balance is carried onto the next
// invoice without an entry: its amountDue is already lower.
func TestBuild_CustomerBalance(t *testing.T) {
	invoices := []billingv1alpha1.Invoice{
		invoice("ba-p", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.November, 1), "100.00", "100.00", "0",
			paidBy("pay_1", day(time.November, 2), "100.00", billingv1alpha1.InvoicePaymentMethodBankTransfer)),
		// 65.00 of credit was applied when it was issued.
		invoice("ba-q", "1-0002", billingv1alpha1.InvoicePhaseOpen, day(time.December, 1), "200.00", "0", "135.00"),
	}
	changes := []BalanceChange{
		{ID: "cbtxn_1", Kind: BalanceChangeOverpayment, Time: day(time.November, 2).Time, Amount: "-25.00", InvoiceName: "ba-p"},
		{ID: "cbtxn_2", Kind: BalanceChangeAdjustment, Time: day(time.November, 15).Time, Amount: "-50.00"},
		{ID: "cbtxn_3", Kind: BalanceChangeAdjustment, Time: day(time.November, 16).Time, Amount: "10.00"},
	}

	got := Build(Account{Invoices: invoices, CustomerBalance: "0", BalanceChanges: changes}, now)

	want := `Nov 1 Invoice 1-0001 100.00 -> 100.00
Nov 2 Payment 1-0001 -100.00 -> 0.00 BankTransfer
Nov 2 Overpayment 1-0001 -25.00 -> -25.00
Nov 15 BalanceAdjustment - -50.00 -> -75.00
Nov 16 BalanceAdjustment - 10.00 -> -65.00
Dec 1 Invoice 1-0002 200.00 -> 135.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.Balance != "135.00" || got.BalanceMismatch != "" || got.CustomerBalance != "0.00" {
		t.Errorf("balance %s, mismatch %q, customer balance %s; want 135.00, none and 0.00", got.Balance, got.BalanceMismatch, got.CustomerBalance)
	}
	if got.Totals.Paid != "125.00" || got.Totals.Adjusted != "-40.00" {
		t.Errorf("totals %+v, want paid 125.00 and adjusted -40.00", got.Totals)
	}
	if s := got.Entries[3].Source; s == nil || s.ID != "cbtxn_2" || s.Description != "" {
		t.Errorf("adjustment source %+v", s)
	}
}

// Account credit an invoice used is its Credit entry, and nothing else: a
// provider that moves it through the customer's balance leaves that out of
// BalanceChanges. Reporting it as well counts the credit twice, which the
// balance check catches. Voiding the invoice gives its credit back.
func TestBuild_AccountCredit(t *testing.T) {
	used := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseOpen, day(time.November, 1), "125.00", "0", "25.00",
		credited("100.00"))
	void := invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhaseVoid, day(time.November, 5), "60.00", "0", "0",
		credited("0.00"), voided(day(time.November, 6), billingv1alpha1.InvoiceVoidReasonVoided))
	account := Account{Invoices: []billingv1alpha1.Invoice{used, void}, CustomerBalance: "0"}

	got := Build(account, now)

	want := `Nov 1 Invoice 1-0001 125.00 -> 125.00
Nov 1 Credit 1-0001 -100.00 -> 25.00
Nov 5 Invoice 1-0002 60.00 -> 85.00
Nov 6 Void 1-0002 -60.00 -> 25.00
`
	if diff := lines(got); diff != want {
		t.Errorf("entries:\n%s\nwant:\n%s", diff, want)
	}
	if got.BalanceMismatch != "" || got.Totals.Credited != "100.00" {
		t.Errorf("mismatch %q, credited %s; want none and 100.00", got.BalanceMismatch, got.Totals.Credited)
	}

	account.BalanceChanges = []BalanceChange{
		{ID: "cbtxn_1", Kind: BalanceChangeAdjustment, Time: day(time.November, 1).Time, Amount: "-100.00"},
	}
	if got := Build(account, now); got.BalanceMismatch != "-100.00" {
		t.Errorf("mismatch %q with the credit reported twice, want -100.00", got.BalanceMismatch)
	}
}

// An invoice too small to charge is marked paid and carried onto the
// customer's balance. The ledger still owes it, and the customer balance
// accounts for it.
func TestBuild_TooSmallToCharge(t *testing.T) {
	inv := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.November, 1), "0.30", "0", "0")

	got := Build(Account{Invoices: []billingv1alpha1.Invoice{inv}, CustomerBalance: "0.30"}, now)

	if got.Balance != "0.30" || got.BalanceMismatch != "" {
		t.Errorf("balance %s, mismatch %q; want 0.30 and none", got.Balance, got.BalanceMismatch)
	}

	// Without the customer balance the ledger can't account for it.
	got = Build(Account{Invoices: []billingv1alpha1.Invoice{inv}}, now)
	if got.BalanceMismatch != "0.30" || got.CustomerBalance != "" {
		t.Errorf("mismatch %q, customer balance %q; want 0.30 and unset", got.BalanceMismatch, got.CustomerBalance)
	}
}

// Aging splits what's due on open invoices by how many whole days past their
// due date they are. Invoice entries carry their due date.
func TestBuild_Aging(t *testing.T) {
	invoices := []billingv1alpha1.Invoice{
		invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseOpen, day(time.December, 1), "10.00", "0", "10.00"),
		invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhaseOpen, day(time.December, 1), "20.00", "0", "20.00", dueOn(day(time.December, 10))),
		invoice("ba-c", "1-0003", billingv1alpha1.InvoicePhasePastDue, day(time.November, 1), "30.00", "0", "30.00", dueOn(day(time.December, 3))),
		// 30 days and 9 hours overdue.
		invoice("ba-d", "1-0004", billingv1alpha1.InvoicePhasePastDue, day(time.October, 1), "40.00", "0", "40.00", dueOn(day(time.November, 4))),
		invoice("ba-e", "1-0005", billingv1alpha1.InvoicePhasePastDue, day(time.October, 1), "50.00", "0", "50.00", dueOn(day(time.November, 3))),
		// 90 days and 9 hours overdue.
		invoice("ba-f", "1-0006", billingv1alpha1.InvoicePhasePastDue, day(time.August, 1), "60.00", "0", "60.00", dueOn(day(time.September, 5))),
		invoice("ba-g", "1-0007", billingv1alpha1.InvoicePhasePastDue, day(time.July, 1), "75.00", "5.00", "70.00", dueOn(day(time.August, 1)),
			paidBy("pay_1", day(time.August, 2), "5.00", billingv1alpha1.InvoicePaymentMethodCard)),
		// Paid, so not aged.
		invoice("ba-h", "1-0008", billingv1alpha1.InvoicePhasePaid, day(time.July, 1), "99.00", "99.00", "0", dueOn(day(time.August, 1)),
			paidBy("pay_2", day(time.December, 2), "99.00", billingv1alpha1.InvoicePaymentMethodCard)),
	}

	got := Build(Account{Invoices: invoices}, now)

	want := usagev1alpha1.LedgerAging{Current: "30.00", Overdue1To30: "70.00", Overdue31To60: "50.00", Overdue61To90: "60.00", OverdueOver90: "70.00"}
	if got.Aging != want {
		t.Errorf("aging %+v, want %+v", got.Aging, want)
	}
	found := false
	for _, e := range got.Entries {
		if e.Type != usagev1alpha1.LedgerEntryInvoice || e.InvoiceRef.Name != "ba-b" {
			continue
		}
		found = true
		if e.DueDate == nil || !e.DueDate.Equal(day(time.December, 10)) {
			t.Errorf("invoice entry due date %v, want Dec 10", e.DueDate)
		}
	}
	if !found {
		t.Error("no Invoice entry for ba-b")
	}
}

// A payment's reference reaches its ledger entry, so a bank transfer can be
// matched to the bank statement.
func TestBuild_PaymentReference(t *testing.T) {
	inv := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhasePaid, day(time.November, 1), "500.00", "500.00", "0",
		paidBy("pay_1", day(time.November, 9), "500.00", billingv1alpha1.InvoicePaymentMethodBankTransfer))
	inv.Status.Payments[0].Reference = "ACME REMIT 1-0001"

	got := Build(Account{Invoices: []billingv1alpha1.Invoice{inv}}, now)

	if p := got.Entries[1].Payment; p == nil || p.Reference != "ACME REMIT 1-0001" || p.MethodType != "BankTransfer" {
		t.Errorf("payment %+v, want the bank transfer's reference", p)
	}
}
