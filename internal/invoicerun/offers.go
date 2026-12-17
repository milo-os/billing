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

// OpenMeterPeriods is how OpenMeter counted the periods of an account's
// recurring fees before billing took over invoicing it.
type OpenMeterPeriods struct {
	// Anchor is a date every fee's periods are counted from, backwards and
	// forwards, by the fee's own interval: the start of a contract that
	// bills on the day it starts, else the billing day in January 2025. So
	// on a contract billed on the 15th, a quarterly fee renews on the 15th
	// of January, April, July and October. Zero leaves every service to
	// count from its own start.
	Anchor time.Time
	// SwitchDate is when billing takes over, zero before the account
	// switches. A line made on or after it was never OpenMeter's.
	SwitchDate time.Time
}

// billingStart is when the first whole period starts of a service
// OpenMeter billed: the first date on or after start that its periods,
// counted from the anchor, renew on. The days before it are a stub.
func (o OpenMeterPeriods) billingStart(start time.Time, months int) time.Time {
	anchor := o.Anchor.UTC()
	between := (start.Year()-anchor.Year())*12 + int(start.Month()) - int(anchor.Month())
	// One interval early, then forwards: the division rounds towards zero.
	k := between/months - 1
	for {
		at := anchor.AddDate(0, k*months, 0)
		if !at.Before(start) {
			return at
		}
		k++
	}
}

// counts reports whether OpenMeter counted a line's periods: it was made
// before the switch date and gives no dates of its own.
func (o OpenMeterPeriods) counts(sp billingv1alpha1.ServicePricingSnapshot, madeAt time.Time) bool {
	return !o.Anchor.IsZero() && (o.SwitchDate.IsZero() || madeAt.Before(o.SwitchDate)) &&
		sp.StartsAt == nil && sp.BillingStartsAt == nil && !sp.AlignToInvoiceDate
}

// ServicesFromOffers returns an account's services from the Offers it has
// been on, oldest first. An Offer line is a service, and a line with the
// same key on a later Offer is the same service: its quantity, amount,
// discount, interval and timing there are a change from that Offer, and its
// end is the latest one's. Its start never changes.
// A line dropped from a later Offer ends when that Offer takes effect: the
// later of when it applies and when it was made, as for a change of terms,
// so a backdated Offer never ends a period that had already started. A
// line that comes back after it ended is a new service from that Offer,
// so the time it was off isn't billed. Back before the period it ended in
// is over, it was never off, and carries on. One that reached its own end
// stays ended on the Offers that carry it over, unless they give it a later
// end.
// Usage lines aren't services: the usage provider prices them.
//
// A recurring line OpenMeter was billing, with no dates of its own, keeps
// the periods OpenMeter counted for it (see OpenMeterPeriods), so billing's
// first period starts where OpenMeter's last one ended. Any other counts
// from its own start.
func ServicesFromOffers(offers []OfferAt, openMeter OpenMeterPeriods) ([]Service, error) {
	byKey := map[string]int{}
	var before map[string]bool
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
			// The Offer before has the line too, so it wasn't dropped: it
			// reached its own end.
			finished := back && before[key]
			var end *time.Time
			if seen && !out[j].OneTime {
				end = endOf(sp, out[j].BillingStartsAt, terms.IntervalMonths)
			}
			switch {
			case finished && end != nil && !end.After(*out[j].EndsAt):
				// Carried over as it was.
			case !seen || back && !effective.Before(billedTo(out[j])):
				// A line that ended and is back starts a new service from
				// this Offer, never before the old one ended.
				start := from
				if back && start.Before(*out[j].EndsAt) {
					start = *out[j].EndsAt
				}
				var counted *OpenMeterPeriods
				if openMeter.counts(sp, madeAt) {
					counted = &openMeter
				}
				svc, err := serviceOf(sp, key, start, counted)
				if err != nil {
					return nil, fmt.Errorf("offer %s line %s: %w", at.Offer.Name, key, err)
				}
				svc.Terms = []Terms{terms}
				if finished {
					// Its periods are still counted from when it first started.
					svc.EndsAt = end
				}
				byKey[id] = len(out)
				out = append(out, svc)
			case out[j].OneTime:
				// The same one-time fee is charged once, whichever Offers
				// carry it.
			default:
				out[j].Pricing, out[j].Location = sp.Name, sp.Location
				out[j].Terms = append(out[j].Terms, terms)
				if sp.EndsAt == nil && end != nil && end.Before(effective) {
					// Fewer periods than it's had already: it ends now, and
					// what it's had stays billed.
					end = &effective
				}
				out[j].EndsAt = end
			}
		}
		before = on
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
// applying at from. openMeter is set for a line whose periods OpenMeter
// counted.
func serviceOf(sp billingv1alpha1.ServicePricingSnapshot, key string, from time.Time, openMeter *OpenMeterPeriods) (Service, error) {
	// Services bill whole days, and an Offer applies from the moment staff
	// moved the account onto it.
	svc := Service{Key: key, Pricing: sp.Name, Location: sp.Location, StartsAt: from.Truncate(24 * time.Hour)}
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
	svc.AlignToInvoiceDate = sp.AlignToInvoiceDate
	svc.BillingStartsAt = validation.ServiceBillingStart(svc.StartsAt)
	switch {
	case sp.BillingStartsAt != nil:
		svc.BillingStartsAt = sp.BillingStartsAt.UTC()
	case openMeter != nil:
		svc.BillingStartsAt = openMeter.billingStart(svc.StartsAt, months)
	}
	svc.EndsAt = endOf(sp, svc.BillingStartsAt, months)
	return svc, nil
}

// billedTo is the end of the period a service that ends is billed to: the
// one its end falls in. A service lined up with the invoice date is taken
// to be billed to its end, since the day it renews on isn't known here.
func billedTo(svc Service) time.Time {
	if svc.AlignToInvoiceDate {
		return *svc.EndsAt
	}
	ps := periods(svc, 1, *svc.EndsAt)
	if len(ps) == 0 {
		return *svc.EndsAt
	}
	return ps[len(ps)-1].End
}

// endOf is when a line ends a recurring service that started billing at
// billingStart: the date it gives, or after its number of periods, counted
// from there at its interval. Nil when it has no end.
func endOf(sp billingv1alpha1.ServicePricingSnapshot, billingStart time.Time, months int) *time.Time {
	var end time.Time
	switch {
	case sp.EndsAt != nil:
		end = sp.EndsAt.UTC()
	case sp.Periods > 0:
		end = billingStart.AddDate(0, months*int(sp.Periods), 0)
	default:
		return nil
	}
	return &end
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
	terms := Terms{From: from, MadeAt: madeAt, Quantity: quantity, UnitAmount: amount, DiscountPercent: discount}
	if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring {
		months, err := intervalMonths(sp.Spec.Interval)
		if err != nil {
			return Terms{}, err
		}
		terms.IntervalMonths = months
		terms.InArrears = validation.SnapshotBillingTiming(sp) == billingv1alpha1.BillingTimingInArrears
	}
	return terms, nil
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
