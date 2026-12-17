// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestSummarizeServices(t *testing.T) {
	at := func(m time.Month, d int) *metav1.Time {
		return &metav1.Time{Time: time.Date(2026, m, d, 0, 0, 0, 0, time.UTC)}
	}
	a := contractAccount()
	a.Status.Prices = []billingv1alpha1.BillingAccountPrice{
		{Name: "rack-v2", Key: "rack-v2-dfw", Location: "us-central-1", DisplayName: "Colocation Rack", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "1000.00", Quantity: 2, Interval: billingv1alpha1.ChargeIntervalMonthly},
	}
	a.Status.Services = []billingv1alpha1.BillingAccountService{
		{Key: "setup", DisplayName: "Rack Setup", ChargeType: billingv1alpha1.ChargeTypeOneTime, Currency: "USD", Amount: "500", ServicePeriod: &billingv1alpha1.ServicePeriod{Start: "2026-12-20", End: "2026-12-21"}},
		{
			Key: "rack-v2-dfw", DisplayName: "Colocation Rack", Description: "Space for one rack.", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "1000.00", Quantity: 2,
			Interval: billingv1alpha1.ChargeIntervalMonthly, BillingTiming: billingv1alpha1.BillingTimingInArrears,
			Location: &billingv1alpha1.ServiceLocation{Name: "us-central-1", DisplayName: "Dallas"},
			StartsAt: at(time.September, 1), EndsAt: at(time.December, 31), LastBilledPeriod: &billingv1alpha1.BilledPeriod{Start: *at(time.November, 1), End: *at(time.December, 1)},
		},
	}

	got := SummarizeServices(a)
	if len(got) != 2 || got[0].Location != "Dallas" || got[1].Name != "Rack Setup" {
		t.Fatalf("services = %+v, want the one at a location first", got)
	}
	rack, setup := got[0], got[1]
	if rack.Price != "$2,000 / month" || rack.Billed != "In arrears" || rack.StartsAt != "2026-09-01" || rack.RenewsAt != "" ||
		rack.LastDay != "2026-12-30" || rack.LastBilledPeriod != "2026-11-01 to 2026-11-30" {
		t.Errorf("rack = %+v", rack)
	}
	if setup.Billed != "Once" || setup.ServicePeriod != "2026-12-20 to 2026-12-21" || setup.StartsAt != "" {
		t.Errorf("setup = %+v", setup)
	}

	// They take the contract's place, in the account and its prices, where
	// two of something at the public price isn't a different price.
	if s := SummarizeAccount(a, nil, accountNow); len(s.Services) != 2 || s.Contract != nil {
		t.Errorf("services %+v, contract %+v", s.Services, s.Contract)
	}
	public := &PublicPrices{byServicePricing: map[string]billingv1alpha1.PriceListPrice{"rack-v2": {
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "1000.00", Interval: billingv1alpha1.ChargeIntervalMonthly,
	}}}
	prices, compared := ComparePrices(a, PriceFilter{}, public)
	if len(prices) != 1 || prices[0].Location != "Dallas" || prices[0].InContract || prices[0].Description == "" || prices[0].Standard != nil || compared != 1 {
		t.Errorf("prices = %+v, compared %d", prices, compared)
	}
}
