// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"slices"
	"strings"
	"time"
)

// Child is a child service: a Usage line on an Offer whose parentKey makes
// it part of a Recurring line, its master, such as power above a power
// reservation. It's measured over each of its master's periods, in the
// master's unit, and only what's above the master's quantity for the period
// is billed.
type Child struct {
	// Key is the child's Offer line key, ParentKey its master's.
	Key, ParentKey string
}

// ChildPeriod is a period of a child's master to measure the child over.
type ChildPeriod struct {
	// Child is the child's key, and Parent its master's.
	Child, Parent string
	Period        Period
	// Commitment is the master's quantity for the period: what the child
	// is measured against.
	Commitment int64
	// Late is set when an invoice has gone out since the period ended:
	// anything billed for it now arrived late, whether or not that
	// invoice had an overage line for it. Overage a voided invoice billed
	// for the period isn't late: it's billed again.
	Late bool
}

// ChildPeriods returns the periods of their masters each child is measured
// over on the invoice for in.Date, oldest first: every master period that
// has ended by then and is still open to usage arriving late, or falls in
// reopened, usage to bill again from voided invoices. voided is the master
// periods of each child's overage on voided invoices, billed again: those
// aren't late. A period is open
// until LateUsageWindow after it ends, counted to the account's last
// invoice before in.Date, as usage periods are. On an account never
// invoiced, every period is open.
//
// A period that starts before the day of usageStartsAt, where billing's
// usage starts, isn't measured: its commitment covers days billing doesn't
// bill usage for. One that starts that day is, as services start at
// midnight on the day the account moved onto its Offer. A child whose
// master has no periods, because it hasn't started or it has ended, has
// none either.
func (in Input) ChildPeriods(usageStartsAt time.Time, children []Child, invoiced []time.Time, reopened []Period, voided map[string][]Period) []ChildPeriod {
	date := in.Date.UTC()
	previous := PreviousInvoiceDate(date, invoiced)
	// Services start at midnight on the day the account's usage starts, so
	// the first master period does too.
	usageDay := usageStartsAt.UTC().Truncate(24 * time.Hour)
	var out []ChildPeriod
	for _, c := range children {
		for _, svc := range in.Services {
			if svc.Key != c.ParentKey || svc.OneTime || len(svc.Terms) == 0 {
				continue
			}
			for _, p := range periods(svc, in.alignDay(svc), date) {
				if p.End.After(date) || p.Start.Before(usageDay) {
					continue
				}
				again := slices.ContainsFunc(reopened, func(r Period) bool { return r.Start.Before(p.End) && r.End.After(p.Start) })
				if len(invoiced) > 0 && !p.End.Add(LateUsageWindow).After(previous) && !again {
					continue
				}
				out = append(out, ChildPeriod{
					Child: c.Key, Parent: c.ParentKey, Period: p.Period, Commitment: p.terms.Quantity,
					// Billed again from a voided invoice's overage line for
					// it, it isn't late.
					Late: len(invoiced) > 0 && !p.End.After(previous) && !slices.Contains(voided[c.Key], p.Period),
				})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ChildPeriod) int {
		if c := a.Period.Start.Compare(b.Period.Start); c != 0 {
			return c
		}
		return strings.Compare(a.Child, b.Child)
	})
	return out
}

// Overage prices a child's usage over one of its master's periods: what's
// above the commitment, at rate for each unit, with discountPercent off.
// Usage at or under the commitment is an overage of zero, which bills
// nothing. Amounts aren't rounded: the run rounds each line once.
func Overage(cp ChildPeriod, usage, rate *big.Rat, discountPercent int64) PricedUsage {
	over := new(big.Rat).Sub(usage, big.NewRat(cp.Commitment, 1))
	if over.Sign() < 0 {
		over.SetInt64(0)
	}
	amount := new(big.Rat).Mul(over, rate)
	return PricedUsage{
		Key:                   cp.Child,
		Period:                cp.Period,
		Quantity:              decimal(over),
		AmountBeforeDiscounts: amount,
		Discount:              new(big.Rat).Mul(amount, big.NewRat(discountPercent, 100)),
		Overage:               true,
		Commitment:            cp.Commitment,
		Late:                  cp.Late,
	}
}

// decimal writes r as a decimal, to six places at most, without trailing
// zeros.
func decimal(r *big.Rat) string {
	s := r.FloatString(6)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}
