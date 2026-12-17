// SPDX-License-Identifier: AGPL-3.0-only

// Package ledger works out a BillingAccountLedger from a billing account's
// Invoices and the changes its provider made to the customer's balance. The
// rules live here, with billing's types, so every server that answers a
// BillingAccountLedger gives the same answer.
package ledger

import (
	"math/big"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// MaxEntries is the most entries a ledger returns. An account with more
// gets its newest, and an opening balance that carries the rest.
const MaxEntries = 1000

// Account is what a ledger is worked out from.
type Account struct {
	// Invoices are the account's invoices. They must all be the account's:
	// Build doesn't filter them.
	Invoices []billingv1alpha1.Invoice

	// CustomerBalance is the balance the provider holds for the customer
	// outside any invoice, as a signed decimal string: positive for what
	// they owe, negative for credit. Empty when the provider doesn't know,
	// and then the balance check leaves it out.
	CustomerBalance string

	// BalanceChanges are the provider's changes to the customer's balance
	// that aren't an invoice's amounts moving to or from it. A provider
	// leaves out a balance applied to an invoice, an invoice too small to
	// charge carried to the next one, and a credit note credited to the
	// balance: the invoice and the credit note already count those. It also
	// leaves out account credit it put on the balance for an invoice to use,
	// or took back: the invoice's creditsApplied counts that.
	BalanceChanges []BalanceChange
}

// BalanceChangeKind is what a change to the customer's balance was.
type BalanceChangeKind string

const (
	// BalanceChangeAdjustment is a change staff made: a goodwill credit, a
	// debit, or a balance brought over from another system.
	BalanceChangeAdjustment BalanceChangeKind = "Adjustment"
	// BalanceChangeOverpayment is money paid beyond what an invoice asked
	// for, kept as credit.
	BalanceChangeOverpayment BalanceChangeKind = "Overpayment"
)

// BalanceChange is one change to the customer's balance with the provider.
// It has no description: the note staff write on a balance change isn't
// shown to the customer anywhere, and everyone who can read invoices can
// read the ledger.
type BalanceChange struct {
	// ID is the provider's identifier for the change.
	ID string
	// Kind is Adjustment or Overpayment.
	Kind BalanceChangeKind
	// Time is when it was made.
	Time time.Time
	// Amount is the change as a signed decimal string, signed as the
	// ledger's amounts are: positive adds to what the customer owes,
	// negative credits them.
	Amount string
	// InvoiceName names the Invoice an overpayment came from, when there
	// is one.
	InvoiceName string
}

// Build works out the account's ledger as of now.
//
// An invoice adds its total when it's issued. Each payment that succeeded
// takes its amount off, as do credit applied to the invoice and its credit
// notes. A refund adds its amount back, since the payment it came from no
// longer counts; a refund made without a credit note leaves the invoice
// charged in full at the provider, so it's followed by an entry that takes
// it off, as a credit note would have. A chargeback adds the disputed
// amount when it opens and takes it off again when it's decided, won or
// lost. An invoice that's voided or written off takes off whatever was
// still open on it, so it ends at zero. An invoice that was never issued
// (it has no number, no issue time and no phase) is left out.
//
// Changes staff made to the customer's balance, and overpayments kept as
// credit, are entries of their own.
//
// Invoices from before providers reported payments have none listed: for
// those, amountPaid is taken as one payment at paidAt.
//
// Amounts keep their precision and are never rounded: see places.
func Build(account Account, now time.Time) usagev1alpha1.BillingAccountLedgerStatus {
	decimals := places(account)
	write := func(r *big.Rat) string { return r.FloatString(decimals) }

	var entries []entry
	// owed is what the account should owe now, from what the provider says
	// is still to collect. The ledger's balance is checked against it.
	owed := new(big.Rat)
	aging := newAging()
	currency := ""
	numbers := map[string]string{}
	for i := range account.Invoices {
		inv := &account.Invoices[i]
		if !issued(inv) {
			continue
		}
		numbers[inv.Name] = inv.Status.Number
		if currency == "" {
			currency = inv.Status.CurrencyCode
		}
		entries = append(entries, invoiceEntries(inv)...)
		if inv.Status.Phase == billingv1alpha1.InvoicePhaseOpen || inv.Status.Phase == billingv1alpha1.InvoicePhasePastDue {
			due := amountDue(inv)
			owed.Add(owed, due)
			aging.add(inv.Status.DueDate, due, now)
		}
		for _, d := range inv.Status.Disputes {
			if d.Status == billingv1alpha1.InvoiceDisputeStatusOpen {
				owed.Add(owed, parse(d.Amount))
			}
		}
	}
	for _, c := range account.BalanceChanges {
		entries = append(entries, balanceEntry(c, numbers))
	}
	owed.Add(owed, parse(account.CustomerBalance))

	// Oldest first. Entries at the same instant keep an invoice's own order
	// (issued, credited, paid, refunded, disputed, voided), and invoices go
	// by name.
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.time.Equal(b.time) {
			return a.time.Before(b.time)
		}
		if a.invoice != b.invoice {
			return a.invoice < b.invoice
		}
		return a.order < b.order
	})

	status := usagev1alpha1.BillingAccountLedgerStatus{
		RetrievedAt: metav1.NewTime(now),
		Currency:    currency,
	}
	if account.CustomerBalance != "" {
		status.CustomerBalance = write(parse(account.CustomerBalance))
	}
	opening := new(big.Rat)
	if len(entries) > MaxEntries {
		cut := len(entries) - MaxEntries
		for _, e := range entries[:cut] {
			opening.Add(opening, e.amount)
		}
		entries = entries[cut:]
		status.Truncated = true
	}

	balance := new(big.Rat).Set(opening)
	t := newTotals()
	status.Entries = make([]usagev1alpha1.LedgerEntry, 0, len(entries))
	for _, e := range entries {
		balance.Add(balance, e.amount)
		t.add(e)
		out := usagev1alpha1.LedgerEntry{
			Time:    metav1.NewTime(e.time),
			Type:    e.kind,
			Amount:  write(e.amount),
			Balance: write(balance),
			Payment: e.payment,
			Source:  e.source,
		}
		if e.ref.Name != "" {
			ref := e.ref
			out.InvoiceRef = &ref
		}
		if e.dueDate != nil {
			out.DueDate = e.dueDate.DeepCopy()
		}
		status.Entries = append(status.Entries, out)
	}
	if len(status.Entries) == 0 {
		status.Entries = nil
	}

	status.OpeningBalance = write(opening)
	status.Balance = write(balance)
	status.Totals = t.write(write)
	status.Aging = aging.write(write)
	if diff := new(big.Rat).Sub(balance, owed); diff.Sign() != 0 {
		status.BalanceMismatch = write(diff)
	}
	return status
}

// entry is a ledger entry before its running balance is known.
type entry struct {
	time    time.Time
	invoice string
	// order places an invoice's entries that share a time.
	order   int
	kind    usagev1alpha1.LedgerEntryType
	amount  *big.Rat
	ref     usagev1alpha1.LedgerInvoiceRef
	dueDate *metav1.Time
	payment *usagev1alpha1.LedgerPayment
	source  *usagev1alpha1.LedgerSource
}

const (
	orderInvoice = iota
	orderCredit
	orderCreditNote
	orderPayment
	orderRefund
	orderRefundCredit
	orderDispute
	orderDisputeClosed
	orderCreditNoteVoid
	orderVoid
)

// issued reports whether an invoice ever counted towards the balance: a
// provider issued it, rather than it being a draft or an object without
// status yet.
func issued(inv *billingv1alpha1.Invoice) bool {
	return inv.Status.IssuedAt != nil || inv.Status.Number != "" || inv.Status.Phase != ""
}

// issuedAt is when an invoice was issued, or when its object was created
// for an invoice from before providers reported that.
func issuedAt(inv *billingv1alpha1.Invoice) time.Time {
	if inv.Status.IssuedAt != nil {
		return inv.Status.IssuedAt.Time
	}
	return inv.CreationTimestamp.Time
}

func invoiceEntries(inv *billingv1alpha1.Invoice) []entry {
	ref := usagev1alpha1.LedgerInvoiceRef{Name: inv.Name, Number: inv.Status.Number}
	at := issuedAt(inv)
	total := parse(inv.Status.Total)
	entries := []entry{{
		time: at, invoice: inv.Name, order: orderInvoice,
		kind: usagev1alpha1.LedgerEntryInvoice, amount: total, ref: ref,
		dueDate: inv.Status.DueDate,
	}}
	add := func(e entry) {
		e.invoice, e.ref = inv.Name, ref
		entries = append(entries, e)
	}
	// open is what's still to collect on the invoice, for a void.
	open := new(big.Rat).Set(total)

	if credit := parse(inv.Status.CreditsApplied); credit.Sign() > 0 {
		add(entry{time: at, order: orderCredit, kind: usagev1alpha1.LedgerEntryCredit, amount: neg(credit)})
		open.Sub(open, credit)
	}

	for _, cn := range inv.Status.CreditNotes {
		amount := parse(cn.Amount)
		if amount.Sign() == 0 {
			continue
		}
		source := &usagev1alpha1.LedgerSource{ID: cn.ID, Number: cn.Number, Reason: string(cn.Reason), Description: cn.Memo}
		add(entry{
			time: cn.IssuedAt.Time, order: orderCreditNote,
			kind: usagev1alpha1.LedgerEntryCreditNote, amount: neg(amount), source: source,
		})
		if cn.Status != billingv1alpha1.InvoiceCreditNoteStatusVoid {
			open.Sub(open, amount)
			continue
		}
		voided := cn.IssuedAt.Time
		if cn.VoidedAt != nil {
			voided = cn.VoidedAt.Time
		}
		add(entry{
			time: voided, order: orderCreditNoteVoid,
			kind: usagev1alpha1.LedgerEntryCreditNoteVoid, amount: amount, source: source,
		})
	}

	for _, p := range payments(inv) {
		add(entry{
			time: p.time, order: orderPayment,
			kind: usagev1alpha1.LedgerEntryPayment, amount: neg(p.amount), payment: p.detail,
		})
		open.Sub(open, p.amount)
	}

	for _, r := range inv.Status.Refunds {
		amount := parse(r.Amount)
		if r.Status != billingv1alpha1.InvoiceRefundStatusSucceeded || amount.Sign() == 0 {
			continue
		}
		source := &usagev1alpha1.LedgerSource{ID: r.ID, Reason: string(r.Reason), PaymentID: r.PaymentID}
		add(entry{
			time: r.Time.Time, order: orderRefund,
			kind: usagev1alpha1.LedgerEntryRefund, amount: amount, source: source,
		})
		if r.CreditNoteID == "" {
			add(entry{
				time: r.Time.Time, order: orderRefundCredit,
				kind: usagev1alpha1.LedgerEntryRefundCredit, amount: neg(amount), source: source,
			})
		}
	}

	for _, d := range inv.Status.Disputes {
		amount := parse(d.Amount)
		if d.Status == billingv1alpha1.InvoiceDisputeStatusInquiry || amount.Sign() == 0 {
			continue
		}
		source := &usagev1alpha1.LedgerSource{ID: d.ID, Reason: d.Reason, PaymentID: d.PaymentID}
		add(entry{
			time: d.OpenedAt.Time, order: orderDispute,
			kind: usagev1alpha1.LedgerEntryDispute, amount: amount, source: source,
		})
		closed := d.OpenedAt.Time
		if d.ClosedAt != nil {
			closed = d.ClosedAt.Time
		}
		switch d.Status {
		case billingv1alpha1.InvoiceDisputeStatusWon:
			add(entry{
				time: closed, order: orderDisputeClosed,
				kind: usagev1alpha1.LedgerEntryDisputeWon, amount: neg(amount), source: source,
			})
		case billingv1alpha1.InvoiceDisputeStatusLost:
			add(entry{
				time: closed, order: orderDisputeClosed,
				kind: usagev1alpha1.LedgerEntryDisputeLost, amount: neg(amount), source: source,
			})
		}
	}

	if inv.Status.Phase == billingv1alpha1.InvoicePhaseVoid && open.Sign() != 0 {
		kind := usagev1alpha1.LedgerEntryVoid
		if inv.Status.VoidReason == billingv1alpha1.InvoiceVoidReasonUncollectible {
			kind = usagev1alpha1.LedgerEntryWriteOff
		}
		add(entry{time: voidedAt(inv, entries), order: orderVoid, kind: kind, amount: neg(open)})
	}
	return entries
}

// balanceEntry is the entry for a change to the customer's balance.
// numbers holds the account's invoice numbers by name.
func balanceEntry(c BalanceChange, numbers map[string]string) entry {
	kind := usagev1alpha1.LedgerEntryBalanceAdjustment
	if c.Kind == BalanceChangeOverpayment {
		kind = usagev1alpha1.LedgerEntryOverpayment
	}
	e := entry{
		time: c.Time, invoice: c.InvoiceName, order: orderPayment,
		kind: kind, amount: parse(c.Amount),
		source: &usagev1alpha1.LedgerSource{ID: c.ID},
	}
	if c.InvoiceName != "" {
		e.ref = usagev1alpha1.LedgerInvoiceRef{Name: c.InvoiceName, Number: numbers[c.InvoiceName]}
	}
	return e
}

// voidedAt is when a Void invoice was voided. One from before providers
// reported that is placed at its latest entry, so it closes straight after
// whatever is known to have happened to it.
func voidedAt(inv *billingv1alpha1.Invoice, entries []entry) time.Time {
	if inv.Status.VoidedAt != nil {
		return inv.Status.VoidedAt.Time
	}
	latest := entries[0].time
	for _, e := range entries[1:] {
		if e.time.After(latest) {
			latest = e.time
		}
	}
	return latest
}

type payment struct {
	time   time.Time
	amount *big.Rat
	detail *usagev1alpha1.LedgerPayment
}

// payments are the payments that were collected on an invoice. When the
// invoice lists none but says an amount was paid, that amount is one
// payment at paidAt, or at the issue time when there's no paidAt either.
func payments(inv *billingv1alpha1.Invoice) []payment {
	var out []payment
	for _, p := range inv.Status.Payments {
		if p.Status != billingv1alpha1.InvoicePaymentStatusSucceeded {
			continue
		}
		amount := parse(p.Amount)
		if amount.Sign() == 0 {
			continue
		}
		detail := &usagev1alpha1.LedgerPayment{ID: p.ID, Reference: p.Reference}
		if m := p.Method; m != nil {
			detail.MethodType = string(m.Type)
			detail.Brand = m.Brand
			detail.Last4 = m.Last4
			detail.BankName = m.BankName
		}
		out = append(out, payment{time: p.Time.Time, amount: amount, detail: detail})
	}
	if len(inv.Status.Payments) > 0 {
		return out
	}
	paid := parse(inv.Status.AmountPaid)
	if paid.Sign() <= 0 {
		return nil
	}
	at := issuedAt(inv)
	if inv.Status.PaidAt != nil {
		at = inv.Status.PaidAt.Time
	}
	return []payment{{time: at, amount: paid}}
}

// amountDue is what's left to pay on an open invoice: its amountDue, or its
// total while the provider hasn't set one.
func amountDue(inv *billingv1alpha1.Invoice) *big.Rat {
	if inv.Status.AmountDue == "" {
		return parse(inv.Status.Total)
	}
	return parse(inv.Status.AmountDue)
}

// totals adds up entries by kind.
type totals struct {
	invoiced, paid, credited, creditNotes, refunded, disputed, voided, adjusted *big.Rat
}

func newTotals() *totals {
	return &totals{
		invoiced: new(big.Rat), paid: new(big.Rat), credited: new(big.Rat), creditNotes: new(big.Rat),
		refunded: new(big.Rat), disputed: new(big.Rat), voided: new(big.Rat), adjusted: new(big.Rat),
	}
}

func (t *totals) add(e entry) {
	switch e.kind {
	case usagev1alpha1.LedgerEntryInvoice:
		t.invoiced.Add(t.invoiced, e.amount)
	case usagev1alpha1.LedgerEntryPayment, usagev1alpha1.LedgerEntryOverpayment:
		t.paid.Sub(t.paid, e.amount)
	case usagev1alpha1.LedgerEntryCredit:
		t.credited.Sub(t.credited, e.amount)
	case usagev1alpha1.LedgerEntryCreditNote, usagev1alpha1.LedgerEntryRefundCredit, usagev1alpha1.LedgerEntryCreditNoteVoid:
		t.creditNotes.Sub(t.creditNotes, e.amount)
	case usagev1alpha1.LedgerEntryRefund:
		t.refunded.Add(t.refunded, e.amount)
	case usagev1alpha1.LedgerEntryDispute, usagev1alpha1.LedgerEntryDisputeWon:
		t.disputed.Add(t.disputed, e.amount)
	case usagev1alpha1.LedgerEntryVoid, usagev1alpha1.LedgerEntryWriteOff, usagev1alpha1.LedgerEntryDisputeLost:
		t.voided.Sub(t.voided, e.amount)
	case usagev1alpha1.LedgerEntryBalanceAdjustment:
		t.adjusted.Add(t.adjusted, e.amount)
	}
}

func (t *totals) write(write func(*big.Rat) string) usagev1alpha1.LedgerTotals {
	return usagev1alpha1.LedgerTotals{
		Invoiced:    write(t.invoiced),
		Paid:        write(t.paid),
		Credited:    write(t.credited),
		CreditNotes: write(t.creditNotes),
		Refunded:    write(t.refunded),
		Disputed:    write(t.disputed),
		Voided:      write(t.voided),
		Adjusted:    write(t.adjusted),
	}
}

// aging splits what's owed on open invoices by days overdue.
type aging struct {
	current, upTo30, upTo60, upTo90, over90 *big.Rat
}

func newAging() *aging {
	return &aging{current: new(big.Rat), upTo30: new(big.Rat), upTo60: new(big.Rat), upTo90: new(big.Rat), over90: new(big.Rat)}
}

// add puts amount in its bucket. An invoice is overdue once its due date
// has passed, and counts whole days from then: one due a few hours ago is
// in the first bucket, and one due exactly 30 days ago is too.
func (a *aging) add(due *metav1.Time, amount *big.Rat, now time.Time) {
	bucket := a.current
	if due != nil && now.After(due.Time) {
		switch days := int(now.Sub(due.Time) / (24 * time.Hour)); {
		case days <= 30:
			bucket = a.upTo30
		case days <= 60:
			bucket = a.upTo60
		case days <= 90:
			bucket = a.upTo90
		default:
			bucket = a.over90
		}
	}
	bucket.Add(bucket, amount)
}

func (a *aging) write(write func(*big.Rat) string) usagev1alpha1.LedgerAging {
	return usagev1alpha1.LedgerAging{
		Current:       write(a.current),
		Overdue1To30:  write(a.upTo30),
		Overdue31To60: write(a.upTo60),
		Overdue61To90: write(a.upTo90),
		OverdueOver90: write(a.over90),
	}
}

func neg(r *big.Rat) *big.Rat { return new(big.Rat).Neg(r) }

// parse reads a decimal string. An empty or malformed one is zero: the
// CRD's patterns keep malformed amounts out.
func parse(amount string) *big.Rat {
	r, ok := new(big.Rat).SetString(amount)
	if !ok {
		return new(big.Rat)
	}
	return r
}

// places is how many decimal places the ledger's amounts are written with:
// as many as the most precise amount it's worked out from. A provider
// writes amounts in their currency's precision (two places for USD, three
// for KWD, none for JPY), so the ledger keeps that precision instead of
// assuming one. Every amount in the ledger is a sum or difference of those
// amounts, so none of them is rounded, and what a reader adds up from the
// entries is the balance.
func places(account Account) int {
	n := scale(account.CustomerBalance)
	for _, c := range account.BalanceChanges {
		n = max(n, scale(c.Amount))
	}
	for i := range account.Invoices {
		inv := &account.Invoices[i]
		if !issued(inv) {
			continue
		}
		s := &inv.Status
		n = max(n, scale(s.Total), scale(s.AmountPaid), scale(s.AmountDue), scale(s.CreditsApplied))
		for _, p := range s.Payments {
			n = max(n, scale(p.Amount))
		}
		for _, cn := range s.CreditNotes {
			n = max(n, scale(cn.Amount))
		}
		for _, r := range s.Refunds {
			n = max(n, scale(r.Amount))
		}
		for _, d := range s.Disputes {
			n = max(n, scale(d.Amount))
		}
	}
	return n
}

// scale is how many decimal places a decimal string is written with.
func scale(amount string) int {
	if i := strings.IndexByte(amount, '.'); i >= 0 {
		return len(amount) - i - 1
	}
	return 0
}
