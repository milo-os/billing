// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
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
			if !isChild(at.Offer, sp) {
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

// isChild reports whether an Offer line is a child service billing
// measures: a Usage line with one flat rate whose parent is a Recurring line
// on the same Offer in the same unit. One published before billing checked
// those bills as plain usage, so it never holds an invoice.
func isChild(o *billingv1alpha1.Offer, sp billingv1alpha1.ServicePricingSnapshot) bool {
	if sp.ParentKey == "" || sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
		return false
	}
	if _, err := childRate(sp); err != nil {
		return false
	}
	return slices.ContainsFunc(o.Spec.ServicePricings, func(p billingv1alpha1.ServicePricingSnapshot) bool {
		return validation.SnapshotServiceKey(p) == sp.ParentKey && p.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring &&
			p.Spec.PricingUnit == sp.Spec.PricingUnit
	})
}

// childKeysByOffer is the keys of the child services on each Offer, by
// its name. A key is only a child's on the Offers that have it as one: an
// Offer that has the same key as a plain usage line bills its usage.
func childKeysByOffer(offers map[string]*billingv1alpha1.Offer) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for name, o := range offers {
		for _, sp := range o.Spec.ServicePricings {
			if !isChild(o, sp) {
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
// effect during the period has the child, with the same meter and no other
// line billing that meter as plain usage, so a period is only measured
// when the child was on the account for all of it: a period it was added
// or dropped part way through isn't, and its usage is never measured
// against usage billed as plain usage. An Offer is in effect from the day
// of its from until the day of the next one's, in whole UTC days as
// services are: an account moved during the day has the new Offer's
// services from that midnight. from is when its usage is measured from
// (see measuredFrom). partly is set when the child was on any Offer in
// effect during the period, measured or not.
func (run *accountRun) childLine(c invoicerun.ChildPeriod) (offer string, sp billingv1alpha1.ServicePricingSnapshot, from time.Time, ok, partly bool) {
	history := run.history
	day := func(i int) time.Time { return history[i].From.UTC().Truncate(24 * time.Hour) }
	broken := false
	for i := range history {
		if !day(i).Before(c.Period.End) {
			break
		}
		if i+1 < len(history) && !day(i+1).After(c.Period.Start) {
			continue
		}
		line, found := run.childOn(history[i].Offer.Name, c)
		if !found || ok && line.Spec.Metric != sp.Spec.Metric || run.meterBilledElsewhere(history[i].Offer.Name, line) {
			// Not on for all of it, measured with another meter part of
			// it, or its meter billed as plain usage too.
			broken = true
			continue
		}
		if !ok {
			offer, sp, from, ok = history[i].Offer.Name, line, run.measuredFrom(c, i), true
		}
	}
	// It was on for some of the period if any Offer that had it applied
	// to any of it, to the moment: an Offer left during the period's first
	// day still priced that morning's usage as the child's.
	for i := range history {
		end := c.Period.End
		if i+1 < len(history) {
			end = history[i+1].From.UTC()
		}
		if history[i].From.UTC().Before(c.Period.End) && end.After(c.Period.Start) {
			line, found := run.childOn(history[i].Offer.Name, c)
			if !found {
				continue
			}
			partly = true
			// One left that morning measured it with another meter, or
			// billed its meter as plain usage too: the morning can't be
			// measured with the rest.
			if ok && (line.Spec.Metric != sp.Spec.Metric || run.meterBilledElsewhere(history[i].Offer.Name, line)) {
				broken = true
			}
		}
	}
	if broken {
		return "", billingv1alpha1.ServicePricingSnapshot{}, time.Time{}, false, partly
	}
	return offer, sp, from, ok, partly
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
		if line.ParentKey == c.Parent && validation.SnapshotServiceKey(line) == c.Child && isChild(o, line) {
			return line, true
		}
	}
	return billingv1alpha1.ServicePricingSnapshot{}, false
}

// meterBilledElsewhere reports whether another Usage line on the named
// Offer bills the child's meter as plain usage.
func (run *accountRun) meterBilledElsewhere(name string, child billingv1alpha1.ServicePricingSnapshot) bool {
	o, found := run.offers[name]
	if !found {
		return false
	}
	key := validation.SnapshotServiceKey(child)
	for _, line := range o.Spec.ServicePricings {
		if line.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage && line.Spec.Metric == child.Spec.Metric &&
			validation.SnapshotServiceKey(line) != key && !isChild(o, line) {
			return true
		}
	}
	return false
}

// billedAsUsage reports whether an invoice that isn't voided billed key as
// plain usage over any of p, as it was before billing measured children.
func billedAsUsage(billed []invoicerun.BilledLine, key string, p invoicerun.Period) bool {
	return slices.ContainsFunc(billed, func(b invoicerun.BilledLine) bool {
		return b.Usage && (b.Key == key || strings.HasPrefix(b.Key, key+"/")) &&
			b.Period.Start.Before(p.End) && b.Period.End.After(p.Start)
	})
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
	run *accountRun, billed []invoicerun.BilledLine, rates map[string]usageRate) (*overage, error) {
	o := &overage{}
	if len(periods) == 0 {
		return o, nil
	}
	if r.Usage == nil {
		return nil, fmt.Errorf("no usage provider")
	}
	locations := map[string]string{}
	for _, s := range run.services {
		locations[s.Key] = s.Location
	}
	for _, cp := range periods {
		offer, sp, from, ok, partly := run.childLine(cp)
		measuring := cp.Period
		if ok {
			measuring.Start = from
		}
		// Usage over the days it measures that was billed as plain usage
		// stays billed that way.
		if asUsage := billedAsUsage(billed, cp.Child, measuring); !ok || asUsage {
			if (partly || asUsage) && !cp.Late {
				// Staff see it once, on the first invoice after the
				// period, and add a line for any overage owed.
				o.unmeasured = append(o.unmeasured, cp)
			}
			continue
		}
		rate, err := childRate(sp)
		if err != nil {
			return nil, fmt.Errorf("child service %s: %w", cp.Child, err)
		}
		query, measurable := run.queryOffer(offer, cp, sp)
		if !measurable {
			continue
		}
		lines, through, err := r.Usage.PriceUsage(ctx, account, invoicerun.Period{Start: from, End: cp.Period.End},
			[]usagev1alpha1.UsagePricingOffer{{Name: query, StartTime: metav1.NewTime(from), EndTime: metav1.NewTime(cp.Period.End)}})
		if err != nil {
			return nil, fmt.Errorf("child service %s: %w", cp.Child, err)
		}
		if o.complete.IsZero() || through.Before(o.complete) {
			o.complete = through
		}
		used := new(big.Rat)
		for _, l := range lines {
			if l.ServiceKey != cp.Child {
				continue
			}
			q, ok := new(big.Rat).SetString(l.Quantity)
			if !ok {
				return nil, fmt.Errorf("child service %s: usage %q isn't a decimal", cp.Child, l.Quantity)
			}
			used.Add(used, q)
		}
		var discount int64
		if sp.Discount != nil {
			discount = int64(sp.Discount.Percentage)
		}
		o.measured = append(o.measured, cp)
		u := invoicerun.Overage(cp, used, rate, discount)
		u.Key, u.Meter, u.Name, u.Unit = overageKey(cp.Child), sp.Spec.Metric, lineDescription(sp), sp.Spec.PricingUnit
		o.usage = append(o.usage, u)
		rates[periodRateKey(u.Key, cp.Period)] = usageRate{
			serviceKey: cp.Child, pricing: sp.Name, unit: sp.Spec.PricingUnit, meter: sp.Spec.Metric,
			parentKey: cp.Parent, location: locations[cp.Parent],
		}
	}
	return o, nil
}

// queryOffer is the Offer a child's usage is read on: the one its rate is
// from, or, when a preview proposes that one and it isn't published, the
// latest published Offer the account has been on with the child on the same
// meter. The usage provider only prices published Offers, and reading
// usage needs no more than the meter. measurable is false when there's none:
// a preview of a child that's new on the proposed Offer.
func (run *accountRun) queryOffer(offer string, cp invoicerun.ChildPeriod, sp billingv1alpha1.ServicePricingSnapshot) (string, bool) {
	if o, ok := run.offers[offer]; ok && o.Spec.LaunchStage == billingv1alpha1.OfferLaunchStageGA {
		return offer, true
	}
	for i := len(run.history) - 1; i >= 0; i-- {
		o := run.history[i].Offer
		if o.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
			continue
		}
		if line, found := run.childOn(o.Name, cp); found && line.Spec.Metric == sp.Spec.Metric {
			return o.Name, true
		}
	}
	return "", false
}

// overage is what priceOverage found: the overage to bill, the periods it
// measured, the ones it couldn't that staff should look at, and how far
// usage is complete, zero when it made no query.
type overage struct {
	usage      []invoicerun.PricedUsage
	measured   []invoicerun.ChildPeriod
	unmeasured []invoicerun.ChildPeriod
	complete   time.Time
}

// InvoiceDraftHoldChildNotMeasured holds the first invoice after a master
// period a child service was on for, when billing couldn't measure it: the
// child was added, dropped or moved to another meter part way through, or
// part of its usage was already billed as plain usage. Billing bills no
// overage for it, so nothing is billed twice; staff add a line for any
// that's owed.
const InvoiceDraftHoldChildNotMeasured = "ChildNotMeasured"

// unmeasuredHold says which children's periods weren't measured.
func unmeasuredHold(periods []invoicerun.ChildPeriod) billingv1alpha1.InvoiceDraftHold {
	var each []string
	for _, cp := range periods {
		each = append(each, fmt.Sprintf("%s from %s to %s", cp.Child, cp.Period.Start.Format(time.DateOnly),
			cp.Period.End.AddDate(0, 0, -1).Format(time.DateOnly)))
	}
	return billingv1alpha1.InvoiceDraftHold{Check: InvoiceDraftHoldChildNotMeasured, Message: "overage for " + strings.Join(each, ", ") +
		" wasn't measured: the service changed part way through the period, or part of its usage was billed another way. " +
		"Add a line for any overage owed, then release the invoice."}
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
