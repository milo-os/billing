// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"sort"
	"time"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// ServiceSummary is one service a billing account has, other than its
// usage: what it is, where, what it's charged and when it renews. Its price
// is before its discount.
type ServiceSummary struct {
	PriceSummary
	// StartsAt is the day a recurring service started, or will.
	StartsAt string `json:"startsAt,omitempty"`
	// RenewsAt is the day its next period starts, or its first for one that
	// hasn't started. Unset when it has no more. EndsAt is then the day
	// after its last.
	RenewsAt string `json:"renewsAt,omitempty"`
	// LastBilledPeriod is the last period billed for it, e.g. "2026-12-01 to
	// 2026-12-31". Unset until its first invoice.
	LastBilledPeriod string `json:"lastBilledPeriod,omitempty"`
}

// SummarizeServices lists the account's services, those at a location first,
// by location, and otherwise in billing's order. Nil when it has none, or
// billing doesn't say.
func SummarizeServices(a *billingv1alpha1.BillingAccount) []ServiceSummary {
	var out []ServiceSummary
	for _, svc := range a.Status.Services {
		out = append(out, serviceSummary(svc))
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Location, out[j].Location
		if (a == "") != (b == "") {
			return a != ""
		}
		return a < b
	})
	return out
}

func serviceSummary(svc billingv1alpha1.BillingAccountService) ServiceSummary {
	s := ServiceSummary{
		PriceSummary: fee{
			name: svc.Key, displayName: svc.DisplayName, serviceRef: svc.ServiceRef, chargeType: svc.ChargeType,
			amount: svc.Amount, currency: svc.Currency, pricingUnit: svc.PricingUnit, quantity: svc.Quantity,
			interval: svc.Interval, discount: svc.DiscountPercentage,
		}.summary(),
		StartsAt: dateOf(svc.StartsAt),
		RenewsAt: dateOf(svc.NextRenewalAt),
	}
	s.Description, s.EndsAt = svc.Description, dateOf(svc.EndsAt)
	if svc.Location != nil {
		s.Location = svc.Location.DisplayName
	}
	switch svc.BillingTiming {
	case billingv1alpha1.BillingTimingInAdvance:
		s.Billed = "In advance"
	case billingv1alpha1.BillingTimingInArrears:
		s.Billed = "In arrears"
	}
	if p := svc.ServicePeriod; p != nil && p.Start != "" {
		s.ServicePeriod = p.Start + " to " + p.End
	}
	if p := svc.LastBilledPeriod; p != nil {
		// The period's end is the start of the next.
		s.LastBilledPeriod = p.Start.UTC().Format(time.DateOnly) + " to " + p.End.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	}
	return s
}
