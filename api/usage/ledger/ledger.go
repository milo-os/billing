// SPDX-License-Identifier: AGPL-3.0-only

// Package ledger works out a BillingAccountLedger from a billing account's
// Invoices. The rules live here, with billing's types, so every server that
// answers a BillingAccountLedger gives the same answer.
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

// Build works out the ledger of the billing account the invoices belong to,
// as of now. The invoices must all be the account's; Build doesn't filter
// them.
//
// An invoice adds its total when it's issued. Each payment that succeeded
// takes its amount off, as does credit applied to the invoice. An invoice
// that's voided or written off takes off whatever was still open on it, so
// it ends at zero. An invoice that was never issued (it has no number, no
// issue time and no phase) is left out.
//
// Invoices from before providers reported payments have none listed: for
// those, amountPaid is taken as one payment at paidAt.
//
// Amounts keep the invoices' precision and are never rounded: see places.
func Build(invoices []billingv1alpha1.Invoice, now time.Time) usagev1alpha1.BillingAccountLedgerStatus {
	decimals := places(invoices)
	write := func(r *big.Rat) string { return r.FloatString(decimals) }

	var entries []entry
	owed := new(big.Rat)
	currency := ""
	for i := range invoices {
		inv := &invoices[i]
		if !issued(inv) {
			continue
		}
		if currency == "" {
			currency = inv.Status.CurrencyCode
		}
		entries = append(entries, invoiceEntries(inv)...)
		if inv.Status.Phase == billingv1alpha1.InvoicePhaseOpen || inv.Status.Phase == billingv1alpha1.InvoicePhasePastDue {
			owed.Add(owed, amountDue(inv))
		}
	}

	// Oldest first. Entries at the same instant keep an invoice's own order
	// (issued, credited, paid, voided), and invoices go by name.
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
	invoiced, paid, credited, voided := new(big.Rat), new(big.Rat), new(big.Rat), new(big.Rat)
	status.Entries = make([]usagev1alpha1.LedgerEntry, 0, len(entries))
	for _, e := range entries {
		balance.Add(balance, e.amount)
		switch e.kind {
		case usagev1alpha1.LedgerEntryInvoice:
			invoiced.Add(invoiced, e.amount)
		case usagev1alpha1.LedgerEntryPayment:
			paid.Sub(paid, e.amount)
		case usagev1alpha1.LedgerEntryCredit:
			credited.Sub(credited, e.amount)
		case usagev1alpha1.LedgerEntryVoid, usagev1alpha1.LedgerEntryWriteOff:
			voided.Sub(voided, e.amount)
		}
		status.Entries = append(status.Entries, usagev1alpha1.LedgerEntry{
			Time:       metav1.NewTime(e.time),
			Type:       e.kind,
			Amount:     write(e.amount),
			Balance:    write(balance),
			InvoiceRef: e.ref,
			Payment:    e.payment,
		})
	}
	if len(status.Entries) == 0 {
		status.Entries = nil
	}

	status.OpeningBalance = write(opening)
	status.Balance = write(balance)
	status.Totals = usagev1alpha1.LedgerTotals{
		Invoiced: write(invoiced),
		Paid:     write(paid),
		Credited: write(credited),
		Voided:   write(voided),
	}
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
	payment *usagev1alpha1.LedgerPayment
}

const (
	orderInvoice = iota
	orderCredit
	orderPayment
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
	}}
	open := new(big.Rat).Set(total)

	if credit := parse(inv.Status.CreditsApplied); credit.Sign() > 0 {
		entries = append(entries, entry{
			time: at, invoice: inv.Name, order: orderCredit,
			kind: usagev1alpha1.LedgerEntryCredit, amount: new(big.Rat).Neg(credit), ref: ref,
		})
		open.Sub(open, credit)
	}

	for _, p := range payments(inv) {
		entries = append(entries, entry{
			time: p.time, invoice: inv.Name, order: orderPayment,
			kind: usagev1alpha1.LedgerEntryPayment, amount: new(big.Rat).Neg(p.amount), ref: ref,
			payment: p.detail,
		})
		open.Sub(open, p.amount)
	}

	if inv.Status.Phase == billingv1alpha1.InvoicePhaseVoid && open.Sign() != 0 {
		kind := usagev1alpha1.LedgerEntryVoid
		if inv.Status.VoidReason == billingv1alpha1.InvoiceVoidReasonUncollectible {
			kind = usagev1alpha1.LedgerEntryWriteOff
		}
		entries = append(entries, entry{
			time: voidedAt(inv, entries), invoice: inv.Name, order: orderVoid,
			kind: kind, amount: new(big.Rat).Neg(open), ref: ref,
		})
	}
	return entries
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
		detail := &usagev1alpha1.LedgerPayment{ID: p.ID}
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
// as many as the most precise amount on the account's issued invoices. A
// provider writes an invoice's amounts in its currency's precision (two
// places for USD, three for KWD, none for JPY), so the ledger keeps that
// precision instead of assuming one. Every amount in the ledger is a sum or
// difference of those amounts, so none of them is rounded, and what a
// reader adds up from the entries is the balance.
func places(invoices []billingv1alpha1.Invoice) int {
	n := 0
	for i := range invoices {
		inv := &invoices[i]
		if !issued(inv) {
			continue
		}
		s := &inv.Status
		n = max(n, scale(s.Total), scale(s.AmountPaid), scale(s.AmountDue), scale(s.CreditsApplied))
		for _, p := range s.Payments {
			n = max(n, scale(p.Amount))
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
