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
}

// ServicesFromOffers returns an account's services from the Offers it has
// been on, oldest first. An Offer line is a service, and a line with the
// same key on a later Offer is the same service: its quantity, amount and
// discount there are a change from that Offer's start, and its dates the
// latest. A line dropped from a later Offer ends when that Offer starts,
// unless it ended before. Usage lines aren't services: the usage provider
// prices them.
func ServicesFromOffers(offers []OfferAt) ([]Service, error) {
	byKey := map[string]int{}
	var out []Service
	for i, at := range offers {
		from := at.From.UTC()
		on := map[string]bool{}
		for _, sp := range at.Offer.Spec.ServicePricings {
			if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage {
				continue
			}
			key := validation.SnapshotServiceKey(sp)
			on[key] = true
			terms, err := termsOf(sp, from)
			if err != nil {
				return nil, fmt.Errorf("offer %s line %s: %w", at.Offer.Name, key, err)
			}
			j, seen := byKey[key]
			switch {
			case !seen:
				svc, err := serviceOf(sp, key, from)
				if err != nil {
					return nil, fmt.Errorf("offer %s line %s: %w", at.Offer.Name, key, err)
				}
				svc.Terms = []Terms{terms}
				byKey[key] = len(out)
				out = append(out, svc)
			case out[j].OneTime:
				// A one-time fee is charged once, whichever Offers carry it.
			default:
				out[j].Pricing = sp.Name
				out[j].Terms = append(out[j].Terms, terms)
				if sp.EndsAt != nil {
					end := sp.EndsAt.UTC()
					out[j].EndsAt = &end
				}
				// A line that ended on an earlier Offer and is back on this
				// one starts again from this Offer.
				if out[j].EndsAt != nil && !out[j].EndsAt.After(from) && sp.EndsAt == nil {
					out[j].EndsAt = nil
				}
			}
		}
		if i == 0 {
			continue
		}
		for key, j := range byKey {
			if on[key] || out[j].OneTime || (out[j].EndsAt != nil && !out[j].EndsAt.After(from)) {
				continue
			}
			end := from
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

// termsOf is what a line charges, from an Offer that started applying at
// from: that's also when the change was made.
func termsOf(sp billingv1alpha1.ServicePricingSnapshot, from time.Time) (Terms, error) {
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
	return Terms{From: from, MadeAt: from, Quantity: quantity, UnitAmount: amount, DiscountPercent: discount}, nil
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
