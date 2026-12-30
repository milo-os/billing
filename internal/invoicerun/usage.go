// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"slices"
	"time"
)

// UsagePeriods returns the usage periods a run on date prices, oldest
// first: the one ending on date, and every earlier one still open to late
// usage. Each runs from one invoice date to the next. invoiced is the dates
// of the account's earlier invoices, so a period keeps its dates once it's
// been billed, whatever the account's invoice day is now; before the first
// of them, periods are a month. A period is open while late events for it
// could have arrived since the last invoice date: until LateUsageWindow
// after it ends. An account that has never been invoiced has every period
// since its usage starts. Nothing before usageStartsAt, where billing's usage
// starts, is priced.
//
// reopened is usage to bill again, from voided invoices: the periods it falls
// in are priced too, however long ago they were.
func UsagePeriods(date, usageStartsAt time.Time, invoiced []time.Time, reopened []Period) []Period {
	date = date.UTC()
	previous := PreviousInvoiceDate(date, invoiced)
	var out []Period
	for end := date; end.After(usageStartsAt); end = PreviousInvoiceDate(end, invoiced) {
		start := PreviousInvoiceDate(end, invoiced)
		if len(invoiced) > 0 && end.Before(date) && !end.Add(LateUsageWindow).After(previous) {
			if !slices.ContainsFunc(reopened, func(p Period) bool { return p.Start.Before(end) }) {
				break
			}
			if !slices.ContainsFunc(reopened, func(p Period) bool { return p.Start.Before(end) && p.End.After(start) }) {
				continue
			}
		}
		if start.Before(usageStartsAt) {
			start = usageStartsAt
		}
		out = append([]Period{{start, end}}, out...)
	}
	return out
}

// PreviousInvoiceDate is the last of invoiced before date, or a month
// before it when there's none.
func PreviousInvoiceDate(date time.Time, invoiced []time.Time) time.Time {
	var last time.Time
	for _, d := range invoiced {
		if d = d.UTC(); d.Before(date) && d.After(last) {
			last = d
		}
	}
	if last.IsZero() {
		return date.AddDate(0, -1, 0)
	}
	return last
}

// usageLines bills each usage price's usage for each period less what's
// been billed for it: a period's usage on its own invoice, and usage that
// arrived late for an earlier period on the next. Late events only add
// usage, so less than was billed is never credited: lowering usage is a
// manual credit. A repeated run bills nothing new.
func usageLines(usage []PricedUsage, billed ledger) []Line {
	var lines []Line
	for _, u := range usage {
		owed := roundMoney(money{ratOrZero(u.AmountBeforeDiscounts), ratOrZero(u.Discount)})
		already, wasBilled := billed.billed(true, u.Key, u.Period)
		diff := owed.sub(already)
		if diff.net().Sign() <= 0 {
			continue
		}
		kind := KindUsage
		switch {
		case u.Overage && (wasBilled || u.Late):
			kind = KindLateOverage
		case u.Overage:
			kind = KindOverage
		case wasBilled:
			kind = KindLateUsage
		}
		lines = append(lines, Line{
			Source:     SourceUsage,
			Kind:       kind,
			Key:        u.Key,
			Period:     u.Period,
			Quantity:   u.Quantity,
			Commitment: u.Commitment,
			Amount:     diff.amount,
			Discount:   diff.discount,
		})
	}
	return lines
}

func ratOrZero(r *big.Rat) *big.Rat {
	if r == nil {
		return new(big.Rat)
	}
	return r
}
