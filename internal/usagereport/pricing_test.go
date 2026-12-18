// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func usagePrice(name, display, service, unit string, rates ...billingv1alpha1.PricingRate) billingv1alpha1.BillingAccountPrice {
	return billingv1alpha1.BillingAccountPrice{
		Name: name, DisplayName: display, ServiceRef: service, SKU: "SKU-" + name,
		ChargeType: billingv1alpha1.ChargeTypeUsage, Currency: "USD", PricingUnit: unit, Rates: rates,
		Metric: service + "/" + name,
	}
}

func flat(rate string) billingv1alpha1.PricingRate { return billingv1alpha1.PricingRate{Flat: rate} }

func tiered(bands ...string) billingv1alpha1.PricingRate {
	r := billingv1alpha1.PricingRate{}
	for i := 0; i < len(bands); i += 2 {
		r.Tiered = append(r.Tiered, billingv1alpha1.PricingTierBand{UpTo: bands[i], Rate: bands[i+1]})
	}
	return r
}

func matchRate(dimension, value, rate string) billingv1alpha1.PricingRate {
	return billingv1alpha1.PricingRate{Match: &billingv1alpha1.DimensionMatch{Dimension: dimension, Value: value}, Flat: rate}
}

func accountWithPrices(prices ...billingv1alpha1.BillingAccountPrice) *billingv1alpha1.BillingAccount {
	a := &billingv1alpha1.BillingAccount{}
	a.Name = "acme-main"
	a.Spec.CurrencyCode = "USD"
	a.Status.Prices = prices
	return a
}

// The formats follow the cloud portal's price list, which follows the
// public pricing page.
func TestUsagePriceFormats(t *testing.T) {
	cases := []struct {
		name  string
		price billingv1alpha1.BillingAccountPrice
		want  PriceSummary
	}{
		{
			"tiny rates on counted things are per million",
			usagePrice("requests", "ALB Requests", "networking.datumapis.com", "request", flat("0.000001")),
			PriceSummary{Price: "$1.00 per million requests"},
		},
		{
			"tokens",
			usagePrice("tokens", "Output tokens", "assistant.miloapis.com", "token", flat("0.000015")),
			PriceSummary{Price: "$15.00 per million tokens"},
		},
		{
			"per-second rates go to eight places, with the hourly rate",
			usagePrice("cpu", "Compute vCPU", "compute.datumapis.com", "vcpu-second", flat("0.000014")),
			PriceSummary{Price: "$0.00001400 per vCPU per second", PerHour: "$0.0504 per vCPU per hour"},
		},
		{
			"memory",
			usagePrice("memory", "Compute Memory", "compute.datumapis.com", "gib-second", flat("0.0000045")),
			PriceSummary{Price: "$0.00000450 per GiB per second", PerHour: "$0.0162 per GiB per hour"},
		},
		{
			"data tiers are in TB where they fit",
			usagePrice("egress", "ALB Egress", "networking.datumapis.com", "GB", tiered("200", "0", "10000", "0.05", "150000", "0.04", "", "0.03")),
			PriceSummary{Tiers: []PriceTier{
				{Range: "0 – 200 GB", Price: "Free"},
				{Range: "200 GB – 10 TB", Price: "$0.05 per GB"},
				{Range: "10 – 150 TB", Price: "$0.04 per GB"},
				{Range: "150 TB+", Price: "$0.03 per GB"},
			}},
		},
		{
			"GiB tiers count in 1,024s",
			usagePrice("egress", "", "", "gib", tiered("10240", "0.05", "", "0.04")),
			PriceSummary{Tiers: []PriceTier{{Range: "0 – 10 TiB", Price: "$0.05 per GiB"}, {Range: "10 TiB+", Price: "$0.04 per GiB"}}},
		},
		{
			"GB tiers count in 1,000s",
			usagePrice("egress", "", "", "GB", tiered("10240", "0.05", "", "0.04")),
			PriceSummary{Tiers: []PriceTier{{Range: "0 – 10,240 GB", Price: "$0.05 per GB"}, {Range: "10,240 GB+", Price: "$0.04 per GB"}}},
		},
		{
			"counted tier boundaries are abbreviated",
			usagePrice("dns", "DNS Requests", "dns.networking.miloapis.com", "request", tiered("500000", "0", "", "0.0000006")),
			PriceSummary{Tiers: []PriceTier{
				{Range: "0 – 500K requests", Price: "Free"},
				{Range: "500K requests+", Price: "$0.60 per million requests"},
			}},
		},
		{
			"matched rates are labelled, with the catch-all after them",
			usagePrice("cpu", "Compute vCPU", "compute.datumapis.com", "vcpu-second", matchRate("runtime_class", "gpu", "0.0001"), flat("0.000014")),
			PriceSummary{Rates: []PriceRate{
				{For: "runtime_class: gpu", Price: "$0.00010000 per vCPU per second", PerHour: "$0.36 per vCPU per hour"},
				{For: "Everything else", Price: "$0.00001400 per vCPU per second", PerHour: "$0.0504 per vCPU per hour"},
			}},
		},
		{
			"matched rates that cost the same read as one price",
			usagePrice("memory", "Compute Memory", "compute.datumapis.com", "gib-second", matchRate("runtime_class", "general-purpose", "0.0000045"), flat("0.0000045")),
			PriceSummary{Price: "$0.00000450 per GiB per second", PerHour: "$0.0162 per GiB per hour"},
		},
	}
	for _, c := range cases {
		got := SummarizePrices(accountWithPrices(c.price), PriceFilter{})
		if len(got) != 1 {
			t.Fatalf("%s: prices = %+v", c.name, got)
		}
		p := got[0]
		if p.Price != c.want.Price || p.PerHour != c.want.PerHour || !reflect.DeepEqual(p.Tiers, c.want.Tiers) || !reflect.DeepEqual(p.Rates, c.want.Rates) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, p, c.want)
		}
	}
}

func planFee(name, display string, chargeType billingv1alpha1.ChargeType, interval billingv1alpha1.ChargeInterval, amount string, quantity int32) billingv1alpha1.BillingAccountPrice {
	return billingv1alpha1.BillingAccountPrice{
		Name: name, DisplayName: display, SKU: "SKU-" + name, ChargeType: chargeType, Interval: interval,
		Currency: "USD", Amount: amount, Quantity: quantity,
	}
}

// contractAccount has a contract with a server fee, in arrears for eight
// months and 10% off, and a setup fee; a support fee on the plan; and two
// usage prices.
func feeAccount() *billingv1alpha1.BillingAccount {
	server := planFee("server-v1", "Dedicated server", billingv1alpha1.ChargeTypeRecurring, billingv1alpha1.ChargeIntervalMonthly, "1000", 0)
	server.DiscountPercentage = 10
	a := accountWithPrices(
		usagePrice("requests", "ALB Requests", "networking.datumapis.com", "request", flat("0.000001")),
		planFee("support-v1", "Support", billingv1alpha1.ChargeTypeRecurring, billingv1alpha1.ChargeIntervalMonthly, "500", 0),
		server,
		usagePrice("cpu", "Compute vCPU", "compute.datumapis.com", "vcpu-second", flat("0.000014")),
	)
	return a
}

func TestSummarizePricesListsFeesThenUsage(t *testing.T) {
	got := SummarizePrices(feeAccount(), PriceFilter{})

	var labels []string
	for _, p := range got {
		labels = append(labels, p.Name)
	}
	if want := []string{"Support", "Dedicated server", "Compute vCPU", "ALB Requests"}; !reflect.DeepEqual(labels, want) {
		t.Fatalf("order = %v, want %v", labels, want)
	}
	if server := got[1]; server.Price != "$1,000 / month" || server.DiscountPercent != 10 || server.PriceAfterDiscount != "$900 / month" {
		t.Errorf("server fee = %+v", server)
	}
	if cpu := got[2]; cpu.Service != "Compute" || cpu.Meter != "compute.datumapis.com/cpu" {
		t.Errorf("cpu = %+v", cpu)
	}

	// SKUs are internal: no summary carries one.
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), "SKU") {
		t.Errorf("a price summary leaks a SKU: %s", data)
	}
}

func TestPlanFeeFormats(t *testing.T) {
	got := SummarizePrices(accountWithPrices(
		planFee("support-v1", "Support", billingv1alpha1.ChargeTypeRecurring, billingv1alpha1.ChargeIntervalMonthly, "1000", 3),
		planFee("licence-v1", "Licence", billingv1alpha1.ChargeTypeRecurring, billingv1alpha1.ChargeIntervalAnnual, "12000", 0),
		planFee("setup-v1", "", billingv1alpha1.ChargeTypeOneTime, "", "499.50", 0),
	), PriceFilter{})
	if got[0].Price != "$3,000 / month" || got[0].Quantity != "3 × $1,000" {
		t.Errorf("support = %+v", got[0])
	}
	if got[1].Price != "$12,000 / year" || got[1].Quantity != "" {
		t.Errorf("licence = %+v", got[1])
	}
	if got[2].Price != "$499.50" || got[2].Name != "setup-v1" || got[2].Billed != "Once" {
		t.Errorf("setup = %+v", got[2])
	}
}

func TestPriceFilter(t *testing.T) {
	a := feeAccount()
	count := func(f PriceFilter) int { return len(SummarizePrices(a, f)) }
	for _, c := range []struct {
		filter PriceFilter
		want   int
	}{
		{PriceFilter{Type: PriceTypeUsage}, 2},
		{PriceFilter{Type: PriceTypeFees}, 2},
		{PriceFilter{Search: "COMPUTE"}, 1},                      // by service
		{PriceFilter{Search: "datumapis.com/requests"}, 1},       // by meter
		{PriceFilter{Search: "server", Type: PriceTypeFees}, 1},  // by name
		{PriceFilter{Search: "server", Type: PriceTypeUsage}, 0}, // both must hold
		{PriceFilter{Search: "SKU"}, 0},                          // never by SKU
	} {
		if got := count(c.filter); got != c.want {
			t.Errorf("%+v: %d prices, want %d", c.filter, got, c.want)
		}
	}
}

func TestSummarizeDiscounts(t *testing.T) {
	a := accountWithPrices()
	if SummarizeDiscounts(a) != nil {
		t.Error("an account without discounts has no summary")
	}

	a.Status.Discounts = []billingv1alpha1.BillingAccountDiscount{
		{Name: "requests", DisplayName: "ALB Requests", Percentage: 100},
		{Name: "cpu", DisplayName: "Compute vCPU", Percentage: 100},
	}
	if d := SummarizeDiscounts(a); d.Percent != 100 || d.Summary != "100% off every price on the account" || len(d.Items) != 0 {
		t.Errorf("uniform = %+v", d)
	}

	a.Status.Discounts[0].Percentage = 0
	a.Status.Discounts = append(a.Status.Discounts, billingv1alpha1.BillingAccountDiscount{Name: "a-fee", Percentage: 20, ServiceRef: "networking.datumapis.com"})
	d := SummarizeDiscounts(a)
	if d.Percent != 0 || d.Summary != "Discounts on 2 of the account's 3 prices" || len(d.Items) != 2 {
		t.Fatalf("per price = %+v", d)
	}
	if d.Items[0] != (DiscountItem{Name: "Compute vCPU", Percent: 100}) || d.Items[1] != (DiscountItem{Name: "a-fee", Service: "Networking", Percent: 20}) {
		t.Errorf("items = %+v", d.Items)
	}
}

func TestFormatPricingUnit(t *testing.T) {
	for in, want := range map[string]string{"vcpu-second": "vCPU-second", "gib-second": "GiB-second", "token": "token", "gb": "GB"} {
		if got := FormatPricingUnit(in); got != want {
			t.Errorf("FormatPricingUnit(%q) = %q, want %q", in, got, want)
		}
	}
}

// A fee at two places is listed for each, with that place's discount.
func TestSummarizePricesByLocation(t *testing.T) {
	a := feeAccount()
	a.Status.Prices = nil
	for _, location := range []string{"dal-1", "chi-1"} {
		p := planFee("rack-v1", "Rack", billingv1alpha1.ChargeTypeRecurring, billingv1alpha1.ChargeIntervalMonthly, "1000", 1)
		p.Key, p.Location = "rack-v1-"+location, location
		if location == "dal-1" {
			p.DiscountPercentage = 10
		}
		a.Status.Prices = append(a.Status.Prices, p)
	}
	prices := SummarizePrices(a, PriceFilter{})
	if len(prices) != 2 || prices[0].Location != "dal-1" || prices[0].DiscountPercent != 10 ||
		prices[1].Location != "chi-1" || prices[1].DiscountPercent != 0 {
		t.Errorf("prices = %+v, want one at dal-1 with 10%% off and one at chi-1", prices)
	}
}
