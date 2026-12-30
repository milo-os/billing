// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// offersAndChildren is the Offers in the account's history by name, and
// the child services on any of them, each once. offers is the history the
// run bills from, with the Offer the account is moving onto, or a preview
// proposes, last.
func offersAndChildren(offers []invoicerun.OfferAt) (map[string]*billingv1alpha1.Offer, []invoicerun.Child) {
	byName := map[string]*billingv1alpha1.Offer{}
	seen := map[invoicerun.Child]bool{}
	var children []invoicerun.Child
	for _, at := range offers {
		byName[at.Offer.Name] = at.Offer
		for _, sp := range at.Offer.Spec.ServicePricings {
			if sp.ParentKey == "" || sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
				continue
			}
			c := invoicerun.Child{Key: validation.SnapshotServiceKey(sp), ParentKey: sp.ParentKey}
			if !seen[c] {
				seen[c] = true
				children = append(children, c)
			}
		}
	}
	return byName, children
}

// childKeysByOffer is the keys of the child services on each Offer, by
// its name. A key is only a child's on the Offers that have it as one: an
// Offer that has the same key as a plain usage line bills its usage.
func childKeysByOffer(offers map[string]*billingv1alpha1.Offer) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for name, o := range offers {
		for _, sp := range o.Spec.ServicePricings {
			if sp.ParentKey == "" || sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
				continue
			}
			if out[name] == nil {
				out[name] = map[string]bool{}
			}
			out[name][validation.SnapshotServiceKey(sp)] = true
		}
	}
	return out
}

// childLine is the child's line on the Offer in effect when the master
// period starts, and that Offer's name. ok is false unless every Offer in
// effect during the period has the child, so a period is only measured
// when the child was on the account for all of it: a period it was added
// or dropped part way through isn't, and its usage is never measured
// against usage billed as plain usage. An Offer is in effect from the day
// of its from until the day of the next one's, in whole UTC days as
// services are: an account moved during the day has the new Offer's
// services from that midnight. from is when its usage is measured from
// (see measuredFrom).
func (run *accountRun) childLine(c invoicerun.ChildPeriod) (offer string, sp billingv1alpha1.ServicePricingSnapshot, from time.Time, ok bool) {
	history := run.history
	day := func(i int) time.Time { return history[i].From.UTC().Truncate(24 * time.Hour) }
	for i := range history {
		if !day(i).Before(c.Period.End) {
			break
		}
		if i+1 < len(history) && !day(i+1).After(c.Period.Start) {
			continue
		}
		line, found := run.childOn(history[i].Offer.Name, c)
		if !found {
			return "", billingv1alpha1.ServicePricingSnapshot{}, time.Time{}, false
		}
		if !ok {
			offer, sp, from, ok = history[i].Offer.Name, line, run.measuredFrom(c, i), true
		}
	}
	return offer, sp, from, ok
}

// measuredFrom is when a child is measured from over its master period,
// when the Offer history[i] is the first in effect during it: the
// period's start, unless the account moved onto that Offer during the
// period's first day from one that didn't have the child. Usage before then
// was priced on the Offer before as plain usage, or not at all, so it's
// measured from the move. Usage on an earlier Offer that has the child too
// is left out of the usage lines, so it's measured with the rest.
func (run *accountRun) measuredFrom(c invoicerun.ChildPeriod, i int) time.Time {
	history := run.history
	from := history[i].From.UTC()
	for j := i - 1; j >= 0 && from.After(c.Period.Start); j-- {
		if _, found := run.childOn(history[j].Offer.Name, c); !found {
			break
		}
		from = history[j].From.UTC()
	}
	if from.Before(c.Period.Start) {
		return c.Period.Start
	}
	return from
}

// childOn is the child's line on the named Offer, when it has it.
func (run *accountRun) childOn(name string, c invoicerun.ChildPeriod) (billingv1alpha1.ServicePricingSnapshot, bool) {
	o, found := run.offers[name]
	if !found {
		return billingv1alpha1.ServicePricingSnapshot{}, false
	}
	for _, line := range o.Spec.ServicePricings {
		if line.ParentKey == c.Parent && validation.SnapshotServiceKey(line) == c.Child {
			return line, true
		}
	}
	return billingv1alpha1.ServicePricingSnapshot{}, false
}

// priceOverage measures each child service over its master's periods and
// prices what's above the master's commitment, at the child's rate on the
// Offer in effect when the period starts (see childLine). It adds each child's
// line metadata to rates, and returns the periods it measured, and how far
// usage is complete: the earliest any query reported, or zero when it made
// none.
//
// The whole period is one query on that Offer, so the meter's aggregation,
// such as the peak, covers the whole period.
func (r *InvoiceRunReconciler) priceOverage(ctx context.Context, account types.NamespacedName, periods []invoicerun.ChildPeriod,
	run *accountRun, rates map[string]usageRate) ([]invoicerun.PricedUsage, []invoicerun.ChildPeriod, time.Time, error) {
	var (
		out      []invoicerun.PricedUsage
		measured []invoicerun.ChildPeriod
		complete time.Time
	)
	if len(periods) == 0 {
		return nil, nil, complete, nil
	}
	if r.Usage == nil {
		return nil, nil, complete, fmt.Errorf("no usage provider")
	}
	locations := map[string]string{}
	for _, s := range run.services {
		locations[s.Key] = s.Location
	}
	for _, cp := range periods {
		offer, sp, from, ok := run.childLine(cp)
		if !ok {
			continue
		}
		rate, err := childRate(sp)
		if err != nil {
			return nil, nil, complete, fmt.Errorf("child service %s: %w", cp.Child, err)
		}
		lines, through, err := r.Usage.PriceUsage(ctx, account, invoicerun.Period{Start: from, End: cp.Period.End},
			[]usagev1alpha1.UsagePricingOffer{{Name: offer, StartTime: metav1.NewTime(from), EndTime: metav1.NewTime(cp.Period.End)}})
		if err != nil {
			return nil, nil, complete, fmt.Errorf("child service %s: %w", cp.Child, err)
		}
		if complete.IsZero() || through.Before(complete) {
			complete = through
		}
		used := new(big.Rat)
		for _, l := range lines {
			if l.ServiceKey != cp.Child {
				continue
			}
			q, ok := new(big.Rat).SetString(l.Quantity)
			if !ok {
				return nil, nil, complete, fmt.Errorf("child service %s: usage %q isn't a decimal", cp.Child, l.Quantity)
			}
			used.Add(used, q)
		}
		var discount int64
		if sp.Discount != nil {
			discount = int64(sp.Discount.Percentage)
		}
		measured = append(measured, cp)
		u := invoicerun.Overage(cp, used, rate, discount)
		u.Key, u.Meter, u.Name, u.Unit = overageKey(cp.Child), sp.Spec.Metric, lineDescription(sp), sp.Spec.PricingUnit
		out = append(out, u)
		rates[periodRateKey(u.Key, cp.Period)] = usageRate{
			serviceKey: cp.Child, pricing: sp.Name, unit: sp.Spec.PricingUnit, meter: sp.Spec.Metric,
			parentKey: cp.Parent, location: locations[cp.Parent],
		}
	}
	return out, measured, complete, nil
}

// overageKey is what the run knows a child's overage by: apart from its
// key's plain usage, which an Offer that has the key as a plain usage line
// bills, so the two never share line metadata or what was billed.
func overageKey(child string) string { return child + "@overage" }

// periodRateKey is what a child's line metadata is kept under for one of
// its master's periods: a child can be on another master, or another
// pricing, in another period, and late overage for an earlier period keeps
// that period's.
func periodRateKey(key string, p invoicerun.Period) string { return key + "|" + p.String() }

// childRate is a child service's price for each unit above its master's
// commitment: its one flat rate.
func childRate(sp billingv1alpha1.ServicePricingSnapshot) (*big.Rat, error) {
	if len(sp.Spec.Rates) != 1 || sp.Spec.Rates[0].Match != nil || sp.Spec.Rates[0].Flat == "" {
		return nil, fmt.Errorf("pricing %s needs one flat rate that matches all usage", sp.Name)
	}
	rate, ok := new(big.Rat).SetString(sp.Spec.Rates[0].Flat)
	if !ok {
		return nil, fmt.Errorf("pricing %s: rate %q isn't a decimal", sp.Name, sp.Spec.Rates[0].Flat)
	}
	return rate, nil
}
