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
	// rateDays is what the service's amount for a whole period is divided
	// by to get its daily rate: the period's own days, or for a stub, the
	// days of the period just before the first whole one.
	rateDays int64
}

// periods returns the service's periods that start before until, oldest
// first: its stub, if it has one, then whole periods, up to the period
// it ends in.
func periods(svc Service, invoiceDay int, until time.Time) []servicePeriod {
	if svc.OneTime {
		p := svc.OncePeriod
		if p.End.IsZero() {
			p = Period{svc.StartsAt, svc.StartsAt.AddDate(0, 0, 1)}
		}
		if !p.Start.Before(until) {
			return nil
		}
		return []servicePeriod{{Period: p, kind: KindOnce, rateDays: p.days()}}
	}

	first := svc.BillingStartsAt.UTC()
	if svc.AlignToInvoiceDate {
		first = invoiceDateOnOrAfter(first, invoiceDay)
	}
	ended := func(t time.Time) bool { return svc.EndsAt != nil && !t.Before(*svc.EndsAt) }

	var out []servicePeriod
	if start := svc.StartsAt.UTC(); start.Before(first) && start.Before(until) && !ended(start) {
		before := Period{first.AddDate(0, -svc.IntervalMonths, 0), first}
		out = append(out, servicePeriod{Period: Period{start, first}, kind: KindStub, rateDays: before.days()})
	}
	for i := 0; ; i++ {
		p := Period{first.AddDate(0, i*svc.IntervalMonths, 0), first.AddDate(0, (i+1)*svc.IntervalMonths, 0)}
		if !p.Start.Before(until) || ended(p.Start) {
			return out
		}
		out = append(out, servicePeriod{Period: p, kind: KindPeriod, rateDays: p.days()})
	}
}

// invoiceDateOnOrAfter is the first date with day invoiceDay on or after t.
func invoiceDateOnOrAfter(t time.Time, invoiceDay int) time.Time {
	d := time.Date(t.Year(), t.Month(), invoiceDay, 0, 0, 0, 0, time.UTC)
	if d.Before(t) {
		d = d.AddDate(0, 1, 0)
	}
	return d
}

// due reports whether a period is billed on an invoice dated date: in
// advance, when it starts before the next invoice date; in arrears, once
// it has ended; a one-time fee, once its date has come.
func due(svc Service, p servicePeriod, date time.Time) bool {
	switch {
	case svc.OneTime:
		// A one-time fee goes on the first invoice on or after its date.
		return !p.Start.After(date)
	case svc.InArrears:
		return !p.End.After(date)
	}
	return p.Start.Before(NextInvoiceDate(date))
}

// serviceLines bills what's owed for each of the service's periods due on
// date, less what's been billed for it, and credits periods billed that it
// ended before.
func serviceLines(svc Service, date time.Time, invoiceDay int, billed ledger) ([]Line, error) {
	if len(svc.Terms) == 0 {
		return nil, errors.New("has no terms")
	}
	if !svc.OneTime && svc.IntervalMonths <= 0 {
		return nil, errors.New("has no interval")
	}

	var lines []Line
	seen := map[ledgerKey]bool{}
	for _, p := range periods(svc, invoiceDay, NextInvoiceDate(date)) {
		if !due(svc, p, date) {
			continue
		}
		seen[keyOf(false, svc.Key, p.Period)] = true
		already, wasBilled := billed.billed(false, svc.Key, p.Period)
		owed := roundMoney(owedFor(svc, p))
		// A period billed in advance never owes less than was billed for
		// it: a decrease takes effect from the next renewal.
		if wasBilled && !svc.InArrears && owed.net().Cmp(already.net()) < 0 {
			owed = already
		}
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

	// A period billed that the service no longer has, because it ended
	// before the period started, owes nothing.
	for _, p := range billed.periodsBilled(false, svc.Key) {
		if seen[keyOf(false, svc.Key, p)] || svc.EndsAt == nil || p.Start.Before(*svc.EndsAt) {
			continue
		}
		already, _ := billed.billed(false, svc.Key, p)
		if already.isZero() {
			continue
		}
		lines = append(lines, line(svc, p, KindEnded, zero().sub(already)))
	}
	return lines, nil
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

// owedFor is what a period owes at the terms in force over it: split at
// every change, each part at the daily rate. A period that doesn't change
// owes the whole amount.
func owedFor(svc Service, p servicePeriod) money {
	if svc.OneTime {
		return withDiscount(termsAt(svc, p.Start).amount(), termsAt(svc, p.Start))
	}
	total := zero()
	for _, part := range parts(svc, p.Period) {
		t := part.terms
		amount := new(big.Rat).Mul(t.amount(), big.NewRat(part.days(), p.rateDays))
		m := withDiscount(amount, t)
		total.amount.Add(total.amount, m.amount)
		total.discount.Add(total.discount, m.discount)
	}
	return total
}

func withDiscount(amount *big.Rat, t Terms) money {
	return money{amount, new(big.Rat).Mul(amount, big.NewRat(t.DiscountPercent, 100))}
}

// part is a span of a period under one set of terms.
type part struct {
	Period
	terms Terms
}

// parts splits p at every change of terms inside it.
func parts(svc Service, p Period) []part {
	var out []part
	start := p.Start
	for start.Before(p.End) {
		t, next := termsAt(svc, start), p.End
		for _, later := range svc.Terms {
			if later.From.After(start) && later.From.Before(next) {
				next = later.From
			}
		}
		out = append(out, part{Period{start, next}, t})
		start = next
	}
	return out
}

// termsAt is the service's terms in force at t: the last that started by
// then, or the first.
func termsAt(svc Service, t time.Time) Terms {
	out := svc.Terms[0]
	for _, terms := range svc.Terms[1:] {
		if !terms.From.After(t) {
			out = terms
		}
	}
	return out
}
