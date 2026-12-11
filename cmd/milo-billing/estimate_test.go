// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

const (
	estEgressMeter = "networking.datumapis.com/gateway/egress-bytes"
	estCPUMeter    = "compute.datumapis.com/instance/cpu-seconds"
	contactUsNote  = "Above 500 TB a month: contact us for volume pricing."
)

// estimatePublicList is a public price list: egress at the design doc's
// tiers (acme pays $0.05 for all of it), vCPU at acme's own rate, a free
// item, an announced one, a fee, and a billed price it doesn't publish.
func estimatePublicList() *billingv1alpha1.PriceList {
	egress := plUsage("egress-v2", "networking.datumapis.com", estEgressMeter, "GB",
		plTiers("GB", "200", "0", "10240", "0.05", "153600", "0.04", "", "0.03"))
	cpu := plUsage("cpu-v1", "compute.datumapis.com", estCPUMeter, "vcpu-second", plRate("0.000014", "vcpu-second"))
	support := &billingv1alpha1.PriceListPrice{ServicePricing: "support-v1", DisplayName: "Support",
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "500", Quantity: 1,
		Interval: billingv1alpha1.ChargeIntervalMonthly}

	egressItem := plItem("Egress data", "", egress)
	egressItem.Name = "egress"
	egressItem.ContactUsAbove, egressItem.ContactUsNote = "512000", contactUsNote
	cpuItem := plItem("vCPU", "", cpu)
	supportItem := plItem("Support", "$500 / month", support)

	pl := &billingv1alpha1.PriceList{}
	pl.Name = billingv1alpha1.PublicPriceListName
	pl.Status.Sections = []billingv1alpha1.PriceListSectionStatus{{Name: "all", Title: "All", Items: []billingv1alpha1.PriceListItemStatus{
		egressItem, cpuItem, supportItem,
		{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress data", Display: "Free"},
		{Name: "dns", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "DNS", Display: "$0.50 per zone", NotBilled: true},
	}}}
	pl.Status.UnlistedPrices = []billingv1alpha1.PriceListUnlistedPrice{
		{Metric: "networking.datumapis.com/ip/hours", ServicePricing: "ipv4-v1"},
	}
	return pl
}

func estimateAPI() *fakeAPI {
	client := billingAPI()
	client.priceList = estimatePublicList()
	return client
}

// estimateJSON is `billing estimate -o json`, as a program reads it.
type estimateJSON struct {
	BillingAccount string `json:"billingAccount"`
	Public         bool   `json:"public"`
	usagereport.Estimate
}

func estimateOutput(t *testing.T, client *fakeAPI, args ...string) estimateJSON {
	t.Helper()
	out := mustBilling(t, client, append(append([]string{"estimate"}, args...), "-o", "json")...)
	var est estimateJSON
	if err := json.Unmarshal([]byte(out), &est); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	return est
}

func wantUsageError(t *testing.T, err error, says string) {
	t.Helper()
	var ue *usageError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), says) {
		t.Errorf("err = %v, want a usage error saying %q", err, says)
	}
}

func TestParseUsageFlags(t *testing.T) {
	got, err := parseUsageFlags([]string{
		"egress=800GB",
		" " + estCPUMeter + "=730h ",
		"memory[region=eu, zone = a]=2M",
		"memory[region=eu,region=eu]=1",
		"Egress data = 5TB",
		"Memory (EU) [region=eu]=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[4].Item != "Egress data" || got[4].Quantity != "5TB" ||
		got[5].Item != "Memory (EU)" || got[5].Dimensions["region"] != "eu" {
		t.Fatalf("titles = %+v", got[4:])
	}
	if got[0].Item != "egress" || got[0].Quantity != "800GB" || got[0].Dimensions != nil {
		t.Fatalf("got %+v", got)
	}
	if got[1].Item != estCPUMeter || got[1].Quantity != "730h" {
		t.Errorf("meter = %+v", got[1])
	}
	if got[2].Dimensions["region"] != "eu" || got[2].Dimensions["zone"] != "a" || got[2].Quantity != "2M" {
		t.Errorf("dimensions = %+v", got[2])
	}

	bad := []struct {
		args []string
		says string
	}{
		{nil, "say what to estimate"},
		{[]string{"egress"}, "isn't ITEM=QUANTITY"},
		{[]string{"=5"}, "isn't ITEM=QUANTITY"},
		{[]string{"egress="}, "say how much"},
		{[]string{"egress=1=2"}, "isn't ITEM=QUANTITY"},
		{[]string{"egress[]=1"}, "name a dimension value"},
		{[]string{"egress[region]=1"}, `"region" isn't dimension=value`},
		{[]string{"egress[=eu]=1"}, `"=eu" isn't dimension=value`},
		{[]string{"egress[region=]=1"}, `"region=" isn't dimension=value`},
		{[]string{"egress[region=eu,region=us]=1"}, "gives region twice"},
		{[]string{"egress[region=eu=1"}, "isn't ITEM=QUANTITY"},
	}
	for _, tt := range bad {
		_, err := parseUsageFlags(tt.args)
		wantUsageError(t, err, tt.says)
	}
}

func TestEstimateAtAccountPrices(t *testing.T) {
	out := mustBilling(t, estimateAPI(), "estimate", "--org", "acme",
		"--usage", "egress=800GB", "--usage", estCPUMeter+"=4380h")
	wantAll(t, out,
		"Estimate for one month at the prices of billing account acme-main (Acme), in USD",
		"ITEM", "USAGE", "RATE", "STANDARD", "AMOUNT",
		// Named by price list item; acme's own tiers, 20% off, with the
		// public price beside them.
		"Egress data", "200 GB", "Free", "$0.00", "600 GB", "$0.05 per GB", "From $0.03 per GB",
		"line total", "less 20% discount", "-$6.00", "at the standard price",
		// Named by meter, and given in hours of a per-second price.
		"vCPU", "15,768,000 vCPU-seconds (4,380 vCPU-hours)", "$0.00001400 per vCPU per second",
		"($0.0504 per vCPU per hour)", "$220.75",
		"Total before discounts:", "$250.75", "Discounts:", "-$6.00", "Total after discounts:", "$244.75",
		usagereport.NoteRounding, usagereport.NoteInvoiceDifference, usagereport.NoteNotAQuote,
		usagereport.NoteAllowance, usagereport.NoteFeesLeftOut,
	)
	for _, not := range []string{"Dedicated server", "Subtotal", "Not priced", contactUsNote} {
		if strings.Contains(out, not) {
			t.Errorf("output has %q:\n%s", not, out)
		}
	}
}

func TestEstimateAccountJSON(t *testing.T) {
	est := estimateOutput(t, estimateAPI(), "--org", "acme", "--usage", "egress=800GB", "--usage", "egress=800GB")
	if est.BillingAccount != "acme-main" || est.Public || !est.Complete || est.Currency != "USD" {
		t.Fatalf("estimate = %+v", est)
	}
	// Two entries for the same rate share one allowance: 1,400 GB × $0.05.
	if len(est.Lines) != 1 {
		t.Fatalf("lines = %+v", est.Lines)
	}
	l := est.Lines[0]
	if l.Entries != 2 || l.Quantity != "1600" || l.Amount != "70.00" || l.Discount != "14.00" || l.AfterDiscount != "56.00" {
		t.Errorf("line = %+v", l)
	}
	if len(l.Bands) != 2 || l.Bands[1].Quantity != "1400" || l.Bands[1].Rate != "0.05" || l.Bands[1].Amount != "70.00" {
		t.Errorf("bands = %+v", l.Bands)
	}
	if l.Standard == nil || l.Standard.ServicePricing != "egress-v2" || l.Standard.Amount != "70.00" {
		t.Errorf("standard = %+v", l.Standard)
	}
	if est.Subtotal != "70.00" || est.Discounts != "14.00" || est.Total != "56.00" {
		t.Errorf("totals = %s %s %s", est.Subtotal, est.Discounts, est.Total)
	}
}

func TestEstimateIncludesFeesWhenAsked(t *testing.T) {
	out := mustBilling(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "egress=300GB", "--include-fees")
	wantAll(t, out, "Dedicated server", "$2,400 / month", "$2,400.00", "less 10% discount", "-$240.00",
		"Total before discounts:", "$2,405.00", usagereport.NoteFeeShare)
	if strings.Contains(out, usagereport.NoteFeesLeftOut) {
		t.Errorf("fees-left-out note with fees included:\n%s", out)
	}

	est := estimateOutput(t, estimateAPI(), "--org", "acme", "--usage", "egress=300GB", "--include-fees")
	if len(est.Lines) != 2 || est.Lines[1].Kind != "fee" || est.Total != "2164.00" {
		t.Errorf("estimate = %+v", est)
	}
}

func TestEstimateWithoutPublicPrices(t *testing.T) {
	// Not published: no standard, no item names, and nothing said.
	client := billingAPI()
	est := estimateOutput(t, client, "--org", "acme", "--usage", estEgressMeter+"=800GB", "--usage", "egress=1GB")
	if len(est.Lines) != 1 || est.Lines[0].Standard != nil || len(est.Unpriced) != 1 || est.Unpriced[0].Item != "egress" {
		t.Errorf("estimate = %+v", est)
	}
	if strings.Contains(strings.Join(est.Notes, " "), "couldn't be read") {
		t.Errorf("notes = %q", est.Notes)
	}

	// Unreadable: the estimate still works, and says what's missing.
	client.priceListErr = errors.New("boom")
	out := mustBilling(t, client, "estimate", "--org", "acme", "--usage", estEgressMeter+"=800GB")
	wantAll(t, out, "$30.00", noteStandardUnread)
}

func TestEstimateIncompleteIsSubtotal(t *testing.T) {
	out := mustBilling(t, estimateAPI(), "estimate", "--org", "acme",
		"--usage", "egress=100", "--usage", "dns=3", "--usage", "gpu[region=eu]=5")
	wantAll(t, out, "Subtotal before discounts:", "Not priced:",
		"3 of dns: the public price list lists it as announced, which says nothing about this account's prices; name its meter to price it",
		"5 of gpu (region=eu): there's no price for this meter or price list item",
		usagereport.NoteIncomplete)
	if strings.Contains(out, "Total ") {
		t.Errorf("an incomplete estimate says Total:\n%s", out)
	}

	est := estimateOutput(t, estimateAPI(), "--org", "acme", "--usage", "egress=100", "--usage", "dns=3")
	if est.Complete || est.Total != "" || est.Subtotal != "0.00" || len(est.Unpriced) != 1 {
		t.Errorf("estimate = %+v", est)
	}
}

func TestEstimateAtPublicPrices(t *testing.T) {
	client := estimateAPI()
	out := mustBilling(t, client, "estimate", "--public", "--usage", "egress=600TB")
	wantAll(t, out,
		"Estimate for one month at public prices, in USD",
		"Egress data", "600 TB", "10,040 GB", "$502.00", "140 TB", "$5,734.40", "450 TB", "$13,824.00",
		"Total before discounts:", "$20,060.40", contactUsNote,
	)
	if strings.Contains(out, "STANDARD") {
		t.Errorf("public estimate has a standard column:\n%s", out)
	}

	est := estimateOutput(t, client, "--public", "--usage", "egress=600TB", "--usage", "ingress=5TB")
	if !est.Public || est.BillingAccount != "" || !est.Complete || est.Total != "20060.40" {
		t.Errorf("estimate = %+v", est)
	}
	// A free item counts as nothing.
	if len(est.Lines) != 2 || !est.Lines[1].Free {
		t.Errorf("lines = %+v", est.Lines)
	}

	// A billed price the list doesn't publish says so.
	est = estimateOutput(t, client, "--public", "--usage", "networking.datumapis.com/ip/hours=730")
	if est.Complete || len(est.Unpriced) != 1 ||
		est.Unpriced[0].Reason != "it's billed, but the public price list doesn't publish its rate yet" {
		t.Errorf("unlisted: %+v", est.Unpriced)
	}

	// Fees only when asked.
	// By title, as the table names it.
	est = estimateOutput(t, client, "--public", "--usage", "Egress data=300GB")
	if est.Total != "5.00" {
		t.Errorf("by title: total = %s", est.Total)
	}

	est = estimateOutput(t, client, "--public", "--usage", "egress=300GB", "--include-fees")
	if est.Total != "505.00" {
		t.Errorf("with fees: total = %s", est.Total)
	}
}

func TestEstimatePublicNeedsNoOrganization(t *testing.T) {
	t.Setenv("DATUM_ORG", "")
	t.Setenv("DATUM_PROJECT", "")
	out := mustBilling(t, estimateAPI(), "estimate", "--public", "--usage", "egress=300GB")
	wantAll(t, out, "$5.00")
}

// A list that can't read the default Offer keeps its last prices, and the
// estimate says so.
func TestEstimateWithAStalePublicList(t *testing.T) {
	client := estimateAPI()
	client.priceList.Status.OfferRef = &billingv1alpha1.OfferReference{Name: "payg-v6"}
	client.priceList.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse, Reason: "OfferNotFound"}}
	note := "its prices are the last ones it had, from Offer payg-v6."
	for _, args := range [][]string{{"--public"}, {"--org", "acme"}} {
		est := estimateOutput(t, client, append(args, "--usage", "egress=300GB")...)
		if !strings.Contains(strings.Join(est.Notes, " "), note) {
			t.Errorf("%v: notes = %q", args, est.Notes)
		}
	}
	// A ready list says nothing of it.
	est := estimateOutput(t, estimateAPI(), "--public", "--usage", "egress=300GB")
	if strings.Contains(strings.Join(est.Notes, " "), "last ones it had") {
		t.Errorf("notes = %q", est.Notes)
	}
}

func TestEstimateRefuses(t *testing.T) {
	_, err := billing(t, estimateAPI(), "estimate", "--public", "--account", "acme-main", "--usage", "egress=1")
	wantUsageError(t, err, "drop --account")

	_, err = billing(t, estimateAPI(), "estimate", "--org", "acme")
	wantUsageError(t, err, "say what to estimate")

	_, err = billing(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "egress=lots")
	wantUsageError(t, err, `--usage "egress": quantity "lots" isn't a number`)

	_, err = billing(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "egress=5h")
	wantUsageError(t, err, "not per unit of time")

	// An account whose prices aren't published.
	_, err = billing(t, estimateAPI(), "estimate", "--org", "globex", "--account", "globex-east", "--usage", "egress=1")
	if err == nil || !strings.Contains(err.Error(), "aren't published yet") {
		t.Errorf("unpublished: %v", err)
	}

	// No public price list, or an empty one.
	client := billingAPI()
	_, err = billing(t, client, "estimate", "--public", "--usage", "egress=1")
	if err == nil || !strings.Contains(err.Error(), "isn't published yet") {
		t.Errorf("not published: %v", err)
	}
	client.priceList = &billingv1alpha1.PriceList{}
	_, err = billing(t, client, "estimate", "--public", "--usage", "egress=1")
	if err == nil || !strings.Contains(err.Error(), "no prices to estimate with") {
		t.Errorf("empty: %v", err)
	}
	client.priceList, client.priceListErr = nil, errors.New("connection refused")
	_, err = billing(t, client, "estimate", "--public", "--usage", "egress=1")
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("unreadable: %v", err)
	}
}

func TestEstimateYAML(t *testing.T) {
	out := mustBilling(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "egress=300GB", "-o", "yaml")
	wantAll(t, out, "billingAccount: acme-main", "complete: true", "total: \"5.00\"", "bands:")
}

// A rate per region and a one-time fee, as the table shows them.
func TestEstimateTableRegionsAndOneTimeFees(t *testing.T) {
	client := estimateAPI()
	acme := &client.accounts["acme"][0]
	acme.Status.Prices = append(acme.Status.Prices,
		billingv1alpha1.BillingAccountPrice{Name: "memory-v1", DisplayName: "Memory", ChargeType: billingv1alpha1.ChargeTypeUsage,
			Currency: "USD", Metric: "compute.datumapis.com/instance/memory", PricingUnit: "gib-hour",
			Rates: []billingv1alpha1.PricingRate{
				{Match: &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "eu"}, Flat: "0.02"},
				{Flat: "0.01"},
			}},
		billingv1alpha1.BillingAccountPrice{Name: "setup-v1", DisplayName: "Setup", ChargeType: billingv1alpha1.ChargeTypeOneTime,
			Currency: "USD", Amount: "5000", Quantity: 1},
	)
	out := mustBilling(t, client, "estimate", "--org", "acme", "--include-fees",
		"--usage", "compute.datumapis.com/instance/memory[region=eu]=730h",
		"--usage", "compute.datumapis.com/instance/memory=730h")
	wantAll(t, out, "Memory (region: eu)", "$14.60", "Memory (Everything else)", "$7.30",
		"Setup", "not counted", "Charged once, so it isn't counted in a month.")
}

func TestEstimatePriceThatCantBeWorkedOut(t *testing.T) {
	client := estimateAPI()
	acme := &client.accounts["acme"][0]
	acme.Status.Prices[1].Rates = []billingv1alpha1.PricingRate{{Flat: "cheap"}}
	_, err := billing(t, client, "estimate", "--org", "acme", "--usage", "egress=1")
	var ue *usageError
	if err == nil || errors.As(err, &ue) || !strings.Contains(err.Error(), "isn't a decimal") {
		t.Errorf("err = %v, want the price's error, not a usage error", err)
	}
}

func TestEstimatePublicRefuses(t *testing.T) {
	_, err := billing(t, estimateAPI(), "estimate", "--public", "--usage", "egress=lots")
	wantUsageError(t, err, `--usage "egress": quantity "lots" isn't a number`)

	_, err = billing(t, estimateAPI(), "estimate", "--public", "--usage", "egress=1", "-o", "xml")
	if err == nil {
		t.Error("want an error for -o xml")
	}
}

// Lower-case m, b and t are refused rather than read as millions.
func TestEstimateRefusesAmbiguousQuantities(t *testing.T) {
	_, err := billing(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "vcpu=30m")
	wantUsageError(t, err, "minutes, months or millions")
	_, err = billing(t, estimateAPI(), "estimate", "--org", "acme", "--usage", "egress=10Gb")
	wantUsageError(t, err, "reads as bits")
}

// In a currency without cents, an estimate with no discount has no
// Discounts row, as in dollars.
func TestEstimateInYen(t *testing.T) {
	client := billingAPI()
	acme := &client.accounts["acme"][0]
	acme.Spec.CurrencyCode = "JPY"
	acme.Status.Prices = []billingv1alpha1.BillingAccountPrice{{
		Name: "egress-jp", DisplayName: "Egress", ChargeType: billingv1alpha1.ChargeTypeUsage, Currency: "JPY",
		Metric: estEgressMeter, PricingUnit: "GB", Rates: []billingv1alpha1.PricingRate{{Flat: "7.5"}},
	}}
	out := mustBilling(t, client, "estimate", "--org", "acme", "--usage", estEgressMeter+"=3GB")
	wantAll(t, out, "in JPY", "23 JPY", "Total before discounts:")
	if strings.Contains(out, "Discounts") || strings.Contains(out, "after discounts") {
		t.Errorf("a discount row with no discount:\n%s", out)
	}

	// With a discount, it's there.
	acme.Status.Prices[0].DiscountPercentage = 10
	out = mustBilling(t, client, "estimate", "--org", "acme", "--usage", estEgressMeter+"=3GB")
	wantAll(t, out, "Discounts:", "-2 JPY", "Total after discounts:", "21 JPY")
}
