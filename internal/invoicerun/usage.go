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
		if wasBilled {
			kind = KindLateUsage
		}
		lines = append(lines, Line{
			Source:   SourceUsage,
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
