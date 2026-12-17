// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"errors"
	"math/big"
	"strconv"
	"time"
)

// servicePeriod is one period of a service, and the days a whole period
// has at its daily rate.
type servicePeriod struct {
	Period
	kind Kind
	// terms are the ones in force when the period starts.
	terms Terms
	// rateDays is what the service's amount for a whole period is divided
	// by to get its daily rate: the period's own days, or for a stub, the
	// days of the period just before the first whole one.
	rateDays int64
}

// periods returns the service's periods that start before until, oldest
// first: its stub, if it has one, then whole periods, up to the period
// it ends in. A change of interval takes effect from the first period it
// reaches, and the ones after are counted from there, so no day is in two
// periods or in none.
func periods(svc Service, invoiceDay int, until time.Time) []servicePeriod {
	if svc.OneTime {
		p := svc.OncePeriod
		if p.End.IsZero() {
			p = Period{svc.StartsAt, svc.StartsAt.AddDate(0, 0, 1)}
		}
		if !p.Start.Before(until) {
			return nil
		}
		return []servicePeriod{{Period: p, kind: KindOnce, terms: termsAt(svc, p.Start), rateDays: p.days()}}
	}

	first := svc.BillingStartsAt.UTC()
	if svc.AlignToInvoiceDate {
		first = InvoiceDateOnOrAfter(first, invoiceDay)
	}
	ended := func(t time.Time) bool { return svc.EndsAt != nil && !t.Before(*svc.EndsAt) }

	var out []servicePeriod
	if start := svc.StartsAt.UTC(); start.Before(first) && start.Before(until) && !ended(start) {
		terms := termsAt(svc, start)
		before := Period{first.AddDate(0, -terms.IntervalMonths, 0), first}
		out = append(out, servicePeriod{Period: Period{start, first}, kind: KindStub, terms: terms, rateDays: before.days()})
	}
	from, months, n := first, termsAt(svc, first).IntervalMonths, 0
	for {
		start := from.AddDate(0, n*months, 0)
		if !start.Before(until) || ended(start) {
			return out
		}
		terms := termsAt(svc, start)
		if terms.IntervalMonths != months {
			from, months, n = start, terms.IntervalMonths, 0
		}
		n++
		p := Period{start, from.AddDate(0, n*months, 0)}
		out = append(out, servicePeriod{Period: p, kind: KindPeriod, terms: terms, rateDays: p.days()})
	}
}

// NoPeriodAcross reports whether none of the service's periods runs across
// date: every period that starts before it ends on or before it. An
// account switches to billing only on a date like that for all its
// services, so each period is wholly OpenMeter's or wholly billing's.
func NoPeriodAcross(svc Service, invoiceDay int, date time.Time) bool {
	for _, p := range periods(svc, invoiceDay, date) {
		if p.End.After(date) {
			return false
		}
	}
	return true
}

// InvoiceDateOnOrAfter is the first invoice date on or after t, for an
// account invoiced on invoiceDay.
func InvoiceDateOnOrAfter(t time.Time, invoiceDay int) time.Time {
	d := time.Date(t.Year(), t.Month(), invoiceDay, 0, 0, 0, 0, time.UTC)
	if d.Before(t) {
		d = d.AddDate(0, 1, 0)
	}
	return d
}

// isDue reports whether a period is billed on an invoice dated date: in
// advance, when it starts before next, the invoice date after it; in
// arrears, once it has ended; a one-time fee, once its date has come.
func isDue(svc Service, p servicePeriod, date, next time.Time) bool {
	switch {
	case svc.OneTime:
		// A one-time fee goes on the first invoice on or after its date.
		return !p.Start.After(date)
	case p.terms.InArrears:
		return !p.End.After(date)
	}
	return p.Start.Before(next)
}

// billedByOpenMeter reports whether OpenMeter billed a period, for an
// account that switched to billing from switchDate: every period that
// starts before the switch date, in advance or in arrears on its last
// invoice, that day, of the services it had. The account switches only on
// a date no period runs across, and its Offer can't change between
// switching and the switch date, so OpenMeter's subscription billed
// exactly those. A service made on or after the switch date, such as one
// on a contract backdated to before it, never reached OpenMeter: billing
// bills all of it.
func billedByOpenMeter(svc Service, p servicePeriod, switchDate time.Time) bool {
	if switchDate.IsZero() || !p.Start.Before(switchDate) {
		return false
	}
	return madeAt(svc).Before(switchDate)
}

// madeAt is when the service was made: when its first terms were.
func madeAt(svc Service) time.Time {
	if first := svc.Terms[0]; first.MadeAt.IsZero() {
		return first.From
	}
	return svc.Terms[0].MadeAt
}

// check reports a service that can't be billed.
func (svc Service) check() error {
	if len(svc.Terms) == 0 {
		return errors.New("has no terms")
	}
	for _, t := range svc.Terms {
		if !svc.OneTime && t.IntervalMonths <= 0 {
			return errors.New("has no interval")
		}
	}
	return nil
}

// serviceLines bills what's owed for each of the service's periods due on
// date, less what's been billed for it, and credits periods billed that it
// doesn't have any more. own is all its periods, and others those of other
// services with its key.
func serviceLines(svc Service, alignDay int, date, next time.Time, billed ledger, own, others map[ledgerKey]bool, billedBefore time.Time) []Line {
	var lines []Line
	for _, p := range periods(svc, alignDay, next) {
		if !isDue(svc, p, date, next) {
			continue
		}
		if billedByOpenMeter(svc, p, billedBefore) {
			continue
		}
		already, wasBilled := billed.billed(false, svc.Key, p.Period)
		owed := roundMoney(owedFor(p))
		diff := owed.sub(already)
		if diff.isZero() {
			continue
		}
		kind := p.kind
		if wasBilled {
			kind = KindChange
		}
		lines = append(lines, line(svc, p.Period, kind, diff))
	}

	// A period billed that the service no longer has owes nothing: it ended
	// before the period started, or a change of interval put another in its
	// place.
	rescheduled, changed := rescheduledFrom(svc)
	for _, p := range billed.periodsBilled(false, svc.Key) {
		k := keyOf(false, svc.Key, p)
		if own[k] || others[k] {
			continue
		}
		var kind Kind
		switch {
		case svc.EndsAt != nil && !p.Start.Before(*svc.EndsAt):
			kind = KindEnded
		case changed && !p.Start.Before(rescheduled):
			kind = KindChange
		default:
			continue
		}
		already, _ := billed.billed(false, svc.Key, p)
		if already.isZero() {
			continue
		}
		lines = append(lines, line(svc, p, kind, zero().sub(already)))
	}
	return lines
}

// rescheduledFrom is the day the service's first change of interval takes
// effect from, if it's had one. No period billed before then is replaced.
func rescheduledFrom(svc Service) (time.Time, bool) {
	var from time.Time
	var changed bool
	for i := 1; i < len(svc.Terms); i++ {
		if svc.Terms[i].IntervalMonths == svc.Terms[i-1].IntervalMonths {
			continue
		}
		if t := effectiveFrom(svc.Terms[i]); !changed || t.Before(from) {
			from, changed = t, true
		}
	}
	return from, changed
}

func line(svc Service, p Period, kind Kind, m money) Line {
	src := SourceService
	if m.net().Sign() < 0 {
		src = SourceCredit
	}
	return Line{
		Source:   src,
		Kind:     kind,
		Key:      svc.Key,
		Period:   p,
		Quantity: strconv.FormatInt(termsAt(svc, p.Start).Quantity, 10),
		Amount:   m.amount,
		Discount: m.discount,
	}
}

// owedFor is what a period owes: the amount at the terms in force when it
// starts. A change of terms takes effect from a period's start, never part
// way through one. A stub is charged at the daily rate.
func owedFor(p servicePeriod) money {
	amount := p.terms.amount()
	if p.kind == KindStub {
		amount.Mul(amount, big.NewRat(p.days(), p.rateDays))
	}
	return withDiscount(amount, p.terms)
}

func withDiscount(amount *big.Rat, t Terms) money {
	return money{amount, new(big.Rat).Mul(amount, big.NewRat(t.DiscountPercent, 100))}
}

// termsAt is the service's terms for a period starting at t: the last
// change in effect by then, or the first terms.
func termsAt(svc Service, t time.Time) Terms {
	out := svc.Terms[0]
	for _, terms := range svc.Terms[1:] {
		if !effectiveFrom(terms).After(t) {
			out = terms
		}
	}
	return out
}

// effectiveFrom is the day a change takes effect from: the later of the
// day it's for and the day it was made. A period that has started when a
// change is made keeps its terms, so there are no partial refunds and no
// catch-up charges, while a period already invoiced but not started yet
// takes the change, and the next invoice bills or credits the difference.
func effectiveFrom(t Terms) time.Time {
	from := t.From.UTC().Truncate(24 * time.Hour)
	if made := t.MadeAt.UTC().Truncate(24 * time.Hour); made.After(from) {
		from = made
	}
	return from
}
