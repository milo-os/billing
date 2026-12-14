// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// Fixtures.

func estUsagePrice(name, meter, unit string, rates ...EstimateRate) EstimatePrice {
	return EstimatePrice{
		ServicePricing: name, Name: name, Meter: meter, ChargeType: billingv1alpha1.ChargeTypeUsage,
		Currency: "USD", PricingUnit: unit, Rates: rates,
	}
}

func estFlat(rate string) EstimateRate { return EstimateRate{Flat: rate} }

func estTiers(bands ...string) EstimateRate {
	r := EstimateRate{}
	for i := 0; i < len(bands); i += 2 {
		r.Tiers = append(r.Tiers, EstimateTier{UpTo: bands[i], Rate: bands[i+1]})
	}
	return r
}

func estFee(name string, chargeType billingv1alpha1.ChargeType, amount string, quantity int32,
	interval billingv1alpha1.ChargeInterval) EstimatePrice {
	return EstimatePrice{
		ServicePricing: name, Name: name, ChargeType: chargeType, Currency: "USD",
		Amount: amount, Quantity: quantity, Interval: interval,
	}
}

func use(item, quantity string) EstimateUsage { return EstimateUsage{Item: item, Quantity: quantity} }

func useIn(item, quantity string, dims ...string) EstimateUsage {
	u := use(item, quantity)
	u.Dimensions = map[string]string{}
	for i := 0; i < len(dims); i += 2 {
		u.Dimensions[dims[i]] = dims[i+1]
	}
	return u
}

func match(dimension, value string) *billingv1alpha1.DimensionMatch {
	return &billingv1alpha1.DimensionMatch{Dimension: dimension, Value: value}
}

// The design doc's egress price: 200 GB free, then $0.05, $0.04 and $0.03
// per GB at 10 TB and 150 TB.
func docEgress() EstimatePrice {
	return estUsagePrice("egress-v1", "networking.datumapis.com/gateway/egress-bytes", "GB",
		estTiers("200", "0", "10000", "0.05", "150000", "0.04", "", "0.03"))
}

func estimate(t *testing.T, req EstimateRequest) Estimate {
	t.Helper()
	if req.Currency == "" {
		req.Currency = "USD"
	}
	est, err := EstimateCost(req)
	if err != nil {
		t.Fatalf("EstimateCost: %v", err)
	}
	// Whatever else, the figures add up.
	checkSums(t, est)
	return est
}

// checkSums checks the invariants every estimate keeps: bands add up to
// their line, counted lines to the subtotal, and the totals agree.
func checkSums(t *testing.T, est Estimate) {
	t.Helper()
	c := est.Currency
	minor := func(s string) *big.Int { return parseMinor(s, c) }
	text := func(n *big.Int) string { return minorDecimal(n, decimalsOf(c)) }
	subtotal, discounts := new(big.Int), new(big.Int)
	for _, l := range est.Lines {
		amount, discount := new(big.Int), new(big.Int)
		for _, b := range l.Bands {
			amount.Add(amount, minor(b.Amount))
			if b.Discount != "" {
				discount.Add(discount, minor(b.Discount))
			}
		}
		if amount.Cmp(minor(l.Amount)) != 0 {
			t.Errorf("%s: bands come to %s, line says %s", l.Item, text(amount), l.Amount)
		}
		if l.Discount != "" && discount.Cmp(minor(l.Discount)) != 0 {
			t.Errorf("%s: band discounts come to %s, line says %s", l.Item, text(discount), l.Discount)
		}
		after := new(big.Int).Sub(amount, discount)
		if after.Cmp(minor(l.AfterDiscount)) != 0 {
			t.Errorf("%s: after discount %s, want %s", l.Item, l.AfterDiscount, text(after))
		}
		if l.Counted {
			subtotal.Add(subtotal, amount)
			discounts.Add(discounts, discount)
		}
	}
	if text(subtotal) != est.Subtotal || text(discounts) != est.Discounts ||
		text(new(big.Int).Sub(subtotal, discounts)) != est.AfterDiscounts {
		t.Errorf("totals %s - %s = %s don't match the lines (%s - %s)", est.Subtotal, est.Discounts,
			est.AfterDiscounts, text(subtotal), text(discounts))
	}
	if est.Complete != (len(est.Unpriced) == 0) {
		t.Errorf("complete = %v with %d unpriced", est.Complete, len(est.Unpriced))
	}
	switch {
	case est.Complete && (est.Total != est.AfterDiscounts || est.TotalDisplay != est.AfterDiscountsDisplay):
		t.Errorf("complete estimate's total %q isn't its after-discounts %q", est.Total, est.AfterDiscounts)
	case !est.Complete && (est.Total != "" || est.TotalDisplay != ""):
		t.Errorf("incomplete estimate has a total %q", est.Total)
	}
	for _, want := range []string{NoteRounding, NoteInvoiceDifference, NoteNotAQuote} {
		if !hasEstimateNote(est, want) {
			t.Errorf("notes are missing %q", want)
		}
	}
	if hasEstimateNote(est, NoteIncomplete) == est.Complete {
		t.Errorf("incomplete note on a complete=%v estimate", est.Complete)
	}
}

func hasEstimateNote(est Estimate, note string) bool {
	for _, n := range est.Notes {
		if n == note {
			return true
		}
	}
	return false
}

func onlyLine(t *testing.T, est Estimate) EstimateLineResult {
	t.Helper()
	if len(est.Lines) != 1 {
		t.Fatalf("want one line, got %+v", est.Lines)
	}
	return est.Lines[0]
}

// The doc's examples.

// "For 600 TB of egress in a month, at public prices": 200 GB free, 9,800
// GB at $0.05, 140,000 GB at $0.04 and 450,000 GB at $0.03, $19,590.00.
func TestEstimateDocEgressExample(t *testing.T) {
	est := estimate(t, EstimateRequest{
		Prices: []EstimatePrice{docEgress()},
		Usage:  []EstimateUsage{use("networking.datumapis.com/gateway/egress-bytes", "600TB")},
	})
	line := onlyLine(t, est)
	if line.Quantity != "600000" || line.QuantityDisplay != "600 TB" || line.Unit != "GB" {
		t.Errorf("quantity = %q %q %q", line.Quantity, line.QuantityDisplay, line.Unit)
	}
	want := []EstimateBand{
		{Range: TierRangeDisplay("0", "200", true, "GB"), Quantity: "200", Rate: "0", Amount: "0.00"},
		{Range: TierRangeDisplay("200", "10000", false, "GB"), Quantity: "9800", Rate: "0.05", Amount: "490.00"},
		{Range: TierRangeDisplay("10000", "150000", false, "GB"), Quantity: "140000", Rate: "0.04", Amount: "5600.00"},
		{Range: TierRangeDisplay("150000", "", false, "GB"), Quantity: "450000", Rate: "0.03", Amount: "13500.00"},
	}
	if len(line.Bands) != len(want) {
		t.Fatalf("bands = %+v", line.Bands)
	}
	for i, w := range want {
		b := line.Bands[i]
		if b.Range != w.Range || b.Quantity != w.Quantity || b.Rate != w.Rate || b.Amount != w.Amount {
			t.Errorf("band %d = %+v, want %+v", i, b, w)
		}
	}
	if line.Bands[0].RateDisplay != "Free" || line.Bands[1].RateDisplay != "$0.05 per GB" ||
		line.Bands[1].AmountDisplay != "$490.00" {
		t.Errorf("band displays = %+v", line.Bands[:2])
	}
	if est.Total != "19590.00" || est.TotalDisplay != "$19,590.00" || est.Discounts != "0.00" {
		t.Errorf("total = %q %q, discounts %q", est.Total, est.TotalDisplay, est.Discounts)
	}
	if !hasEstimateNote(est, NoteAllowance) {
		t.Errorf("notes are missing the allowance note: %q", est.Notes)
	}
}

// "Acme runs three 2-vCPU instances all month, which is 4,380 vCPU hours":
// $175.20 at $0.04 per hour, with the public $0.0504 ($220.75) beside it.
func TestEstimateDocAgreedRateExample(t *testing.T) {
	acme := estUsagePrice("vcpu-acme", "compute.datumapis.com/instance/cpu", "vcpu-hour", estFlat("0.04"))
	public := estUsagePrice("vcpu-v1", "compute.datumapis.com/instance/cpu", "vcpu-hour", estFlat("0.0504"))

	est := estimate(t, EstimateRequest{
		Prices: []EstimatePrice{acme}, Standard: []EstimatePrice{public},
		Usage: []EstimateUsage{use("compute.datumapis.com/instance/cpu", "4380h")},
	})
	line := onlyLine(t, est)
	if line.Amount != "175.20" || est.Total != "175.20" {
		t.Errorf("amount %q, total %q", line.Amount, est.Total)
	}
	if line.Standard == nil || line.Standard.Amount != "220.75" || line.Standard.RateDisplay != "$0.0504 per vCPU per hour" ||
		line.Standard.ServicePricing != "vcpu-v1" {
		t.Errorf("standard = %+v", line.Standard)
	}

	// The same usage at the public price, priced per second.
	perSecond := estUsagePrice("cpu-v2", "compute.datumapis.com/instance/cpu-seconds", "vcpu-second", estFlat("0.000014"))
	est = estimate(t, EstimateRequest{
		Prices: []EstimatePrice{perSecond},
		Usage:  []EstimateUsage{use("compute.datumapis.com/instance/cpu-seconds", "4380h")},
	})
	line = onlyLine(t, est)
	if line.Quantity != "15768000" || line.QuantityDisplay != "15,768,000 vCPU-seconds (4,380 vCPU-hours)" ||
		line.Amount != "220.75" {
		t.Errorf("per second = %+v", line)
	}
	if b := line.Bands[0]; b.RatePerHour != "$0.0504 per vCPU per hour" || b.RateDisplay != "$0.00001400 per vCPU per second" {
		t.Errorf("per-second band = %+v", b)
	}
}

// Quantities and units.

func TestParseQuantity(t *testing.T) {
	tests := []struct {
		name, in, unit, want string
	}{
		{"plain number", "800", "GB", "800"},
		{"decimal", "1.5", "GiB", "1.5"},
		{"leading point", ".5", "GB", "0.5"},
		{"thousands separators", "1,234,567", "request", "1234567"},
		{"thousands separators with decimals", "1,234.5", "GB", "1234.5"},
		{"underscores", "1_000", "request", "1000"},
		{"space before the unit", "800 GB", "GB", "800"},
		{"the unit itself", "800GB", "GB", "800"},
		{"the unit in lower case", "800gb", "GB", "800"},
		{"the unit's plural", "50requests", "request", "50"},
		{"a unit over time", "730 vcpu-hours", "vcpu-hour", "730"},
		{"TB to GB at 1,000", "600TB", "GB", "600000"},
		{"MB to GB at 1,000", "512MB", "GB", "0.512"},
		{"bytes to GB", "1000000000B", "GB", "1"},
		{"bytes to GiB", "1073741824B", "GiB", "1"},
		{"KiB to GiB", "1048576KiB", "GiB", "1"},
		{"TiB to GiB at 1,024", "2TiB", "GiB", "2048"},
		{"GiB to GB", "1GiB", "GB", "1.073741824"},
		{"TB to GiB", "1TB", "GiB", "931.322574615478515625"},
		{"PB to TB", "1PB", "TB", "1000"},
		{"hours of a per-second price", "4380h", "vcpu-second", "15768000"},
		{"thing-hours of a per-second price", "4380 vcpu-hours", "vcpu-second", "15768000"},
		{"days of a per-hour price", "1d", "vcpu-hour", "24"},
		{"minutes of a per-hour price", "90min", "vcpu-hour", "1.5"},
		{"seconds of a per-minute price", "30s", "vcpu-minute", "0.5"},
		{"hours of a per-hour data price", "730h", "gib-hour", "730"},
		{"a price per h", "2d", "h", "48"},
		{"months of a per-month price", "2mo", "seat-month", "2"},
		{"thousands", "2K", "request", "2000"},
		{"thousands, lower case", "2k", "request", "2000"},
		{"billions", "5B", "token", "5000000000"},
		{"trillions", "1T", "token", "1000000000000"},
		{"millions of a per-second price", "1M", "vcpu-second", "1000000"},
		{"a price with no unit", "50M", "", "50000000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseQuantity(tt.in, tt.unit)
			if err != nil {
				t.Fatalf("parseQuantity(%q, %q): %v", tt.in, tt.unit, err)
			}
			if exactDecimal(got) != tt.want {
				t.Errorf("parseQuantity(%q, %q) = %s, want %s", tt.in, tt.unit, exactDecimal(got), tt.want)
			}
		})
	}
}

func TestParseQuantityRefuses(t *testing.T) {
	tests := []struct {
		name, in, unit, says string
	}{
		{"not a number", "many", "GB", "isn't a number"},
		{"empty", "", "GB", "isn't a number"},
		{"negative", "-5", "GB", "isn't a number"},
		{"exponent", "1e3", "GB", "isn't a number"},
		{"two points", "1.2.3", "GB", "isn't a number"},
		{"time for a price per unit", "5h", "GB", "not per unit of time"},
		{"time for a price per request", "5h", "request", "not per unit of time"},
		{"hours for a price per month", "5h", "seat-month", "give months"},
		{"data for a price per GiB-hour", "100GiB", "gib-hour", "GiB-hours"},
		{"a count suffix for data", "5T", "GB", "isn't a unit this price takes"},
		{"millions for data", "5M", "GB", "isn't a unit this price takes"},
		{"an unknown unit", "50 widgets", "request", "K, M, B and T, in capitals, also work"},
		{"another price's unit", "800GB", "request", "isn't a unit this price takes"},
		{"an unknown unit for data", "5 parsecs", "GB", "data units such as GB or TB"},
		{"an unknown unit over time", "5 fortnights", "vcpu-hour", "time units such as h or d"},
		{"an unknown unit for data per month", "5 parsecs", "gb-month", "it's per GB-month"},
		{"time for a price with no unit", "5h", "", "per unit, not per unit of time"},
		{"m for a price per hour", "30m", "vcpu-hour", "minutes, months or millions"},
		{"m for a price per month", "30m", "seat-month", "minutes, months or millions"},
		{"m for a count", "50m", "request", "minutes, months or millions"},
		{"b for a count", "5b", "token", "write B, for bytes or billions"},
		{"b for data", "5b", "GB", "write B, for bytes or billions"},
		{"a decimal comma", "1,5TB", "GB", `write decimals with a dot, e.g. 1.5TB`},
		{"a decimal comma, no unit", "2,5", "GB", `write decimals with a dot, e.g. 2.5`},
		{"commas out of place", "12,34,567", "request", "isn't a number"},
		{"t for a count", "1t", "token", "write T for trillions"},
		{"gigabits", "10Gb", "GB", "reads as bits"},
		{"megabits", "100Mb", "GB", "reads as bits"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseQuantity(tt.in, tt.unit)
			if err == nil || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("parseQuantity(%q, %q) = %v, want an error saying %q", tt.in, tt.unit, err, tt.says)
			}
		})
	}
}

func TestEstimateQuantityDisplay(t *testing.T) {
	tests := []struct{ q, unit, want string }{
		{"600000", "GB", "600 TB"},
		{"10240", "GB", "10,240 GB"},
		{"1000", "MB", "1 GB"},
		{"10240", "GiB", "10 TiB"},
		{"50000000", "request", "50M requests"},
		{"15768000", "vcpu-second", "15,768,000 vCPU-seconds (4,380 vCPU-hours)"},
		{"1800", "vcpu-second", "1,800 vCPU-seconds"},
		{"730", "vcpu-hour", "730 vCPU-hours"},
		{"7200", "second", "7,200 seconds (2 hours)"},
		{"730", "h", "730 hours"},
		{"90", "min", "90 minutes"},
		{"2", "d", "2 days"},
	}
	for _, tt := range tests {
		r, _ := new(big.Rat).SetString(tt.q)
		if got := quantityDisplay(r, tt.unit); got != tt.want {
			t.Errorf("quantityDisplay(%s, %q) = %q, want %q", tt.q, tt.unit, got, tt.want)
		}
	}
}

func TestExactDecimal(t *testing.T) {
	tests := []struct {
		num, den int64
		want     string
	}{
		{800, 1, "800"},
		{1, 2, "0.5"},
		{1, 1024, "0.0009765625"},
		{3, 8, "0.375"},
		{1, 3, "0.333333333333"},
		{100, 3, "33.333333333333"},
	}
	for _, tt := range tests {
		if got := exactDecimal(big.NewRat(tt.num, tt.den)); got != tt.want {
			t.Errorf("exactDecimal(%d/%d) = %q, want %q", tt.num, tt.den, got, tt.want)
		}
	}
}

// Naming the usage.

func TestEstimateNamesUsage(t *testing.T) {
	memory := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"}, estFlat("0.01"))
	egress := docEgress()
	items := map[string]EstimateItem{
		"egress":    {Title: "Egress data", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: egress.Meter},
		"memory-eu": {Title: "Memory (EU)", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/memory", Match: match("region", "eu")},
		"ingress":   {Title: "Ingress data", Kind: billingv1alpha1.PriceListItemKindFree},
		"dns":       {Title: "DNS", Kind: billingv1alpha1.PriceListItemKindAnnounced},
		"support":   {Title: "Support", Kind: billingv1alpha1.PriceListItemKindPriced, Fee: true},
		"tunnels":   {Title: "Tunnels", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/tunnels"},
	}
	prices := []EstimatePrice{egress, memory, estFee("support-v1", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly)}

	t.Run("by meter", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{use(egress.Meter, "300")}})
		if l := onlyLine(t, est); l.ServicePricing != "egress-v1" || l.Amount != "5.00" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by price list item", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{use("egress", "300")}})
		if l := onlyLine(t, est); l.ServicePricing != "egress-v1" || l.Amount != "5.00" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by item title", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{use("egress DATA", "300")}})
		if l := onlyLine(t, est); l.ServicePricing != "egress-v1" || l.Item != "Egress data" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by item, ignoring case", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{use("EGRESS", "300")}})
		if l := onlyLine(t, est); l.ServicePricing != "egress-v1" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by an item for one region", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{use("memory-eu", "100")}})
		if l := onlyLine(t, est); l.Amount != "2.00" || l.For != "region: eu" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by an item for one region, with that region", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Usage: []EstimateUsage{useIn("memory-eu", "100", "region", "eu")}})
		if l := onlyLine(t, est); l.Amount != "2.00" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("by ServicePricing name", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Usage: []EstimateUsage{use("egress-v1", "300")}})
		if l := onlyLine(t, est); l.ServicePricing != "egress-v1" || l.Amount != "5.00" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("a free item, at public prices", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Public: true, Usage: []EstimateUsage{use("ingress", "5TB")}})
		l := onlyLine(t, est)
		if !l.Free || !l.Counted || l.Item != "Ingress data" || l.Amount != "0.00" || l.QuantityDisplay != "5TB" ||
			l.Bands[0].RateDisplay != "Free" || !est.Complete {
			t.Errorf("free line = %+v", l)
		}
	})

	unpriced := []struct {
		name  string
		usage EstimateUsage
		items map[string]EstimateItem
		says  string
	}{
		{"an announced item", use("dns", "10"), items, "lists it as announced, which says nothing about this account's prices"},
		{"a free item, at an account's prices", use("ingress", "10"), items, "lists it as free, which says nothing about this account's prices"},
		{"an item showing a fee", use("support", "1"), items, "fixed fee"},
		{"a fee by its ServicePricing", use("support-v1", "1"), nil, "fixed fee"},
		{"an item the Offer doesn't price", use("tunnels", "10"), items, "no price for this meter"},
		{"an unknown name", use("gpu", "10"), items, "no price for this meter or price list item"},
		{"an item name without the list", use("egress", "10"), nil, "no price for this meter or price list item"},
	}
	for _, tt := range unpriced {
		t.Run(tt.name, func(t *testing.T) {
			est := estimate(t, EstimateRequest{Prices: prices, Items: tt.items, Usage: []EstimateUsage{tt.usage}})
			if len(est.Unpriced) != 1 || !strings.Contains(est.Unpriced[0].Reason, tt.says) ||
				est.Unpriced[0].Item != tt.usage.Item || est.Unpriced[0].Quantity != tt.usage.Quantity {
				t.Errorf("unpriced = %+v, want one saying %q", est.Unpriced, tt.says)
			}
			if est.Complete || len(est.Lines) != 0 {
				t.Errorf("complete %v, lines %+v", est.Complete, est.Lines)
			}
		})
	}

	t.Run("an announced item, at public prices", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: prices, Items: items, Public: true, Usage: []EstimateUsage{use("dns", "10")}})
		if len(est.Unpriced) != 1 || est.Unpriced[0].Reason != "it's announced and isn't billed yet" {
			t.Errorf("unpriced = %+v", est.Unpriced)
		}
	})
	t.Run("a free item with a quantity that can't be read", func(t *testing.T) {
		_, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: prices, Items: items, Public: true,
			Usage: []EstimateUsage{use("ingress", "lots")}})
		var e *EstimateError
		if !errors.As(err, &e) || !strings.Contains(err.Error(), "isn't a number") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a price's name wins over an item of the same name", func(t *testing.T) {
		clash := map[string]EstimateItem{"egress-v1": {Title: "Free egress", Kind: billingv1alpha1.PriceListItemKindFree}}
		est := estimate(t, EstimateRequest{Prices: prices, Items: clash, Public: true, Usage: []EstimateUsage{use("egress-v1", "300")}})
		if l := onlyLine(t, est); l.Free || l.Amount != "5.00" {
			t.Errorf("line = %+v", l)
		}
	})
	t.Run("an item for one region, given another", func(t *testing.T) {
		_, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: prices, Items: items,
			Usage: []EstimateUsage{useIn("memory-eu", "100", "region", "us")}})
		var e *EstimateError
		if !errors.As(err, &e) || e.Item != "memory-eu" || !strings.Contains(err.Error(), "region eu, not us") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no name", func(t *testing.T) {
		_, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: prices, Usage: []EstimateUsage{use(" ", "1")}})
		var e *EstimateError
		if !errors.As(err, &e) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a quantity that can't be read", func(t *testing.T) {
		_, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: prices, Usage: []EstimateUsage{use("egress-v1", "lots")}})
		var e *EstimateError
		if !errors.As(err, &e) || e.Item != "egress-v1" || !strings.Contains(err.Error(), "isn't a number") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestEstimateMeterPricedTwice(t *testing.T) {
	// An Offer published before each meter could be priced once.
	a := estUsagePrice("egress-a", "m/egress", "GB", estFlat("0.05"))
	b := estUsagePrice("egress-b", "m/egress", "GB", estFlat("0.04"))
	for _, name := range []string{"m/egress", "egress-a"} {
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{a, b}, Usage: []EstimateUsage{use(name, "10")}})
		if len(est.Unpriced) != 1 || !strings.Contains(est.Unpriced[0].Reason, "priced more than once (egress-a, egress-b)") {
			t.Errorf("%s: unpriced = %+v", name, est.Unpriced)
		}
	}
}

// Rates.

func TestEstimateRatesByDimension(t *testing.T) {
	withRest := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"},
		EstimateRate{Match: match("region", "us"), Flat: "0.03"},
		estFlat("0.01"))
	regionsOnly := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"})

	tests := []struct {
		name   string
		price  EstimatePrice
		usage  EstimateUsage
		amount string
		forTxt string
		says   string
	}{
		{"the matched rate", withRest, useIn("m/memory", "100", "region", "eu"), "2.00", "region: eu", ""},
		{"another matched rate", withRest, useIn("m/memory", "100", "region", "us"), "3.00", "region: us", ""},
		{"everything else, without dimensions", withRest, use("m/memory", "100"), "1.00", "Everything else", ""},
		{"everything else, for another value", withRest, useIn("m/memory", "100", "region", "asia"), "1.00", "Everything else", ""},
		{"everything else, for another dimension", withRest, useIn("m/memory", "100", "zone", "a"), "1.00", "Everything else", ""},
		{"no rate for the rest, without dimensions", regionsOnly, use("m/memory", "100"), "", "", "its rate depends on region, so say which region"},
		{"no rate for the rest, for another value", regionsOnly, useIn("m/memory", "100", "region", "asia"), "", "", "no rate for region asia"},
		{"a price with no rates", estUsagePrice("memory-v1", "m/memory", "gib-hour"), use("m/memory", "100"), "", "", "has no rates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			est := estimate(t, EstimateRequest{Prices: []EstimatePrice{tt.price}, Usage: []EstimateUsage{tt.usage}})
			if tt.says != "" {
				if len(est.Unpriced) != 1 || !strings.Contains(est.Unpriced[0].Reason, tt.says) {
					t.Errorf("unpriced = %+v, want %q", est.Unpriced, tt.says)
				}
				return
			}
			l := onlyLine(t, est)
			if l.Amount != tt.amount || l.For != tt.forTxt {
				t.Errorf("line = %s %q, want %s %q", l.Amount, l.For, tt.amount, tt.forTxt)
			}
		})
	}

	// A price with one rate says nothing about which usage it prices.
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{docEgress()}, Usage: []EstimateUsage{use("egress-v1", "1")}})
	if l := onlyLine(t, est); l.For != "" {
		t.Errorf("for = %q", l.For)
	}
}

// Tiers.

func TestEstimateTierBoundaries(t *testing.T) {
	price := docEgress()
	tests := []struct {
		qty    string
		amount string
		bands  int
	}{
		{"0", "0.00", 1},         // zero usage still shows the first band
		{"150", "0.00", 1},       // inside the allowance
		{"200", "0.00", 1},       // exactly the allowance
		{"201", "0.05", 2},       // one GB past it
		{"10000", "490.00", 2},   // exactly the end of the second band
		{"10001", "490.04", 3},   // one GB into the third
		{"150000", "6090.00", 3}, // exactly the end of the third
		{"150001", "6090.03", 4}, // one GB into the last, which has no end
	}
	for _, tt := range tests {
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Usage: []EstimateUsage{use("egress-v1", tt.qty)}})
		l := onlyLine(t, est)
		if l.Amount != tt.amount || len(l.Bands) != tt.bands {
			t.Errorf("%s GB = %s in %d bands, want %s in %d: %+v", tt.qty, l.Amount, len(l.Bands), tt.amount, tt.bands, l.Bands)
		}
	}
}

func TestEstimateSingleUnboundedTier(t *testing.T) {
	price := estUsagePrice("p", "m", "GB", estTiers("", "0.02"))
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Usage: []EstimateUsage{use("m", "50")}})
	l := onlyLine(t, est)
	if l.Amount != "1.00" || len(l.Bands) != 1 || l.Bands[0].Range != "All usage" {
		t.Errorf("line = %+v", l)
	}
}

func TestEstimateBadPrices(t *testing.T) {
	tests := map[string]EstimatePrice{
		"a tier ending before it starts": estUsagePrice("p", "m", "GB", estTiers("100", "0", "50", "0.05", "", "0.01")),
		"a rate that isn't a decimal":    estUsagePrice("p", "m", "GB", estFlat("cheap")),
		"a tier bound that isn't one":    estUsagePrice("p", "m", "GB", estTiers("lots", "0", "", "0.05")),
		"a negative rate":                estUsagePrice("p", "m", "GB", estFlat("-0.05")),
		"a tier rate that isn't one":     estUsagePrice("p", "m", "GB", estTiers("100", "0", "", "a lot")),
	}
	for name, price := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: []EstimatePrice{price},
				Usage: []EstimateUsage{use("m", "500")}}); err == nil {
				t.Error("want an error")
			}
		})
	}
}

// Rounding and discounts, the way an invoice line takes them.

func TestEstimateRoundsEachTier(t *testing.T) {
	// 3 × $0.335 = $1.005, half away from zero: $1.01.
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{estUsagePrice("p", "m", "item", estFlat("0.335"))},
		Usage: []EstimateUsage{use("m", "3")}})
	if l := onlyLine(t, est); l.Amount != "1.01" {
		t.Errorf("amount = %s, want 1.01", l.Amount)
	}

	// Each tier is rounded on its own: two half cents are two cents.
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{estUsagePrice("p", "m", "item", estTiers("1", "0.005", "", "0.005"))},
		Usage: []EstimateUsage{use("m", "2")}})
	l := onlyLine(t, est)
	if l.Amount != "0.02" || l.Bands[0].Amount != "0.01" || l.Bands[1].Amount != "0.01" {
		t.Errorf("line = %+v", l)
	}

	// Below half a cent rounds down.
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{estUsagePrice("p", "m", "item", estFlat("0.004"))},
		Usage: []EstimateUsage{use("m", "1")}})
	if l := onlyLine(t, est); l.Amount != "0.00" {
		t.Errorf("amount = %s, want 0.00", l.Amount)
	}
}

func TestEstimateDiscounts(t *testing.T) {
	tests := []struct {
		name                    string
		rate                    EstimateRate
		qty                     string
		percent                 int32
		amount, discount, after string
	}{
		// The discount is its percentage of the tier's rounded amount, rounded:
		// 10% of $0.05 is half a cent, so a cent.
		{"rounded per tier", estFlat("0.05"), "1", 10, "0.05", "0.01", "0.04"},
		// Two tiers, each with half a cent of discount: two cents.
		{"summed over tiers", estTiers("1", "0.05", "", "0.05"), "2", 10, "0.10", "0.02", "0.08"},
		{"20% off", estTiers("200", "0", "", "0.05"), "800", 20, "30.00", "6.00", "24.00"},
		{"all of it", estFlat("1"), "3", 100, "3.00", "3.00", "0.00"},
		{"none", estFlat("1"), "3", 0, "3.00", "", "3.00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			price := estUsagePrice("p", "m", "GB", tt.rate)
			price.DiscountPercentage = tt.percent
			est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Usage: []EstimateUsage{use("m", tt.qty)}})
			l := onlyLine(t, est)
			if l.Amount != tt.amount || l.Discount != tt.discount || l.AfterDiscount != tt.after {
				t.Errorf("line = %s - %s = %s, want %s - %s = %s", l.Amount, l.Discount, l.AfterDiscount,
					tt.amount, tt.discount, tt.after)
			}
			if tt.percent > 0 && l.DiscountPercent != tt.percent {
				t.Errorf("discount percent = %d", l.DiscountPercent)
			}
			if tt.discount != "" && est.Discounts != tt.discount {
				t.Errorf("estimate discounts = %s", est.Discounts)
			}
		})
	}
}

// Usage of one rate is priced together.

func TestEstimateAddsUpUsageOfOneRate(t *testing.T) {
	price := estUsagePrice("egress-v1", "m/egress", "GB", estTiers("200", "0", "", "0.05"))
	items := map[string]EstimateItem{"egress": {Title: "Egress", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/egress"}}

	// Two workloads of 800 GB share one 200 GB allowance: 1,400 × $0.05.
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Items: items, Usage: []EstimateUsage{
		use("m/egress", "800"), use("egress", "0.8TB"),
	}})
	l := onlyLine(t, est)
	if l.Amount != "70.00" || l.Entries != 2 || l.Quantity != "1600" {
		t.Errorf("line = %+v", l)
	}

	// Different rates of one price are different lines.
	regional := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"}, estFlat("0.01"))
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{regional}, Usage: []EstimateUsage{
		useIn("m/memory", "100", "region", "eu"), useIn("m/memory", "100", "region", "us"), useIn("m/memory", "50", "region", "asia"),
	}})
	if len(est.Lines) != 2 || est.Lines[0].For != "region: eu" || est.Lines[0].Amount != "2.00" ||
		est.Lines[1].For != "Everything else" || est.Lines[1].Amount != "1.50" || est.Lines[1].Entries != 2 {
		t.Errorf("lines = %+v", est.Lines)
	}
}

// Currencies.

func TestEstimateKeepsToOneCurrency(t *testing.T) {
	euro := estUsagePrice("egress-eur", "m/egress", "GB", estFlat("0.05"))
	euro.Currency = "EUR"
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{euro}, Usage: []EstimateUsage{use("m/egress", "10")}})
	if len(est.Unpriced) != 1 || !strings.Contains(est.Unpriced[0].Reason, "priced in EUR") || est.Subtotal != "0.00" {
		t.Errorf("estimate = %+v", est)
	}

	// The currency matches whatever its case.
	lower := estUsagePrice("egress", "m/egress", "GB", estFlat("0.05"))
	lower.Currency = "usd"
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{lower}, Usage: []EstimateUsage{use("m/egress", "10")}})
	if l := onlyLine(t, est); l.Amount != "0.50" {
		t.Errorf("line = %+v", l)
	}
}

func TestEstimateCurrency(t *testing.T) {
	p := func(c string) EstimatePrice { return EstimatePrice{Currency: c} }
	tests := []struct {
		prices []EstimatePrice
		want   string
	}{
		{nil, ""},
		{[]EstimatePrice{p("USD"), p("usd"), p("EUR")}, "USD"},
		{[]EstimatePrice{p("USD"), p("EUR")}, "EUR"}, // a tie goes to the first alphabetically
		{[]EstimatePrice{p(""), p("GBP")}, "GBP"},
	}
	for _, tt := range tests {
		if got := EstimateCurrency(tt.prices); got != tt.want {
			t.Errorf("EstimateCurrency = %q, want %q", got, tt.want)
		}
	}
}

// Fees.

func TestEstimateLeavesFeesOutUnlessAsked(t *testing.T) {
	prices := []EstimatePrice{
		docEgress(),
		estFee("support", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly),
	}
	est := estimate(t, EstimateRequest{Prices: prices, Usage: []EstimateUsage{use("egress-v1", "300")}})
	if len(est.Lines) != 1 || est.Total != "5.00" || !hasEstimateNote(est, NoteFeesLeftOut) || hasEstimateNote(est, NoteFeeShare) {
		t.Errorf("estimate = %+v", est)
	}

	// No fees to leave out, no note.
	est = estimate(t, EstimateRequest{Prices: prices[:1], Usage: []EstimateUsage{use("egress-v1", "300")}})
	if hasEstimateNote(est, NoteFeesLeftOut) {
		t.Errorf("notes = %q", est.Notes)
	}
}

func TestEstimateFees(t *testing.T) {
	tests := []struct {
		name     string
		fee      EstimatePrice
		discount int32
		amount   string
		after    string
		counted  bool
		note     string
	}{
		{"monthly", estFee("support", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly), 0, "500.00", "500.00", true, ""},
		{"monthly, two of them", estFee("server", billingv1alpha1.ChargeTypeRecurring, "1200", 2, billingv1alpha1.ChargeIntervalMonthly), 0, "2400.00", "2400.00", true, ""},
		{"no quantity is one", estFee("support", billingv1alpha1.ChargeTypeRecurring, "500", 0, billingv1alpha1.ChargeIntervalMonthly), 0, "500.00", "500.00", true, ""},
		{"no interval is monthly", estFee("support", billingv1alpha1.ChargeTypeRecurring, "500", 1, ""), 0, "500.00", "500.00", true, ""},
		{"quarterly, a third", estFee("q", billingv1alpha1.ChargeTypeRecurring, "100", 1, billingv1alpha1.ChargeIntervalQuarterly), 0, "33.33", "33.33", true, "each quarter"},
		{"annual, a twelfth", estFee("a", billingv1alpha1.ChargeTypeRecurring, "1000", 1, billingv1alpha1.ChargeIntervalAnnual), 0, "83.33", "83.33", true, "each year"},
		{"a share rounded up", estFee("q", billingv1alpha1.ChargeTypeRecurring, "0.05", 1, billingv1alpha1.ChargeIntervalQuarterly), 0, "0.02", "0.02", true, "each quarter"},
		{"discounted", estFee("q", billingv1alpha1.ChargeTypeRecurring, "100", 1, billingv1alpha1.ChargeIntervalQuarterly), 10, "33.33", "30.00", true, ""},
		{"one-time, listed and not counted", estFee("setup", billingv1alpha1.ChargeTypeOneTime, "5000", 1, ""), 0, "5000.00", "5000.00", false, "Charged once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fee := tt.fee
			fee.DiscountPercentage = tt.discount
			est := estimate(t, EstimateRequest{Prices: []EstimatePrice{fee}, IncludeFees: true})
			l := onlyLine(t, est)
			if l.Kind != "fee" || l.Amount != tt.amount || l.AfterDiscount != tt.after || l.Counted != tt.counted {
				t.Errorf("line = %+v", l)
			}
			if tt.note != "" && !strings.Contains(l.Note, tt.note) {
				t.Errorf("note = %q, want %q", l.Note, tt.note)
			}
			wantTotal := tt.after
			if !tt.counted {
				wantTotal = "0.00"
			}
			if est.Total != wantTotal || !hasEstimateNote(est, NoteFeeShare) {
				t.Errorf("total = %s, want %s; notes %q", est.Total, wantTotal, est.Notes)
			}
		})
	}
}

func TestEstimateFeesThatCantBeCounted(t *testing.T) {
	euro := estFee("support-eur", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly)
	euro.Currency = "EUR"
	unreadable := estFee("broken", billingv1alpha1.ChargeTypeRecurring, "five hundred", 1, billingv1alpha1.ChargeIntervalMonthly)
	empty := estFee("empty", billingv1alpha1.ChargeTypeRecurring, "", 1, billingv1alpha1.ChargeIntervalMonthly)

	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{euro, unreadable, empty}, IncludeFees: true})
	if len(est.Lines) != 0 || len(est.Unpriced) != 3 || est.Complete {
		t.Fatalf("estimate = %+v", est)
	}
	for i, says := range []string{"in EUR", "can't be read", "can't be read"} {
		if !strings.Contains(est.Unpriced[i].Reason, says) {
			t.Errorf("unpriced %d = %+v, want %q", i, est.Unpriced[i], says)
		}
	}
}

// Standard prices.

func TestEstimateStandardPrice(t *testing.T) {
	account := estUsagePrice("egress-acme", "m/egress", "GB", estTiers("200", "0", "", "0.05"))
	cases := []struct {
		name     string
		standard []EstimatePrice
		usage    EstimateUsage
		want     *EstimateStandard
	}{
		{"a cheaper public price", []EstimatePrice{estUsagePrice("egress-v2", "m/egress", "GB", estTiers("200", "0", "", "0.04"))},
			use("m/egress", "800"), &EstimateStandard{ServicePricing: "egress-v2", RateDisplay: "From $0.04 per GB", Amount: "24.00"}},
		{"a flat public price", []EstimatePrice{estUsagePrice("egress-v2", "m/egress", "GB", estFlat("0.06"))},
			use("m/egress", "800"), &EstimateStandard{ServicePricing: "egress-v2", RateDisplay: "$0.06 per GB", Amount: "48.00"}},
		{"a free public price", []EstimatePrice{estUsagePrice("egress-v2", "m/egress", "GB", estTiers("", "0"))},
			use("m/egress", "800"), &EstimateStandard{ServicePricing: "egress-v2", RateDisplay: "Free", Amount: "0.00"}},
		{"the same price", []EstimatePrice{estUsagePrice("egress-v1", "m/egress", "GB", estTiers("200", "0", "", "0.05"))},
			use("m/egress", "800"), nil},
		{"the same price with other bounds", []EstimatePrice{estUsagePrice("egress-v1", "m/egress", "GB", estTiers("100", "0", "", "0.05"))},
			use("m/egress", "800"), &EstimateStandard{ServicePricing: "egress-v1", RateDisplay: "From $0.05 per GB", Amount: "35.00"}},
		{"no public price for the meter", []EstimatePrice{estUsagePrice("other", "m/other", "GB", estFlat("1"))},
			use("m/egress", "800"), nil},
		{"a public price in another unit", []EstimatePrice{estUsagePrice("egress-v2", "m/egress", "GiB", estFlat("0.04"))},
			use("m/egress", "800"), nil},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			est := estimate(t, EstimateRequest{Prices: []EstimatePrice{account}, Standard: tt.standard, Usage: []EstimateUsage{tt.usage}})
			got := onlyLine(t, est).Standard
			if tt.want == nil {
				if got != nil {
					t.Errorf("standard = %+v, want none", got)
				}
				return
			}
			if got == nil || got.ServicePricing != tt.want.ServicePricing || got.RateDisplay != tt.want.RateDisplay || got.Amount != tt.want.Amount {
				t.Errorf("standard = %+v, want %+v", got, tt.want)
			}
		})
	}

	t.Run("a public price in another currency", func(t *testing.T) {
		pub := estUsagePrice("egress-v2", "m/egress", "GB", estFlat("0.04"))
		pub.Currency = "EUR"
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{account}, Standard: []EstimatePrice{pub}, Usage: []EstimateUsage{use("m/egress", "800")}})
		if s := onlyLine(t, est).Standard; s != nil {
			t.Errorf("standard = %+v", s)
		}
	})
	t.Run("usage the public price splits by region", func(t *testing.T) {
		pub := estUsagePrice("egress-v2", "m/egress", "GB",
			EstimateRate{Match: match("region", "eu"), Flat: "0.03"}, estFlat("0.04"))
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{account}, Standard: []EstimatePrice{pub}, Usage: []EstimateUsage{
			useIn("m/egress", "400", "region", "eu"), useIn("m/egress", "400", "region", "us"),
		}})
		if s := onlyLine(t, est).Standard; s != nil {
			t.Errorf("standard = %+v, want none: the line's usage has two public rates", s)
		}
	})
	t.Run("a public price that can't be worked out", func(t *testing.T) {
		pub := estUsagePrice("egress-v2", "m/egress", "GB", estFlat("cheap"))
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{account}, Standard: []EstimatePrice{pub}, Usage: []EstimateUsage{use("m/egress", "800")}})
		if s := onlyLine(t, est).Standard; s != nil {
			t.Errorf("standard = %+v", s)
		}
	})
	t.Run("no standard prices given", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{account}, Usage: []EstimateUsage{use("m/egress", "800")}})
		if s := onlyLine(t, est).Standard; s != nil {
			t.Errorf("standard = %+v", s)
		}
	})
}

// "Contact us" notes.

func TestEstimateContactUs(t *testing.T) {
	price := docEgress()
	note := "Above 500 TB a month: contact us for volume pricing."
	items := map[string]EstimateItem{"egress": {
		Title: "Egress data", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: price.Meter,
		ContactUsAbove: "512000", ContactUsNote: note,
	}}
	tests := []struct {
		name      string
		qty       string
		contactUs bool
		want      bool
	}{
		{"above the threshold", "600TB", true, true},
		{"at the threshold", "500TB", true, false},
		{"below it", "100TB", true, false},
		{"not asked for", "600TB", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Items: items, Public: tt.contactUs,
				Usage: []EstimateUsage{use("egress", tt.qty)}})
			l := onlyLine(t, est)
			if got := l.ContactUsNote == note && hasEstimateNote(est, note); got != tt.want {
				t.Errorf("note on line %q, in notes %v; want %v", l.ContactUsNote, hasEstimateNote(est, note), tt.want)
			}
		})
	}

	// An item for one region applies only to that rate.
	regional := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"}, estFlat("0.01"))
	items = map[string]EstimateItem{
		"memory-eu": {Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/memory",
			Match: match("region", "eu"), ContactUsAbove: "100", ContactUsNote: "Contact us about EU memory."},
		"egress": {Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/egress",
			ContactUsAbove: "1", ContactUsNote: "Contact us about egress."},
	}
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{regional}, Items: items, Public: true, Usage: []EstimateUsage{
		useIn("m/memory", "500", "region", "eu"), useIn("m/memory", "500", "region", "us"),
	}})
	if est.Lines[0].ContactUsNote != "Contact us about EU memory." || est.Lines[1].ContactUsNote != "" {
		t.Errorf("lines = %+v", est.Lines)
	}
}

// Everything at once.

func TestEstimateMixed(t *testing.T) {
	prices := []EstimatePrice{
		docEgress(),
		estUsagePrice("requests-v1", "m/requests", "request", estFlat("0.000002")),
		estFee("support", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly),
		estFee("setup", billingv1alpha1.ChargeTypeOneTime, "1000", 1, ""),
	}
	est := estimate(t, EstimateRequest{Prices: prices, IncludeFees: true, Usage: []EstimateUsage{
		use("egress-v1", "800"), use("m/requests", "50M"), use("gpu", "10"),
	}})
	// 600 GB × $0.05 = $30.00, 50M × $0.000002 = $100.00, $500 support;
	// the one-time fee isn't counted, and the GPU usage has no price.
	if est.Subtotal != "630.00" || est.Complete || est.Total != "" || len(est.Unpriced) != 1 {
		t.Errorf("estimate = %+v", est)
	}
	if len(est.Lines) != 4 || est.Lines[0].Kind != "usage" || est.Lines[2].Kind != "fee" || est.Lines[3].Counted {
		t.Errorf("lines = %+v", est.Lines)
	}
}

func TestEstimateNothingAskedFor(t *testing.T) {
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{docEgress()}})
	if !est.Complete || len(est.Lines) != 0 || est.Total != "0.00" {
		t.Errorf("estimate = %+v", est)
	}
}

// Converting prices.

func TestEstimatePricesFromAccount(t *testing.T) {
	got := EstimatePricesFromAccount([]billingv1alpha1.BillingAccountPrice{
		{Name: "egress-v1", DisplayName: "ALB Egress", ServiceRef: "networking.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeUsage,
			Currency: "USD", Metric: "m/egress", PricingUnit: "GB", DiscountPercentage: 20,
			Rates: []billingv1alpha1.PricingRate{
				{Match: match("region", "eu"), Flat: "0.03"},
				{Tiered: []billingv1alpha1.PricingTierBand{{UpTo: "200", Rate: "0"}, {Rate: "0.05"}}},
			}},
		{Name: "server-v1", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "1200.00",
			Quantity: 2, Interval: billingv1alpha1.ChargeIntervalMonthly},
	})
	want := []EstimatePrice{
		{ServicePricing: "egress-v1", Name: "ALB Egress", Service: serviceLabel("networking.datumapis.com"), Meter: "m/egress",
			ChargeType: billingv1alpha1.ChargeTypeUsage, Currency: "USD", PricingUnit: "GB", DiscountPercentage: 20,
			Rates: []EstimateRate{{Match: match("region", "eu"), Flat: "0.03"}, estTiers("200", "0", "", "0.05")}},
		{ServicePricing: "server-v1", Name: "server-v1", Service: serviceLabel(""), ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Currency: "USD", Amount: "1200.00", Quantity: 2, Interval: billingv1alpha1.ChargeIntervalMonthly, Rates: []EstimateRate{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestEstimatePricesFromPublic(t *testing.T) {
	if got := EstimatePricesFromPublic(nil); len(got.Prices) != 0 || len(got.Items) != 0 || got.StaleNote != "" {
		t.Errorf("nil list = %+v", got)
	}

	eu := match("region", "eu")
	us := match("region", "us")
	memory := func(rates ...billingv1alpha1.PriceListRate) *billingv1alpha1.PriceListPrice {
		return &billingv1alpha1.PriceListPrice{ServicePricing: "memory-v1", DisplayName: "Memory", ChargeType: billingv1alpha1.ChargeTypeUsage,
			Currency: "USD", Metric: "m/memory", PricingUnit: "gib-hour", Rates: rates}
	}
	egress := billingv1alpha1.PriceListPrice{ServicePricing: "egress-v1", ChargeType: billingv1alpha1.ChargeTypeUsage, Currency: "USD",
		Metric: "m/egress", PricingUnit: "GB", Rates: []billingv1alpha1.PriceListRate{{Tiers: []billingv1alpha1.PriceListTier{
			{From: "0", UpTo: "200", Rate: "0"}, {From: "200", Rate: "0.05"},
		}}}}
	support := billingv1alpha1.PriceListPrice{ServicePricing: "support", ChargeType: billingv1alpha1.ChargeTypeRecurring,
		Currency: "USD", Amount: "500", Quantity: 1, Interval: billingv1alpha1.ChargeIntervalMonthly}
	tokens := billingv1alpha1.PriceListPrice{ServicePricing: "tokens-v1", ChargeType: billingv1alpha1.ChargeTypeUsage,
		Currency: "USD", Metric: "m/tokens", PricingUnit: "token", Rates: []billingv1alpha1.PriceListRate{{Flat: "0.000005"}}}

	pl := &billingv1alpha1.PriceList{}
	pl.Status.Sections = []billingv1alpha1.PriceListSectionStatus{{Items: []billingv1alpha1.PriceListItemStatus{
		{Name: "egress", Title: "Egress data", Kind: billingv1alpha1.PriceListItemKindPriced, Price: &egress,
			ContactUsAbove: "512000", ContactUsNote: "Contact us."},
		// One price shown as an item per region.
		{Name: "memory-eu", Title: "Memory (EU)", Kind: billingv1alpha1.PriceListItemKindPriced,
			Price: memory(billingv1alpha1.PriceListRate{Match: eu, Flat: "0.02"})},
		{Name: "memory-us", Title: "Memory (US)", Kind: billingv1alpha1.PriceListItemKindPriced,
			Price: memory(billingv1alpha1.PriceListRate{Match: us, Flat: "0.03"})},
		{Name: "support", Title: "Support", Kind: billingv1alpha1.PriceListItemKindPriced, Price: &support},
		{Name: "ingress", Title: "Ingress", Kind: billingv1alpha1.PriceListItemKindFree},
		{Name: "dns", Title: "DNS", Kind: billingv1alpha1.PriceListItemKindAnnounced},
	}}}
	// A hidden price, and egress again, which isn't added twice.
	pl.Status.HiddenPrices = []billingv1alpha1.PriceListPrice{tokens, egress}
	pl.Status.UnlistedPrices = []billingv1alpha1.PriceListUnlistedPrice{
		{Metric: "m/ipv4", ServicePricing: "ipv4-v1"}, {ServicePricing: "setup-v1"},
	}

	got := EstimatePricesFromPublic(pl)
	t.Run("prices", func(t *testing.T) {
		var names []string
		for _, p := range got.Prices {
			names = append(names, p.ServicePricing)
		}
		if strings.Join(names, ",") != "egress-v1,memory-v1,support,tokens-v1" {
			t.Fatalf("prices = %v", names)
		}
		mem := got.Prices[1]
		if len(mem.Rates) != 2 || *mem.Rates[0].Match != *eu || *mem.Rates[1].Match != *us {
			t.Errorf("memory's rates aren't merged: %+v", mem.Rates)
		}
		if len(got.Prices[0].Rates) != 1 {
			t.Errorf("egress shown twice has %d rates", len(got.Prices[0].Rates))
		}
	})
	t.Run("items", func(t *testing.T) {
		want := map[string]EstimateItem{
			"egress":    {Title: "Egress data", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/egress", ContactUsAbove: "512000", ContactUsNote: "Contact us."},
			"memory-eu": {Title: "Memory (EU)", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/memory", Match: eu},
			"memory-us": {Title: "Memory (US)", Kind: billingv1alpha1.PriceListItemKindPriced, Meter: "m/memory", Match: us},
			"support":   {Title: "Support", Kind: billingv1alpha1.PriceListItemKindPriced, Fee: true},
			"ingress":   {Title: "Ingress", Kind: billingv1alpha1.PriceListItemKindFree},
			"dns":       {Title: "DNS", Kind: billingv1alpha1.PriceListItemKindAnnounced},
		}
		if !reflect.DeepEqual(got.Items, want) {
			t.Errorf("items:\n got %+v\nwant %+v", got.Items, want)
		}
	})
	t.Run("unlisted", func(t *testing.T) {
		want := map[string]bool{"m/ipv4": true, "ipv4-v1": true, "setup-v1": true}
		if !reflect.DeepEqual(got.Unlisted, want) {
			t.Errorf("unlisted = %v", got.Unlisted)
		}
	})
	t.Run("estimating with them", func(t *testing.T) {
		est := estimate(t, EstimateRequest{Prices: got.Prices, Items: got.Items, Unlisted: got.Unlisted, Public: true,
			Usage: []EstimateUsage{
				useIn("m/memory", "100", "region", "eu"), useIn("m/memory", "100", "region", "us"), // both shown
				use("m/tokens", "1M"),                       // hidden, so published
				use("m/ipv4", "730"), use("ipv4-v1", "730"), // billed, rate not published
				useIn("m/memory", "100", "region", "asia"), // no item shows asia, nor the rest
			}})
		// eu $2.00 + us $3.00 + tokens $5.00.
		if est.Subtotal != "10.00" || len(est.Lines) != 3 || len(est.Unpriced) != 3 {
			t.Fatalf("estimate = %+v", est)
		}
		for _, u := range est.Unpriced[:2] {
			if u.Reason != "it's billed, but the public price list doesn't publish its rate yet" {
				t.Errorf("unlisted %s: %q", u.Item, u.Reason)
			}
		}
		if r := est.Unpriced[2].Reason; r != "on the public price list, it has no rate for region asia, and no rate for everything else" {
			t.Errorf("asia: %q", r)
		}
	})
	t.Run("a list that can't read the default Offer", func(t *testing.T) {
		stale := pl.DeepCopy()
		stale.Status.OfferRef = &billingv1alpha1.OfferReference{Name: "payg-v6"}
		stale.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse, Reason: "OfferNotFound"}}
		want := "The public price list can't read the default Offer right now, so its prices are the last ones it had, from Offer payg-v6."
		if got := EstimatePricesFromPublic(stale).StaleNote; got != want {
			t.Errorf("stale note = %q", got)
		}
		stale.Status.OfferRef = nil
		if got := EstimatePricesFromPublic(stale).StaleNote; !strings.HasSuffix(got, "the last ones it had.") {
			t.Errorf("stale note without an Offer = %q", got)
		}
		stale.Status.Conditions[0].Status = metav1.ConditionTrue
		if got := EstimatePricesFromPublic(stale).StaleNote; got != "" {
			t.Errorf("ready list has a stale note %q", got)
		}
	})
}

func TestEstimateMoney(t *testing.T) {
	tests := []struct {
		cents    int64
		currency string
		exact    string
		display  string
	}{
		{0, "USD", "0.00", "$0.00"},
		{5, "USD", "0.05", "$0.05"},
		{2006040, "USD", "20060.40", "$20,060.40"},
		{123456789, "usd", "1234567.89", "$1,234,567.89"},
		{-600, "USD", "-6.00", "-$6.00"},
		{100000, "CHF", "1000.00", "1,000.00 CHF"},
		{100000, "chf", "1000.00", "1,000.00 CHF"},
	}
	for _, tt := range tests {
		exact, display := estimateMoney(big.NewInt(tt.cents), tt.currency)
		if exact != tt.exact || display != tt.display {
			t.Errorf("estimateMoney(%d, %s) = %q %q, want %q %q", tt.cents, tt.currency, exact, display, tt.exact, tt.display)
		}
	}
}

func TestGroupThousands(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0", "999": "999", "1000": "1,000", "20060": "20,060", "123456": "123,456", "1234567": "1,234,567",
	} {
		if got := groupThousands(in); got != want {
			t.Errorf("groupThousands(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMinorUnits(t *testing.T) {
	tests := []struct {
		amount   string
		currency string
		minor    int64
		exact    string
		display  string
	}{
		{"1.005", "USD", 101, "1.01", "$1.01"},
		{"1200.5", "JPY", 1201, "1201", "1,201 JPY"},
		{"1.0005", "KWD", 1001, "1.001", "1.001 KWD"},
		{"0.5", "CLF", 5000, "0.5000", "0.5000 CLF"},
		{"2", "usd", 200, "2.00", "$2.00"},
	}
	for _, tt := range tests {
		r, _ := new(big.Rat).SetString(tt.amount)
		minor := toMinor(r, tt.currency)
		exact, display := estimateMoney(minor, tt.currency)
		if minor.Int64() != tt.minor || exact != tt.exact || display != tt.display {
			t.Errorf("%s %s = %d %q %q, want %d %q %q", tt.amount, tt.currency, minor, exact, display,
				tt.minor, tt.exact, tt.display)
		}
	}
	if got := parseMinor("not money", "USD"); got.Sign() != 0 {
		t.Errorf("parseMinor of garbage = %d", got)
	}
}

func TestDivHalfAway(t *testing.T) {
	tests := []struct{ num, den, want int64 }{
		{5, 10, 1}, {4, 10, 0}, {15, 10, 2}, {-5, 10, -1}, {-4, 10, 0}, {0, 7, 0}, {7, 7, 1},
	}
	for _, tt := range tests {
		if got := divHalfAway(big.NewInt(tt.num), big.NewInt(tt.den)); got.Int64() != tt.want {
			t.Errorf("divHalfAway(%d, %d) = %d, want %d", tt.num, tt.den, got, tt.want)
		}
	}
}

func TestEstimateErrorUnwraps(t *testing.T) {
	inner := errors.New("quantity \"x\" isn't a number")
	err := error(&EstimateError{Item: "egress", Err: inner})
	if !errors.Is(err, inner) || err.Error() != `usage "egress": quantity "x" isn't a number` {
		t.Errorf("err = %v", err)
	}
}

// A last tier with an end prices nothing past it, so that usage is listed,
// not dropped.
func TestEstimateUsagePastTheLastTier(t *testing.T) {
	capped := estUsagePrice("egress-v1", "m/egress", "GB", estTiers("200", "0", "1000", "0.05"))
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{capped}, Usage: []EstimateUsage{
		use("m/egress", "900"), use("egress-v1", "300"),
	}})
	if est.Complete || len(est.Lines) != 0 || len(est.Unpriced) != 1 {
		t.Fatalf("estimate = %+v", est)
	}
	u := est.Unpriced[0]
	if u.Item != "m/egress, egress-v1" || u.Meter != "m/egress" || u.Quantity != "1,200 GB" ||
		u.Reason != "its last tier ends at "+QuantityDisplay("1000", "GB")+", and 200 GB is past it" {
		t.Errorf("unpriced = %+v", u)
	}

	// Within the last tier, it's priced.
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{capped}, Usage: []EstimateUsage{use("m/egress", "1000")}})
	if l := onlyLine(t, est); l.Amount != "40.00" {
		t.Errorf("line = %+v", l)
	}
}

// A dimension value that no rate is for falls back to the rate for
// everything else, and says so, so a typo can't change the price unseen.
func TestEstimateSaysWhenADimensionValueHasNoRate(t *testing.T) {
	price := estUsagePrice("memory-v1", "m/memory", "gib-hour",
		EstimateRate{Match: match("region", "eu"), Flat: "0.02"}, estFlat("0.01"))
	est := estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Usage: []EstimateUsage{
		useIn("m/memory", "100", "region", "europe"), useIn("m/memory", "100", "region", "asia"), use("m/memory", "100"),
	}})
	l := onlyLine(t, est)
	if l.For != "Everything else" || l.Note != "No rate is for region europe, so the rate for everything else applies. "+
		"No rate is for region asia, so the rate for everything else applies." {
		t.Errorf("line = %+v", l)
	}

	// A matched value, or another dimension, says nothing.
	est = estimate(t, EstimateRequest{Prices: []EstimatePrice{price}, Usage: []EstimateUsage{
		useIn("m/memory", "100", "region", "eu"), useIn("m/memory", "100", "zone", "a"),
	}})
	for _, l := range est.Lines {
		if l.Note != "" {
			t.Errorf("line %q note = %q", l.For, l.Note)
		}
	}
}

// A fee named as usage is counted once, as a fee, when fees are asked for.
func TestEstimateFeeNamedAsUsage(t *testing.T) {
	support := estFee("support-v1", billingv1alpha1.ChargeTypeRecurring, "500", 1, billingv1alpha1.ChargeIntervalMonthly)
	items := map[string]EstimateItem{"support": {Title: "Support", Kind: billingv1alpha1.PriceListItemKindPriced, Fee: true}}
	for _, name := range []string{"support-v1", "support"} {
		est := estimate(t, EstimateRequest{Prices: []EstimatePrice{support}, Items: items, IncludeFees: true,
			Usage: []EstimateUsage{use(name, "1")}})
		if !est.Complete || len(est.Lines) != 1 || est.Total != "500.00" ||
			!hasEstimateNote(est, name+" is a fixed fee, so it's counted once, on its own line, not as usage.") {
			t.Errorf("%s: estimate = %+v", name, est)
		}
	}
}

// An estimate in a currency without cents, or with three decimals.
func TestEstimateCurrencyPrecision(t *testing.T) {
	yen := estUsagePrice("egress-jp", "m/egress", "GB", estFlat("7.5"))
	yen.Currency = "JPY"
	yen.DiscountPercentage = 10
	est := estimate(t, EstimateRequest{Currency: "JPY", Prices: []EstimatePrice{yen}, Usage: []EstimateUsage{use("m/egress", "3")}})
	// 3 × ¥7.5 = ¥22.5, so ¥23; 10% of it is ¥2.3, so ¥2.
	if l := onlyLine(t, est); l.Amount != "23" || l.Discount != "2" || l.AfterDiscount != "21" || est.TotalDisplay != "21 JPY" {
		t.Errorf("line = %+v, total %q", l, est.TotalDisplay)
	}

	dinar := estUsagePrice("egress-kw", "m/egress", "GB", estFlat("0.0015"))
	dinar.Currency = "KWD"
	est = estimate(t, EstimateRequest{Currency: "KWD", Prices: []EstimatePrice{dinar}, Usage: []EstimateUsage{use("m/egress", "3")}})
	// 3 × 0.0015 = 0.0045, so 0.005.
	if l := onlyLine(t, est); l.Amount != "0.005" || est.Total != "0.005" {
		t.Errorf("line = %+v", l)
	}
}

// An estimate reads data units the way the price tables show them: a TB is
// 1,000 GB and a TiB 1,024 GiB, so a tier the table shows as "10 TB" ends
// where 10TB of usage does.
func TestDataUnitsMatchThePriceTables(t *testing.T) {
	tests := []struct{ qty, unit, want, shown string }{
		{"10TB", "GB", "10000", "200 GB – 10 TB"},
		{"10TiB", "GiB", "10240", "200 GiB – 10 TiB"},
	}
	for _, tt := range tests {
		got, err := parseQuantity(tt.qty, tt.unit)
		if err != nil || exactDecimal(got) != tt.want {
			t.Errorf("%s = %v %s, want %s", tt.qty, got, tt.unit, tt.want)
		}
		if shown := TierRangeDisplay("200", tt.want, false, tt.unit); shown != tt.shown {
			t.Errorf("tier to %s %s shows as %q, want %q", tt.want, tt.unit, shown, tt.shown)
		}
	}
}

// A quantity that can't be read is refused before any price is looked up,
// so usage that turns out free or unpriced can't slip a misread through.
func TestEstimateChecksEveryQuantity(t *testing.T) {
	items := map[string]EstimateItem{
		"ingress": {Title: "Ingress", Kind: billingv1alpha1.PriceListItemKindFree},
		"dns":     {Title: "DNS", Kind: billingv1alpha1.PriceListItemKindAnnounced},
	}
	for _, u := range []EstimateUsage{
		use("ingress", "30m"),          // a free item
		use("ingress", "5xyz garbage"), // not a quantity at all
		use("dns", "1,5TB"),            // an announced item
		use("gpu", "10Gb"),             // no price at all
	} {
		_, err := EstimateCost(EstimateRequest{Currency: "USD", Prices: []EstimatePrice{docEgress()}, Items: items,
			Public: true, Usage: []EstimateUsage{u}})
		var e *EstimateError
		if !errors.As(err, &e) || e.Item != u.Item {
			t.Errorf("%s=%s: err = %v, want a usage mistake", u.Item, u.Quantity, err)
		}
	}
}
