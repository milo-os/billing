// SPDX-License-Identifier: AGPL-3.0-only

// Package invoicerun works out what an account's invoice bills on an
// invoice date: every service period due, the usage period just ended and
// usage that arrived late for earlier ones, less everything already billed
// for each.
//
// It's plain date and money logic, with no clock, API calls or provider:
// the caller passes in the date, the account's services, its usage priced
// by the usage provider and the lines already on its invoices. See
// docs/enhancements/billing-built-invoices.md.
//
// Dates are UTC. Periods start at midnight and are start-inclusive,
// end-exclusive. Amounts are exact until each line is rounded to the cent
// once.
package invoicerun

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"
	"time"
)

// Source is where a line comes from.
type Source string

const (
	// SourceService is a line for a service's period.
	SourceService Source = "Service"
	// SourceUsage is a line for a usage price over a usage period.
	SourceUsage Source = "Usage"
	// SourceCredit gives back part of what was billed for a service or
	// usage period.
	SourceCredit Source = "Credit"
)

// Kind says what a line bills.
type Kind string

const (
	// KindPeriod is a service's whole period.
	KindPeriod Kind = "Period"
	// KindStub is the days before a service's first whole period, at the
	// daily rate.
	KindStub Kind = "Stub"
	// KindOnce is a one-time fee.
	KindOnce Kind = "Once"
	// KindChange is the difference a later change makes to a period
	// already billed, such as terms corrected back to before it, or all of
	// it given back when a change of interval replaced it.
	KindChange Kind = "Change"
	// KindEnded gives back a period billed in advance that the service
	// ended before.
	KindEnded Kind = "Ended"
	// KindUsage is a usage period's usage.
	KindUsage Kind = "Usage"
	// KindLateUsage is usage that arrived after its period was invoiced,
	// billed on the next invoice for its own period.
	KindLateUsage Kind = "LateUsage"
	// KindOverage is a child service's usage above its master's commitment
	// over one of the master's periods.
	KindOverage Kind = "Overage"
	// KindLateOverage is overage that arrived after its master's period
	// was invoiced.
	KindLateOverage Kind = "LateOverage"
)

// LateUsageWindow is how long after a usage period ends its usage can
// still arrive: the usage pipeline accepts events up to 30 days late.
const LateUsageWindow = 30 * 24 * time.Hour

// Period is a span of time: from Start, up to but not including End.
type Period struct {
	Start, End time.Time
}

func (p Period) days() int64 {
	return int64(p.End.Sub(p.Start) / (24 * time.Hour))
}

func (p Period) String() string {
	return p.Start.UTC().Format(time.DateOnly) + "/" + p.End.UTC().Format(time.DateOnly)
}

// Service is one of the account's services, an Offer line, across Offer
// versions.
type Service struct {
	// Key is the service's Offer line key.
	Key string
	// Pricing is the name of the pricing on the service's latest Offer
	// line, for the invoice line's description, SKU and tax code.
	Pricing string
	// Location is the Milo Location it's supplied at, if it's at one.
	Location string
	// OneTime is a fee charged once, for OncePeriod.
	OneTime bool
	// OncePeriod is the period a one-time fee is for: its supply date.
	OncePeriod Period
	// StartsAt is when the customer gets the service.
	StartsAt time.Time
	// BillingStartsAt is when its periods start counting. The days from
	// StartsAt to it are a stub.
	BillingStartsAt time.Time
	// EndsAt, when set, is when the service ends. It's billed to the end
	// of the period EndsAt falls in, and nothing after.
	EndsAt *time.Time
	// AlignToInvoiceDate renews the service on the account's invoice date:
	// the stub runs to the first invoice date on or after BillingStartsAt.
	// It's the invoice day the account had when the service was made, so
	// moving the day later doesn't move periods already billed.
	AlignToInvoiceDate bool
	// Terms is what the service charges over time, oldest first. The first
	// applies from the start, and each change from the first period that
	// starts on or after both the day it's for and the day it was made. A
	// change of interval counts its periods from there.
	Terms []Terms
}

// Terms is what a service charges from a moment on.
type Terms struct {
	// From is the date the terms are for.
	From time.Time
	// MadeAt is when staff made the change: when the Offer version with
	// these terms was published. Unset, it's From.
	MadeAt time.Time
	// Quantity and UnitAmount make the amount for a whole period, or for a
	// one-time fee.
	Quantity   int64
	UnitAmount *big.Rat
	// DiscountPercent comes off the amount, 0 to 100.
	DiscountPercent int64
	// IntervalMonths is how often a recurring service renews: 1, 3 or 12.
	IntervalMonths int
	// InArrears bills each period once it has ended, instead of before it
	// starts.
	InArrears bool
}

func (t Terms) amount() *big.Rat {
	return new(big.Rat).Mul(big.NewRat(t.Quantity, 1), t.UnitAmount)
}

// PricedUsage is one usage price's usage over a usage period, priced by
// the usage provider and not rounded.
type PricedUsage struct {
	// Key names the usage price: the service key, and the rate it's for.
	Key    string
	Period Period
	// Meter is what measured it, Name what its price is called, and Unit
	// the price's unit, for the checks.
	Meter, Name, Unit string
	// Quantity is the usage, in the price's unit.
	Quantity string
	// AmountBeforeDiscounts and Discount are what the usage costs.
	AmountBeforeDiscounts *big.Rat
	Discount              *big.Rat
	// Overage is set for a child service's usage above its master's
	// Commitment, over one of the master's periods (see Overage), and Late
	// when an invoice has gone out since that period ended.
	Overage    bool
	Commitment int64
	Late       bool
}

// BilledLine is what an invoice that isn't voided already billed for a
// service or usage period, corrections and credits included.
type BilledLine struct {
	// Usage is true for a usage price, false for a service.
	Usage  bool
	Key    string
	Period Period
	// Amount and Discount are as billed: Amount before the discount,
	// negative for a credit.
	Amount   *big.Rat
	Discount *big.Rat
}

// Line is a line to bill.
type Line struct {
	Source Source
	Kind   Kind
	// Key is the service's key, or the usage price's.
	Key    string
	Period Period
	// Quantity is the service's quantity or the usage, for the line.
	Quantity string
	// Commitment is the master's quantity an overage line is above.
	Commitment int64
	// Amount is before the discount, and Discount what comes off it, both
	// rounded to the cent. Negative for a credit.
	Amount   *big.Rat
	Discount *big.Rat
}

// Input is everything a run needs.
type Input struct {
	// Date is the invoice date the run is for. It isn't on InvoiceDay when
	// the day was moved too late for this invoice.
	Date time.Time
	// InvoiceDay is the account's invoice day, 1 to 28.
	InvoiceDay int
	// EarlierDays are the invoice days it had before, oldest first.
	EarlierDays []EarlierDay
	Services    []Service
	// Usage is the usage priced for every period UsagePeriods returns.
	Usage []PricedUsage
	// Billed is every line already billed on invoices that aren't voided.
	Billed []BilledLine
	// BilledBefore, when set, is the account's switch date: the first
	// invoice date billing builds for it. OpenMeter billed every period
	// that starts before it, in advance or on its last invoice, on the
	// switch date, so those aren't billed again.
	BilledBefore time.Time
}

// EarlierDay is an invoice day an account had until it was moved.
type EarlierDay struct {
	Day   int
	Until time.Time
}

// NextInvoiceDate is the invoice date after date, for an account invoiced
// on invoiceDay: never more than a month later, so moving the day brings
// the next invoice forward and nothing is billed late.
func NextInvoiceDate(date time.Time, invoiceDay int) time.Time {
	return InvoiceDateOnOrAfter(date.AddDate(0, 0, 1), invoiceDay)
}

// Lines returns what the invoice for in.Date bills, in order: services,
// then usage, then credits. A run repeated for the same date returns no
// lines once its lines are billed.
func Lines(in Input) ([]Line, error) {
	date := in.Date.UTC()
	if in.InvoiceDay < 1 || in.InvoiceDay > 28 {
		return nil, fmt.Errorf("invoice day %d isn't 1 to 28", in.InvoiceDay)
	}
	if !date.Equal(date.Truncate(24 * time.Hour)) {
		return nil, fmt.Errorf("%s isn't an invoice date: it isn't midnight UTC", date.Format(time.RFC3339))
	}
	next := NextInvoiceDate(date, in.InvoiceDay)
	billed := newLedger(in.Billed)

	// A key can name more than one service: a line that ended and came
	// back. Each one's periods are its own, as far ahead as any has been
	// billed.
	periodsOf := make([]map[ledgerKey]bool, len(in.Services))
	for i, svc := range in.Services {
		if err := svc.check(); err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Key, err)
		}
		until := next
		for _, p := range billed.periodsBilled(false, svc.Key) {
			if p.End.After(until) {
				until = p.End
			}
		}
		periodsOf[i] = map[ledgerKey]bool{}
		for _, p := range periods(svc, in.alignDay(svc), until) {
			periodsOf[i][keyOf(false, svc.Key, p.Period)] = true
		}
	}

	var lines []Line
	for i, svc := range in.Services {
		others := map[ledgerKey]bool{}
		for j, o := range in.Services {
			if j != i && o.Key == svc.Key {
				for k := range periodsOf[j] {
					others[k] = true
				}
			}
		}
		lines = append(lines, serviceLines(svc, in.alignDay(svc), date, next, billed, periodsOf[i], others, in.BilledBefore)...)
	}
	lines = append(lines, usageLines(in.Usage, billed)...)

	order := map[Source]int{SourceService: 0, SourceUsage: 1, SourceCredit: 2}
	slices.SortStableFunc(lines, func(a, b Line) int {
		return cmp.Or(
			cmp.Compare(order[a.Source], order[b.Source]),
			cmp.Compare(a.Key, b.Key),
			a.Period.Start.Compare(b.Period.Start),
		)
	})
	return lines, nil
}

// alignDay is the invoice day a service aligned to it renews on: the
// account's when the service was made.
func (in Input) alignDay(svc Service) int {
	if len(svc.Terms) > 0 {
		made := madeAt(svc)
		for _, e := range in.EarlierDays {
			if made.Before(e.Until) {
				return e.Day
			}
		}
	}
	return in.InvoiceDay
}

// ledgerKey names a service or usage period.
type ledgerKey struct {
	usage      bool
	key        string
	start, end int64
}

// ledger is what's already been billed for each service and usage period.
type ledger map[ledgerKey]money

type money struct {
	amount, discount *big.Rat
}

func zero() money { return money{new(big.Rat), new(big.Rat)} }

func (m money) sub(o money) money {
	return money{new(big.Rat).Sub(m.amount, o.amount), new(big.Rat).Sub(m.discount, o.discount)}
}

func (m money) net() *big.Rat { return new(big.Rat).Sub(m.amount, m.discount) }

func (m money) isZero() bool { return m.amount.Sign() == 0 && m.discount.Sign() == 0 }

func newLedger(lines []BilledLine) ledger {
	l := ledger{}
	for _, b := range lines {
		k := keyOf(b.Usage, b.Key, b.Period)
		m, ok := l[k]
		if !ok {
			m = zero()
		}
		if b.Amount != nil {
			m.amount.Add(m.amount, b.Amount)
		}
		if b.Discount != nil {
			m.discount.Add(m.discount, b.Discount)
		}
		l[k] = m
	}
	return l
}

func keyOf(usage bool, key string, p Period) ledgerKey {
	return ledgerKey{usage, key, p.Start.UTC().Unix(), p.End.UTC().Unix()}
}

func (l ledger) billed(usage bool, key string, p Period) (money, bool) {
	m, ok := l[keyOf(usage, key, p)]
	if !ok {
		return zero(), false
	}
	return m, true
}

// periodsBilled returns the periods of key that have been billed.
func (l ledger) periodsBilled(usage bool, key string) []Period {
	var out []Period
	for k := range l {
		if k.usage == usage && k.key == key {
			out = append(out, Period{time.Unix(k.start, 0).UTC(), time.Unix(k.end, 0).UTC()})
		}
	}
	return out
}

// roundCents rounds r to the nearest cent, halves away from zero.
func roundCents(r *big.Rat) *big.Rat {
	cents := new(big.Rat).Mul(r, big.NewRat(100, 1))
	num, den := new(big.Int).Set(cents.Num()), cents.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if new(big.Int).Mul(rem, big.NewInt(2)).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return new(big.Rat).SetFrac(q, big.NewInt(100))
}

func roundMoney(m money) money {
	return money{roundCents(m.amount), roundCents(m.discount)}
}
