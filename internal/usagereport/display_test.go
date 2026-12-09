// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"testing"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestRateDisplay(t *testing.T) {
	tests := []struct {
		name                 string
		rate, unit, currency string
		wantPrice, wantHour  string
	}{
		{"zero is free", "0", "GB", "USD", "Free", ""},
		{"per data unit", "0.05", "GB", "USD", "$0.05 per GB", ""},
		{"tiny counted rate per million", "0.000001", "request", "USD", "$1.00 per million requests", ""},
		{"hourly rate", "0.0504", "vcpu-hour", "USD", "$0.0504 per vCPU per hour", ""},
		{"per second shows the hourly rate", "0.000014", "vcpu-second", "USD", "$0.00001400 per vCPU per second", "$0.0504 per vCPU per hour"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			price, hour := RateDisplay(tt.rate, tt.unit, tt.currency)
			if price != tt.wantPrice || hour != tt.wantHour {
				t.Errorf("RateDisplay(%q,%q,%q) = %q, %q; want %q, %q",
					tt.rate, tt.unit, tt.currency, price, hour, tt.wantPrice, tt.wantHour)
			}
		})
	}
}

func TestTierRangeDisplay(t *testing.T) {
	tests := []struct {
		name       string
		from, upTo string
		first      bool
		unit, want string
	}{
		{"first band starts at zero", "", "200", true, "GB", "0 – 200 GB"},
		{"first band ignores from", "999", "200", true, "GB", "0 – 200 GB"},
		{"middle band in two units", "200", "10000", false, "GB", "200 GB – 10 TB"},
		{"middle band sharing a unit", "10000", "150000", false, "GB", "10 – 150 TB"},
		{"open last band", "150000", "", false, "GB", "150 TB+"},
		{"single open band", "", "", true, "GB", "All usage"},
		{"counted things", "", "1000000", true, "request", "0 – 1M requests"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TierRangeDisplay(tt.from, tt.upTo, tt.first, tt.unit); got != tt.want {
				t.Errorf("TierRangeDisplay(%q,%q,%v,%q) = %q, want %q", tt.from, tt.upTo, tt.first, tt.unit, got, tt.want)
			}
		})
	}
}

func TestQuantityDisplay(t *testing.T) {
	tests := []struct{ name, quantity, unit, want string }{
		{"data scales up", "500000", "GB", "500 TB"},
		{"data below the next unit", "500", "GB", "500 GB"},
		{"counted things", "2000000", "request", "2M requests"},
		{"not a number is passed through", "lots", "GB", "lots GB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := QuantityDisplay(tt.quantity, tt.unit); got != tt.want {
				t.Errorf("QuantityDisplay(%q,%q) = %q, want %q", tt.quantity, tt.unit, got, tt.want)
			}
		})
	}
}

func TestFeeDisplay(t *testing.T) {
	tests := []struct {
		name string
		p    billingv1alpha1.BillingAccountPrice
		want string
	}{
		{"one-time fee", billingv1alpha1.BillingAccountPrice{
			ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "5000", Currency: "USD"}, "$5,000"},
		{"recurring fee", billingv1alpha1.BillingAccountPrice{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "1200", Currency: "USD",
			Interval: billingv1alpha1.ChargeIntervalMonthly}, "$1,200 / month"},
		{"a discount is not applied", billingv1alpha1.BillingAccountPrice{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "1200", Currency: "USD",
			Interval: billingv1alpha1.ChargeIntervalMonthly, DiscountPercentage: 50}, "$1,200 / month"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FeeDisplay(tt.p); got != tt.want {
				t.Errorf("FeeDisplay = %q, want %q", got, tt.want)
			}
		})
	}
}
