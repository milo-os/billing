// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"time"
)

// UsagePeriods returns the usage periods a run on date prices: the one
// ending on date, from the invoice date before it, or from usageStartsAt,
// where billing's usage starts, when that's later. Usage is billed once,
// in arrears: an earlier period is never priced again.
func UsagePeriods(date, usageStartsAt time.Time) []Period {
	date = date.UTC()
	if !date.After(usageStartsAt) {
		return nil
	}
	start := date.AddDate(0, -1, 0)
	if start.Before(usageStartsAt) {
		start = usageStartsAt
	}
	return []Period{{start, date}}
}

// usageLines bills each usage price's usage for each period less what's
// been billed for it, so a repeated run bills nothing new.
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
