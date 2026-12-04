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

// lines renders a ledger's entries one per line, for comparing whole
// ledgers in a test.
func lines(status usagev1alpha1.BillingAccountLedgerStatus) string {
	var b strings.Builder
	for _, e := range status.Entries {
		how := ""
		if e.Payment != nil && e.Payment.MethodType != "" {
			how = " " + e.Payment.MethodType
		}
		fmt.Fprintf(&b, "%s %s %s %s -> %s%s\n", e.Time.UTC().Format("Jan 2"), e.Type, e.InvoiceRef.Number, e.Amount, e.Balance, how)
	}
	return b.String()
}

// The account in the staff portal's ledger mockup: a contract's first
// invoice, a part payment paid off late, credit applied, a staff charge, an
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

	got := Build(invoices, now)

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
	wantTotals := usagev1alpha1.LedgerTotals{Invoiced: "39173.59", Paid: "23177.57", Credited: "500.00", Voided: "300.00"}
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
	got := Build(nil, now)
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

	got := Build(invoices, now)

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
	wantTotals := usagev1alpha1.LedgerTotals{Invoiced: "13.364", Paid: "12.349", Credited: "0.005", Voided: "1.001"}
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
			t.Errorf("entries add up to %s after %s %s, but its balance says %s", sum.FloatString(3), e.Type, e.InvoiceRef.Number, e.Balance)
		}
	}
}

// A currency without decimal places is written without any, and an amount
// written with fewer places than the others is padded to match them.
func TestBuild_KeepsInvoicePrecision(t *testing.T) {
	jpy := invoice("ba-a", "1-0001", billingv1alpha1.InvoicePhaseOpen, day(time.October, 1), "1500", "0", "1500")
	jpy.Status.CurrencyCode = "JPY"
	got := Build([]billingv1alpha1.Invoice{jpy}, now)
	if got.Entries[0].Amount != "1500" || got.Balance != "1500" || got.OpeningBalance != "0" || got.Totals.Paid != "0" {
		t.Errorf("zero-decimal ledger: %+v", got)
	}

	// The provider writes a paid invoice's amountDue as "0".
	usd := invoice("ba-b", "1-0002", billingv1alpha1.InvoicePhasePaid, day(time.October, 1), "10.50", "10.50", "0",
		paidBy("pay_1", day(time.October, 2), "10.5", billingv1alpha1.InvoicePaymentMethodCard))
	got = Build([]billingv1alpha1.Invoice{usd}, now)
	if got.Entries[1].Amount != "-10.50" || got.Balance != "0.00" {
		t.Errorf("mixed precision: payment %s, balance %s; want -10.50 and 0.00", got.Entries[1].Amount, got.Balance)
	}
}

// An object a provider has created and not yet given a status isn't an
// invoice anyone owes.
func TestBuild_SkipsUnissued(t *testing.T) {
	draft := billingv1alpha1.Invoice{ObjectMeta: metav1.ObjectMeta{Name: "ba-2026-12"}}
	draft.Status.Total = "120.00"
	got := Build([]billingv1alpha1.Invoice{draft}, now)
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

	got := Build([]billingv1alpha1.Invoice{open, inv}, now)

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

	got := Build([]billingv1alpha1.Invoice{written, legacy}, now)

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

	got := Build([]billingv1alpha1.Invoice{inv}, now)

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

	got := Build(invoices, now)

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
