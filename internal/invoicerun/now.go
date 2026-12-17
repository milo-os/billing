// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"fmt"
	"slices"
	"time"
)

// NowLines returns the lines that invoice some of the account's services
// now, on an invoice of their own, instead of on the account's next one.
// in.Date is the date of that next invoice.
//
// A service bills every period of it the next invoice would bill for the
// first time. When that's none, because they've been billed or aren't due
// yet, it bills the first period that hasn't been billed: an annual order
// can be invoiced before it starts, and a monthly one a month further
// ahead. The days before a service's first whole period go with that
// period. In advance or in arrears makes no difference to that: a fee is
// known before its period ends.
//
// Corrections to periods already billed, and usage, stay on the account's
// own invoices. The lines are Billed to every later run, which is how the
// next invoice comes to skip them.
func NowLines(in Input, keys []string) ([]Line, error) {
	date := in.Date.UTC()
	if in.InvoiceDay < 1 || in.InvoiceDay > 28 {
		return nil, fmt.Errorf("invoice day %d isn't 1 to 28", in.InvoiceDay)
	}
	next := NextInvoiceDate(date, in.InvoiceDay)
	billed := newLedger(in.Billed)

	var lines []Line
	for _, key := range slices.Sorted(slices.Values(keys)) {
		var due, later []Line
		for _, svc := range in.Services {
			if svc.Key != key {
				continue
			}
			d, l, err := unbilled(svc, in, date, next, billed)
			if err != nil {
				return nil, fmt.Errorf("service %s: %w", svc.Key, err)
			}
			due, later = append(due, d...), append(later, l...)
		}
		byStart := func(a, b Line) int { return a.Period.Start.Compare(b.Period.Start) }
		slices.SortStableFunc(due, byStart)
		slices.SortStableFunc(later, byStart)
		if len(due) == 0 && len(later) > 0 {
			due, later = later[:1], later[1:]
		}
		if n := len(due); n > 0 && due[n-1].Kind == KindStub && len(later) > 0 {
			due = append(due, later[0])
		}
		lines = append(lines, due...)
	}
	return lines, nil
}

// unbilled is the service's periods that have never been billed and cost
// something: the ones due on date, and the ones after that, far enough to
// find the next.
func unbilled(svc Service, in Input, date, next time.Time, billed ledger) (due, later []Line, err error) {
	if err := svc.check(); err != nil {
		return nil, nil, err
	}
	// Past everything billed, every change, and the start of a service
	// that's still to start, there's a whole period and the days before it
	// within two intervals.
	until, months := next, 0
	for _, t := range svc.Terms {
		months = max(months, t.IntervalMonths)
	}
	for _, t := range append(periodEnds(billed.periodsBilled(false, svc.Key)), svc.StartsAt, svc.BillingStartsAt, svc.OncePeriod.Start, in.BilledBefore) {
		if t.After(until) {
			until = t
		}
	}
	until = until.AddDate(0, 2*months+1, 0)

	for _, p := range periods(svc, in.alignDay(svc), until) {
		if billedByOpenMeter(svc, p, in.BilledBefore) {
			continue
		}
		if _, was := billed.billed(false, svc.Key, p.Period); was {
			continue
		}
		owed := roundMoney(owedFor(p))
		if owed.net().Sign() == 0 {
			continue
		}
		l := line(svc, p.Period, p.kind, owed)
		if isDue(svc, p, date, next) {
			due = append(due, l)
		} else {
			later = append(later, l)
		}
	}
	return due, later, nil
}

func periodEnds(ps []Period) []time.Time {
	out := make([]time.Time, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.End)
	}
	return out
}
