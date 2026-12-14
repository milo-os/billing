// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"fmt"
	"math/big"
	"time"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// OfferAt is an Offer an account was on, from when it started applying:
// an entry of BillingEntitlement status.offers with its Offer.
type OfferAt struct {
	Offer *billingv1alpha1.Offer
	From  time.Time
	// MadeAt is when the account was moved onto the Offer. Unset, it's
	// From.
	MadeAt time.Time
}

// ServicesFromOffers returns an account's services from the Offers it has
// been on, oldest first. An Offer line is a service, and a line with the
// same key on a later Offer is the same service: its quantity, amount and
// discount there are a change from that Offer, and its dates the latest.
// A line dropped from a later Offer ends when that Offer takes effect: the
// later of when it applies and when it was made, as for a change of terms,
// so a backdated Offer never ends a period that had already started. A
// line that comes back after it ended is a new service from that Offer,
// so the time it was off isn't billed. Usage lines aren't services: the
// usage provider prices them.
func ServicesFromOffers(offers []OfferAt) ([]Service, error) {
	byKey := map[string]int{}
	var out []Service
	for i, at := range offers {
		from := at.From.UTC()
		madeAt := at.MadeAt.UTC()
		if at.MadeAt.IsZero() {
			madeAt = from
		}
		effective := effectiveFrom(Terms{From: from, MadeAt: madeAt})
		on := map[string]bool{}
		for _, sp := range at.Offer.Spec.ServicePricings {
			if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage {
				continue
			}
			key := validation.SnapshotServiceKey(sp)
			on[key] = true
			terms, err := termsOf(sp, from, madeAt)
			if err != nil {
				return nil, fmt.Errorf("offer %s line %s: %w", at.Offer.Name, key, err)
			}
			id := key
			if date, ok := oneTimeDate(sp); ok && sp.Spec.ChargeType == billingv1alpha1.ChargeTypeOneTime {
				// A one-time fee is the same fee on a later Offer when its
				// date is too: a new contract's setup fee dated for that
				// contract is a new charge under the same key. Without a
				// date it's the same fee, so it's never charged twice.
				id = key + "@" + date.Format(time.DateOnly)
			}
			j, seen := byKey[id]
			back := seen && !out[j].OneTime && out[j].EndsAt != nil && !out[j].EndsAt.After(effective)
			switch {
			case !seen || back:
				// A line that ended and is back starts a new service from
				// this Offer, never before the old one ended.
				start := from
				if back && start.Before(*out[j].EndsAt) {
					start = *out[j].EndsAt
				}
				svc, err := serviceOf(sp, key, start)
				if err != nil {
					return nil, fmt.Errorf("offer %s line %s: %w", at.Offer.Name, key, err)
				}
				svc.Terms = []Terms{terms}
				byKey[id] = len(out)
				out = append(out, svc)
			case out[j].OneTime:
				// The same one-time fee is charged once, whichever Offers
				// carry it.
			default:
				out[j].Pricing = sp.Name
				out[j].Terms = append(out[j].Terms, terms)
				if sp.EndsAt != nil {
					end := sp.EndsAt.UTC()
					out[j].EndsAt = &end
				}
			}
		}
		if i == 0 {
			continue
		}
		for _, j := range byKey {
			if on[out[j].Key] || out[j].OneTime || (out[j].EndsAt != nil && !out[j].EndsAt.After(effective)) {
				continue
			}
			end := effective
			out[j].EndsAt = &end
		}
	}
	return out, nil
}

// serviceOf is the service a line starts, on an Offer that started
// applying at from.
func serviceOf(sp billingv1alpha1.ServicePricingSnapshot, key string, from time.Time) (Service, error) {
	svc := Service{Key: key, Pricing: sp.Name, StartsAt: from}
	if sp.StartsAt != nil {
		svc.StartsAt = sp.StartsAt.UTC()
	}
	if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeOneTime {
		svc.OneTime = true
		if p := sp.ServicePeriod; p != nil {
			start, err1 := time.Parse(time.DateOnly, p.Start)
			end, err2 := time.Parse(time.DateOnly, p.End)
			if err1 != nil || err2 != nil {
				return Service{}, fmt.Errorf("service period %s to %s isn't two dates", p.Start, p.End)
			}
			svc.OncePeriod = Period{start, end.AddDate(0, 0, 1)}
			svc.StartsAt = start
		}
		return svc, nil
	}

	months, err := intervalMonths(sp.Spec.Interval)
	if err != nil {
		return Service{}, err
	}
	svc.IntervalMonths = months
	svc.InArrears = validation.SnapshotBillingTiming(sp) == billingv1alpha1.BillingTimingInArrears
	svc.AlignToInvoiceDate = sp.AlignToInvoiceDate
	svc.BillingStartsAt = validation.ServiceBillingStart(svc.StartsAt)
	if sp.BillingStartsAt != nil {
		svc.BillingStartsAt = sp.BillingStartsAt.UTC()
	}
	switch {
	case sp.EndsAt != nil:
		end := sp.EndsAt.UTC()
		svc.EndsAt = &end
	case sp.Periods > 0:
		end := svc.BillingStartsAt.AddDate(0, months*int(sp.Periods), 0)
		svc.EndsAt = &end
	}
	return svc, nil
}

// oneTimeDate is the date a one-time line gives its fee, its supply date
// or its activation, when it gives one.
func oneTimeDate(sp billingv1alpha1.ServicePricingSnapshot) (time.Time, bool) {
	if sp.ServicePeriod != nil {
		if t, err := time.Parse(time.DateOnly, sp.ServicePeriod.Start); err == nil {
			return t, true
		}
	}
	if sp.StartsAt != nil {
		return sp.StartsAt.UTC().Truncate(24 * time.Hour), true
	}
	return time.Time{}, false
}

// termsOf is what a line charges, on an Offer that started applying at
// from, moved onto at madeAt.
func termsOf(sp billingv1alpha1.ServicePricingSnapshot, from, madeAt time.Time) (Terms, error) {
	amount, ok := new(big.Rat).SetString(sp.Spec.Amount)
	if !ok {
		return Terms{}, fmt.Errorf("amount %q isn't a decimal", sp.Spec.Amount)
	}
	quantity := int64(sp.Quantity)
	if quantity == 0 {
		quantity = 1
	}
	var discount int64
	if sp.Discount != nil {
		discount = int64(sp.Discount.Percentage)
	}
	return Terms{From: from, MadeAt: madeAt, Quantity: quantity, UnitAmount: amount, DiscountPercent: discount}, nil
}

func intervalMonths(i billingv1alpha1.ChargeInterval) (int, error) {
	switch i {
	case billingv1alpha1.ChargeIntervalMonthly:
		return 1, nil
	case billingv1alpha1.ChargeIntervalQuarterly:
		return 3, nil
	case billingv1alpha1.ChargeIntervalAnnual:
		return 12, nil
	}
	return 0, fmt.Errorf("interval %q isn't monthly, quarterly or annual", i)
}
