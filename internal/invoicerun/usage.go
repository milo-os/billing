// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"time"
)

// UsagePeriods returns the usage periods a run on date prices, oldest
// first: the one ending on date, and every earlier one still open to late
// usage. A period is open while late events for it could have arrived
// since the last invoice date: until LateUsageWindow after it ends.
// Nothing before usageStartsAt, where billing's usage starts, is priced.
func UsagePeriods(date, usageStartsAt time.Time) []Period {
	date = date.UTC()
	previous := date.AddDate(0, -1, 0)
	var out []Period
	for end := date; end.After(usageStartsAt); end = end.AddDate(0, -1, 0) {
		if end.Before(date) && !end.Add(LateUsageWindow).After(previous) {
			break
		}
		start := end.AddDate(0, -1, 0)
		if start.Before(usageStartsAt) {
			start = usageStartsAt
		}
		out = append([]Period{{start, end}}, out...)
	}
	return out
}

// usageLines bills each usage price's repriced usage for each period less
// what's been billed for it. A lower total is credited, which never takes
// a period below zero: the repriced usage never is.
func usageLines(usage []PricedUsage, periods []Period, billed ledger) []Line {
	// A price that had usage billed for a period and has none now owes
	// nothing for it: the usage provider leaves prices without usage out.
	priced := map[ledgerKey]bool{}
	for _, u := range usage {
		priced[keyOf(true, u.Key, u.Period)] = true
	}
	for _, p := range periods {
		for k := range billed {
			if k.usage && k.start == p.Start.UTC().Unix() && k.end == p.End.UTC().Unix() && !priced[k] {
				usage = append(usage, PricedUsage{Key: k.key, Period: p, Quantity: "0"})
				priced[k] = true
			}
		}
	}

	var lines []Line
	for _, u := range usage {
		owed := roundMoney(money{ratOrZero(u.AmountBeforeDiscounts), ratOrZero(u.Discount)})
		already, wasBilled := billed.billed(true, u.Key, u.Period)
		diff := owed.sub(already)
		if diff.isZero() {
			continue
		}
		kind, src := KindUsage, SourceUsage
		if wasBilled {
			kind = KindUsageCorrection
		}
		if diff.net().Sign() < 0 {
			src = SourceCredit
		}
		lines = append(lines, Line{
			Source:   src,
			Kind:     kind,
			Key:      u.Key,
			Period:   u.Period,
			Quantity: u.Quantity,
			Amount:   diff.amount,
			Discount: diff.discount,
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
