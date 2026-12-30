// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// The checks an invoice has to pass before it's sent.
const (
	// CheckUsageChange is usage of a meter that went up or down more than
	// usual from the period before.
	CheckUsageChange = "UsageChange"
	// CheckLateUsage is usage that arrived after its period was invoiced,
	// over an amount.
	CheckLateUsage = "LateUsage"
	// CheckLargeFirstInvoice is an account's first invoice, or its first
	// usage, over an amount: there's nothing before to compare it with.
	CheckLargeFirstInvoice = "LargeFirstInvoice"
)

// Checks is every check's name.
func Checks() []string {
	return []string{CheckUsageChange, CheckLateUsage, CheckLargeFirstInvoice}
}

// Limits is how far an invoice can go before each check holds it. Amounts
// are after discounts, before tax. A check without its amount isn't made.
type Limits struct {
	// Off is the checks that aren't made.
	Off []string
	// UsageChangePercent is how much a meter's usage can change from the
	// period before, when that changes what it costs by at least
	// UsageChangeAmount.
	UsageChangePercent int64
	UsageChangeAmount  *big.Rat
	// LateUsage is the most that usage for earlier periods can come to.
	LateUsage *big.Rat
	// FirstInvoice is the most an account's first invoice, or first usage,
	// can come to.
	FirstInvoice *big.Rat
}

// CheckInput is an invoice to check.
type CheckInput struct {
	// Lines is billing's lines on it.
	Lines []Line
	// Usage is the usage priced for Periods, the usage periods of the run,
	// oldest first. The last is the one the invoice bills.
	Usage   []PricedUsage
	Periods []Period
	// First is set for the account's first invoice.
	First bool
	// Overage is the child services' overage measured for the invoice, and
	// Billed what invoices before it billed, which has the overage for each
	// master period before.
	Overage []PricedUsage
	Billed  []BilledLine
}

// Finding is a check an invoice failed, and what it found.
type Finding struct {
	Check   string
	Message string
}

// Check returns the checks an invoice fails. Usage is compared over periods
// of different lengths by the day, so a short month, or one cut short when
// the invoice day moved, isn't a change.
func Check(in CheckInput, limits Limits) []Finding {
	on := func(check string, amount *big.Rat) bool { return amount != nil && !slices.Contains(limits.Off, check) }
	var out []Finding
	if on(CheckLargeFirstInvoice, limits.FirstInvoice) {
		if f := largeFirst(in, limits.FirstInvoice); f != nil {
			out = append(out, *f)
		}
	}
	if on(CheckUsageChange, limits.UsageChangeAmount) {
		out = append(out, usageChanges(in, limits)...)
		out = append(out, overageRises(in, limits)...)
	}
	if on(CheckLateUsage, limits.LateUsage) {
		late := new(big.Rat)
		for _, l := range in.Lines {
			if l.Kind == KindLateUsage || l.Kind == KindLateOverage {
				late.Add(late, net(l.Amount, l.Discount))
			}
		}
		if late.Cmp(limits.LateUsage) > 0 {
			out = append(out, Finding{CheckLateUsage, fmt.Sprintf(
				"%s of usage arrived after the invoice for its period went out, over the limit of %s", dollars(late), dollars(limits.LateUsage))})
		}
	}
	return out
}

// largeFirst holds an account's first invoice when it's over limit, and the
// first with usage when the usage is.
func largeFirst(in CheckInput, limit *big.Rat) *Finding {
	total, usage := new(big.Rat), new(big.Rat)
	for _, l := range in.Lines {
		total.Add(total, net(l.Amount, l.Discount))
		if l.Source == SourceUsage {
			usage.Add(usage, net(l.Amount, l.Discount))
		}
	}
	switch {
	case in.First && total.Cmp(limit) > 0:
		return &Finding{CheckLargeFirstInvoice, fmt.Sprintf(
			"it's the account's first invoice and comes to %s, over the limit of %s", dollars(total), dollars(limit))}
	case !in.First && len(in.Periods) == 1 && usage.Cmp(limit) > 0:
		return &Finding{CheckLargeFirstInvoice, fmt.Sprintf(
			"it has the account's first usage, which comes to %s, over the limit of %s", dollars(usage), dollars(limit))}
	}
	return nil
}

// meterUsage is a meter's usage over a period, and what it costs.
type meterUsage struct {
	name, unit     string
	quantity, cost *big.Rat
}

// usageChanges compares each meter's usage with the period before.
func usageChanges(in CheckInput, limits Limits) []Finding {
	if len(in.Periods) < 2 {
		return nil
	}
	now, before := in.Periods[len(in.Periods)-1], in.Periods[len(in.Periods)-2]
	current, previous := byMeter(in.Usage, now), byMeter(in.Usage, before)
	// What the period before comes to over as many days as this one.
	scale := big.NewRat(int64(now.End.Sub(now.Start)), int64(before.End.Sub(before.Start)))

	var keys []string
	for k := range current {
		keys = append(keys, k)
	}
	for k := range previous {
		if _, ok := current[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	var out []Finding
	for _, k := range keys {
		cur, ok := current[k]
		was, had := previous[k]
		if !ok {
			cur = &meterUsage{name: was.name, unit: was.unit, quantity: new(big.Rat), cost: new(big.Rat)}
		}
		if !had {
			was = &meterUsage{quantity: new(big.Rat), cost: new(big.Rat)}
		}
		usual := new(big.Rat).Mul(was.quantity, scale)
		moved := new(big.Rat).Sub(cur.quantity, usual)
		cost := new(big.Rat).Sub(cur.cost, new(big.Rat).Mul(was.cost, scale))
		if moved.Sign() == 0 || new(big.Rat).Abs(cost).Cmp(limits.UsageChangeAmount) < 0 {
			continue
		}
		var change string
		if usual.Sign() == 0 {
			change = "is new this period"
		} else {
			percent := new(big.Rat).Mul(new(big.Rat).Quo(moved, usual), big.NewRat(100, 1))
			if new(big.Rat).Abs(percent).Cmp(big.NewRat(limits.UsageChangePercent, 1)) <= 0 {
				continue
			}
			direction := "up"
			if percent.Sign() < 0 {
				direction = "down"
			}
			change = fmt.Sprintf("is %s %s%% on the period before", direction, new(big.Rat).Abs(percent).FloatString(0))
		}
		out = append(out, Finding{CheckUsageChange, fmt.Sprintf("%s usage %s: %s %s for %s, from %s for %s",
			cur.name, change, amountOf(cur.quantity), cur.unit, dollars(cur.cost), amountOf(was.quantity), dollars(was.cost))})
	}
	return out
}

// overageRises compares each child's overage over a master period that has
// just ended with what was billed for the master period before, over as many
// days, by what it costs. Overage is often nothing, so only a rise is
// checked: one of at least UsageChangeAmount, and more than
// UsageChangePercent unless there was none before. Late overage is the late
// usage check's.
func overageRises(in CheckInput, limits Limits) []Finding {
	var out []Finding
	for _, u := range in.Overage {
		if !u.Overage || u.Late {
			continue
		}
		cur := net(ratOrZero(u.AmountBeforeDiscounts), ratOrZero(u.Discount))
		was := new(big.Rat)
		for _, b := range in.Billed {
			if b.Usage && b.Key == u.Key && b.Period.End.Equal(u.Period.Start) {
				scale := big.NewRat(int64(u.Period.End.Sub(u.Period.Start)), int64(b.Period.End.Sub(b.Period.Start)))
				was.Add(was, new(big.Rat).Mul(net(ratOrZero(b.Amount), ratOrZero(b.Discount)), scale))
			}
		}
		rise := new(big.Rat).Sub(cur, was)
		if rise.Cmp(limits.UsageChangeAmount) < 0 || rise.Sign() <= 0 {
			continue
		}
		change := "is new this period"
		if was.Sign() > 0 {
			percent := new(big.Rat).Mul(new(big.Rat).Quo(rise, was), big.NewRat(100, 1))
			if percent.Cmp(big.NewRat(limits.UsageChangePercent, 1)) <= 0 {
				continue
			}
			change = fmt.Sprintf("is up %s%% on the period before", percent.FloatString(0))
		}
		out = append(out, Finding{CheckUsageChange, fmt.Sprintf("%s overage %s: %s %s above the commitment for %s, from %s",
			u.Name, change, u.Quantity, u.Unit, dollars(cur), dollars(was))})
	}
	return out
}

// byMeter adds up the usage of each meter within a period: a meter can have
// a price for each value of a dimension, and one for each Offer the account
// was on.
func byMeter(usage []PricedUsage, p Period) map[string]*meterUsage {
	out := map[string]*meterUsage{}
	for _, u := range usage {
		if u.Period.Start.Before(p.Start) || u.Period.End.After(p.End) {
			continue
		}
		k := u.Meter + "|" + u.Unit
		m := out[k]
		if m == nil {
			m = &meterUsage{name: u.Name, unit: u.Unit, quantity: new(big.Rat), cost: new(big.Rat)}
			out[k] = m
		}
		if q, ok := new(big.Rat).SetString(u.Quantity); ok {
			m.quantity.Add(m.quantity, q)
		}
		m.cost.Add(m.cost, net(ratOrZero(u.AmountBeforeDiscounts), ratOrZero(u.Discount)))
	}
	return out
}

func net(amount, discount *big.Rat) *big.Rat { return new(big.Rat).Sub(amount, discount) }

func dollars(r *big.Rat) string {
	if r.Sign() < 0 {
		return "-$" + new(big.Rat).Abs(r).FloatString(2)
	}
	return "$" + r.FloatString(2)
}

// amountOf writes a quantity with up to two decimals.
func amountOf(r *big.Rat) string {
	s := strings.TrimRight(r.FloatString(2), "0")
	return strings.TrimSuffix(s, ".")
}
