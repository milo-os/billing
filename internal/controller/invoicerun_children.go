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
// the child services on any of them, each once.
func offersAndChildren(be *billingv1alpha1.BillingEntitlement, offers []invoicerun.OfferAt) (map[string]*billingv1alpha1.Offer, []invoicerun.Child) {
	byName := map[string]*billingv1alpha1.Offer{}
	for _, at := range offers {
		byName[at.Offer.Name] = at.Offer
	}
	seen := map[invoicerun.Child]bool{}
	var children []invoicerun.Child
	for _, o := range be.Status.Offers {
		offer, ok := byName[o.Name]
		if !ok {
			continue
		}
		for _, sp := range offer.Spec.ServicePricings {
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

// childKeys is the keys of the child services.
func childKeys(children []invoicerun.Child) map[string]bool {
	out := make(map[string]bool, len(children))
	for _, c := range children {
		out[c.Key] = true
	}
	return out
}

// childLine is the child's line on the last Offer that applied during p
// and has it, and that Offer's name. ok is false when none has it: the
// child wasn't on the account then.
func (run *accountRun) childLine(c invoicerun.ChildPeriod) (offer string, sp billingv1alpha1.ServicePricingSnapshot, ok bool) {
	history := run.be.Status.Offers
	for i := len(history) - 1; i >= 0; i-- {
		if !history[i].From.Before(&metav1.Time{Time: c.Period.End}) {
			continue
		}
		o, found := run.offers[history[i].Name]
		if !found {
			continue
		}
		for _, line := range o.Spec.ServicePricings {
			if line.ParentKey == c.Parent && validation.SnapshotServiceKey(line) == c.Child {
				return o.Name, line, true
			}
		}
	}
	return "", billingv1alpha1.ServicePricingSnapshot{}, false
}

// priceOverage measures each child service over its master's periods and
// prices what's above the master's commitment, at the child's rate on the
// last Offer over the period that has it. It adds each child's line
// metadata to rates, and returns how far usage is complete: the earliest
// any query reported.
//
// The whole period is one query on that Offer, so the meter's aggregation,
// such as the peak, covers the whole period.
func (r *InvoiceRunReconciler) priceOverage(ctx context.Context, account types.NamespacedName, periods []invoicerun.ChildPeriod,
	run *accountRun, rates map[string]usageRate) ([]invoicerun.PricedUsage, time.Time, error) {
	var (
		out      []invoicerun.PricedUsage
		complete time.Time
	)
	if len(periods) == 0 {
		return nil, complete, nil
	}
	if r.Usage == nil {
		return nil, complete, fmt.Errorf("no usage provider")
	}
	locations := map[string]string{}
	for _, s := range run.services {
		locations[s.Key] = s.Location
	}
	for _, cp := range periods {
		offer, sp, ok := run.childLine(cp)
		if !ok {
			continue
		}
		rate, err := childRate(sp)
		if err != nil {
			return nil, complete, fmt.Errorf("child service %s: %w", cp.Child, err)
		}
		lines, through, err := r.Usage.PriceUsage(ctx, account, cp.Period, []usagev1alpha1.UsagePricingOffer{{
			Name: offer, StartTime: metav1.NewTime(cp.Period.Start), EndTime: metav1.NewTime(cp.Period.End),
		}})
		if err != nil {
			return nil, complete, fmt.Errorf("child service %s: %w", cp.Child, err)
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
				return nil, complete, fmt.Errorf("child service %s: usage %q isn't a decimal", cp.Child, l.Quantity)
			}
			used.Add(used, q)
		}
		var discount int64
		if sp.Discount != nil {
			discount = int64(sp.Discount.Percentage)
		}
		u := invoicerun.Overage(cp, used, rate, discount)
		u.Meter, u.Name, u.Unit = sp.Spec.Metric, lineDescription(sp), sp.Spec.PricingUnit
		out = append(out, u)
		rates[cp.Child] = usageRate{
			serviceKey: cp.Child, pricing: sp.Name, unit: sp.Spec.PricingUnit, meter: sp.Spec.Metric,
			parentKey: cp.Parent, location: locations[cp.Parent],
		}
	}
	return out, complete, nil
}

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
