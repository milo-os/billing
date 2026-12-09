// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The price list (PriceList.status) writes prices for people the same way
// the portal, datumctl and Patch do, so it uses these.

// RateDisplay writes a usage rate, a decimal string in currency per
// pricingUnit, the way the pricing page does: "$1.00 per million requests",
// "$0.05 per GB", or "Free". perHour is set for a per-second rate.
func RateDisplay(rate, pricingUnit, currency string) (price, perHour string) {
	return formatRate(ParseDecimal(rate), parseRateUnit(pricingUnit), currency)
}

// TierRangeDisplay writes the usage a graduated band covers: "0 – 200 GB",
// "200 GB – 10 TB" or "150 TB+". from is the previous band's upTo, ignored
// on the first band.
func TierRangeDisplay(from, upTo string, first bool, pricingUnit string) string {
	return tierRange(from, upTo, first, parseRateUnit(pricingUnit))
}

// QuantityDisplay writes an amount of usage in pricingUnit with its unit:
// 500,000 GB is "500 TB", 2,000,000 requests is "2M requests".
func QuantityDisplay(quantity, pricingUnit string) string {
	return withUnit(tierBound(quantity, parseRateUnit(pricingUnit)))
}

// FeeDisplay writes what a OneTime or Recurring price charges, e.g. "$5,000"
// or "$1,200 / month", before any discount.
func FeeDisplay(p billingv1alpha1.BillingAccountPrice) string {
	p.DiscountPercentage = 0
	return planFeeSummary(p).Price
}
