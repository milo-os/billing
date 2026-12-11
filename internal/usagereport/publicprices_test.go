// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

const (
	egressMeter   = "networking.datumapis.com/gateway/egress-bytes"
	requestsMeter = "networking.datumapis.com/gateway/requests"
	vcpuMeter     = "compute.datumapis.com/instance/cpu-seconds"
	modelMeter    = "ai.datumapis.com/model/tokens"
)

// listRate is a public flat rate written as the price list writes it.
func listRate(flat, unit string) billingv1alpha1.PriceListRate {
	r := billingv1alpha1.PriceListRate{Flat: flat}
	r.Display, r.PerHour = RateDisplay(flat, unit, "USD")
	return r
}

// listTiers is a public tiered rate from upTo, rate pairs.
func listTiers(unit string, bands ...string) billingv1alpha1.PriceListRate {
	r := billingv1alpha1.PriceListRate{}
	from := "0"
	for i := 0; i < len(bands); i += 2 {
		t := billingv1alpha1.PriceListTier{From: from, UpTo: bands[i], Rate: bands[i+1],
			Range: TierRangeDisplay(from, bands[i], i == 0, unit)}
		t.Display, t.PerHour = RateDisplay(bands[i+1], unit, "USD")
		r.Tiers = append(r.Tiers, t)
		from = bands[i]
	}
	return r
}

func listMatch(dimension, value string, r billingv1alpha1.PriceListRate, labelled bool) billingv1alpha1.PriceListRate {
	r.Match = &billingv1alpha1.DimensionMatch{Dimension: dimension, Value: value}
	if labelled {
		r.For = dimension + ": " + value
	}
	return r
}

func listUsage(name, display, service, metric, unit string, rates ...billingv1alpha1.PriceListRate) billingv1alpha1.PriceListPrice {
	p := billingv1alpha1.PriceListPrice{
		ServicePricing: name, DisplayName: display, ServiceRef: service, ChargeType: billingv1alpha1.ChargeTypeUsage,
		Currency: "USD", Metric: metric, PricingUnit: unit, Rates: rates,
	}
	if len(rates) == 1 && rates[0].Flat != "" {
		p.Display, p.PerHour = rates[0].Display, rates[0].PerHour
	}
	return p
}

func listFee(name, display, amount string, quantity int32, interval billingv1alpha1.ChargeInterval) billingv1alpha1.PriceListPrice {
	p := billingv1alpha1.PriceListPrice{
		ServicePricing: name, DisplayName: display, ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD",
		Amount: amount, Quantity: quantity, Interval: interval,
	}
	p.Display = FeeDisplay(billingv1alpha1.BillingAccountPrice{
		ChargeType: p.ChargeType, Currency: p.Currency, Amount: amount, Quantity: quantity, Interval: interval,
	})
	return p
}

func pricedItem(name, title string, price billingv1alpha1.PriceListPrice) billingv1alpha1.PriceListItemStatus {
	display := price.Display
	if display == "" && len(price.Rates) > 0 && len(price.Rates[0].Tiers) > 0 {
		display = "From " + price.Rates[0].Tiers[1].Display
	}
	return billingv1alpha1.PriceListItemStatus{Name: name, Kind: billingv1alpha1.PriceListItemKindPriced, Title: title, Display: display, Price: &price}
}

// publicList is a public PriceList like staging's: tiers with a contact-us
// threshold, a per-second rate, an announced and a free item, an item
// narrowed to one region, a fee, a hidden price, and three prices not on
// the list yet.
func publicList() *billingv1alpha1.PriceList {
	egress := pricedItem("egress", "Egress data",
		listUsage("egress-v2", "Egress", "networking.datumapis.com", egressMeter, "GB",
			listTiers("GB", "200", "0", "10240", "0.05", "153600", "0.04", "", "0.03")))
	egress.ContactUsAbove = "500000"
	egress.ContactUsNote = "Above 500 TB a month: contact us for volume pricing."
	egress.Badge = "Popular"

	eu := pricedItem("model-eu", "Model tokens (EU)",
		listUsage("model-v1", "Model tokens", "ai.datumapis.com", modelMeter, "token",
			listMatch("region", "eu", listRate("0.000002", "token"), false)))

	pl := &billingv1alpha1.PriceList{}
	pl.Name = billingv1alpha1.PublicPriceListName
	resolved := metav1.NewTime(time.Date(2026, time.December, 1, 9, 30, 0, 0, time.UTC))
	pl.Status = billingv1alpha1.PriceListStatus{
		ResolvedAt: &resolved,
		Sections: []billingv1alpha1.PriceListSectionStatus{
			{Name: "vpc", Title: "Galactic VPC", Description: "Networking for everything", Items: []billingv1alpha1.PriceListItemStatus{
				egress,
				{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress data", Display: "Always free"},
			}},
			{Name: "hosted", Title: "Hosted Resources", Items: []billingv1alpha1.PriceListItemStatus{
				pricedItem("alb-requests", "ALB requests",
					listUsage("requests-v1", "ALB Requests", "networking.datumapis.com", requestsMeter, "request", listRate("0.000001", "request"))),
				pricedItem("vcpu", "vCPU",
					listUsage("vcpu-v2", "Compute vCPU", "compute.datumapis.com", vcpuMeter, "vcpu-second", listRate("0.000014", "vcpu-second"))),
				{Name: "private-links", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "Private links", Display: "$0.10 per GB", NotBilled: true},
				eu,
			}},
			{Name: "support", Title: "Support", Items: []billingv1alpha1.PriceListItemStatus{
				pricedItem("support", "Business support", listFee("support-v1", "Business support", "500.00", 1, billingv1alpha1.ChargeIntervalMonthly)),
			}},
		},
		HiddenPrices: []billingv1alpha1.PriceListPrice{
			listUsage("legacy-egress-v1", "Legacy egress", "networking.datumapis.com", "networking.datumapis.com/legacy/egress", "GB", listRate("0.06", "GB")),
		},
		UnlistedPrices: []billingv1alpha1.PriceListUnlistedPrice{
			{ServicePricing: "a"}, {ServicePricing: "b"}, {ServicePricing: "c"},
		},
		Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}, {Type: "Complete", Status: metav1.ConditionFalse}},
	}
	return pl
}

func itemNames(l PublicPriceList) []string {
	var names []string
	for _, s := range l.Sections {
		for _, it := range s.Items {
			names = append(names, s.Title+"/"+it.Name)
		}
	}
	for _, it := range l.Hidden {
		names = append(names, "hidden/"+it.Name)
	}
	return names
}

func TestSummarizePublicPrices(t *testing.T) {
	l := SummarizePublicPrices(publicList(), PriceFilter{})

	if l.ResolvedAt != "2026-12-01T09:30:00Z" || l.UnlistedPrices != 3 {
		t.Errorf("resolvedAt = %q, unlistedPrices = %d", l.ResolvedAt, l.UnlistedPrices)
	}
	want := []string{
		"Galactic VPC/Egress data", "Galactic VPC/Ingress data",
		"Hosted Resources/ALB requests", "Hosted Resources/vCPU", "Hosted Resources/Private links", "Hosted Resources/Model tokens (EU)",
		"Support/Business support",
		"hidden/Legacy egress",
	}
	if got := itemNames(l); !reflect.DeepEqual(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}

	egress := l.Sections[0].Items[0]
	if egress.Display != "From $0.05 per GB" || egress.Badge != "Popular" || egress.Kind != "Priced" || egress.Service != "Networking" ||
		egress.Type != "Usage" || egress.Meter != egressMeter || egress.Currency != "USD" || egress.PricingUnit != "GB" ||
		egress.ContactUsNote != "Above 500 TB a month: contact us for volume pricing." {
		t.Errorf("egress = %+v", egress)
	}
	if len(egress.Rates) != 1 || len(egress.Rates[0].Tiers) != 4 {
		t.Fatalf("egress rates = %+v", egress.Rates)
	}
	// Tiers are copied exactly and as the list writes them.
	if got := egress.Rates[0].Tiers[1]; got != (PublicPriceTier{From: "200", UpTo: "10240", Rate: "0.05", Range: "200 GB – 10 TB", Display: "$0.05 per GB"}) {
		t.Errorf("egress tier = %+v", got)
	}
	if got := egress.Rates[0].Tiers[3]; got.Range != "150 TB+" || got.UpTo != "" || got.Rate != "0.03" {
		t.Errorf("last tier = %+v", got)
	}

	if free := l.Sections[0].Items[1]; free.Kind != "Free" || free.Display != "Always free" || free.Type != "" || len(free.Rates) != 0 {
		t.Errorf("free = %+v", free)
	}
	hosted := l.Sections[1].Items
	if vcpu := hosted[1]; vcpu.Display != "$0.00001400 per vCPU per second" || vcpu.PerHour != "$0.0504 per vCPU per hour" || vcpu.Rates[0].Flat != "0.000014" {
		t.Errorf("vcpu = %+v", vcpu)
	}
	if links := hosted[2]; !links.NotBilled || links.Kind != "Announced" || links.Display != "$0.10 per GB" || links.Type != "" {
		t.Errorf("announced = %+v", links)
	}
	// An item narrowed to one region says which.
	if eu := hosted[3]; len(eu.Rates) != 1 || eu.Rates[0].For != "region: eu" {
		t.Errorf("matched item = %+v", eu)
	}
	if fee := l.Sections[2].Items[0]; fee.Type != "Recurring" || fee.Amount != "500.00" || fee.Quantity != 1 || fee.Interval != "monthly" || fee.Display != "$500 / month" {
		t.Errorf("fee = %+v", fee)
	}
	if hidden := l.Hidden[0]; !hidden.NotOnPage || hidden.Kind != "" || hidden.Display != "$0.06 per GB" || hidden.Rates[0].Flat != "0.06" {
		t.Errorf("hidden = %+v", hidden)
	}
}

func TestSummarizePublicPricesCountsUnlistedOnlyWhileIncomplete(t *testing.T) {
	pl := publicList()
	pl.Status.Conditions[1].Status = metav1.ConditionTrue
	if n := SummarizePublicPrices(pl, PriceFilter{}).UnlistedPrices; n != 0 {
		t.Errorf("Complete=True: unlistedPrices = %d", n)
	}
	pl.Status.Conditions = nil
	if n := SummarizePublicPrices(pl, PriceFilter{}).UnlistedPrices; n != 0 {
		t.Errorf("no Complete condition: unlistedPrices = %d", n)
	}
}

// Ready=False keeps the last prices, so nothing changes.
func TestSummarizePublicPricesIgnoresReady(t *testing.T) {
	pl := publicList()
	before := SummarizePublicPrices(pl, PriceFilter{})
	pl.Status.Conditions[0].Status = metav1.ConditionFalse
	if after := SummarizePublicPrices(pl, PriceFilter{}); !reflect.DeepEqual(before, after) {
		t.Errorf("Ready=False changed the list")
	}
}

func TestSummarizePublicPricesFilter(t *testing.T) {
	cases := []struct {
		name   string
		filter PriceFilter
		want   []string
	}{
		{"search by name", PriceFilter{Search: "EGRESS"}, []string{"Galactic VPC/Egress data", "hidden/Legacy egress"}},
		{"search by service", PriceFilter{Search: "compute"}, []string{"Hosted Resources/vCPU"}},
		{"search by meter", PriceFilter{Search: "gateway/requests"}, []string{"Hosted Resources/ALB requests"}},
		// Free and Announced items have no type, so --type drops them.
		{"usage", PriceFilter{Type: PriceTypeUsage}, []string{
			"Galactic VPC/Egress data", "Hosted Resources/ALB requests", "Hosted Resources/vCPU", "Hosted Resources/Model tokens (EU)",
			"hidden/Legacy egress",
		}},
		{"fees", PriceFilter{Type: PriceTypeFees}, []string{"Support/Business support"}},
		{"search keeps free items", PriceFilter{Search: "ingress"}, []string{"Galactic VPC/Ingress data"}},
		{"search and type", PriceFilter{Search: "ingress", Type: PriceTypeUsage}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := SummarizePublicPrices(publicList(), tc.filter)
			if got := itemNames(l); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("items = %v, want %v", got, tc.want)
			}
			// Sections left with nothing are dropped, never shown empty.
			for _, s := range l.Sections {
				if len(s.Items) == 0 {
					t.Errorf("empty section %q", s.Title)
				}
			}
		})
	}
}

func TestSummarizePublicPricesJSON(t *testing.T) {
	data, err := json.Marshal(SummarizePublicPrices(publicList(), PriceFilter{}))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`"flat":"0.000014"`, `"rate":"0.05"`, `"upTo":"10240"`, `"currency":"USD"`, `"amount":"500.00"`,
		`"notBilled":true`, `"notOnPage":true`, `"unlistedPrices":3`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("JSON is missing %s:\n%s", want, text)
		}
	}

	empty, _ := json.Marshal(SummarizePublicPrices(nil, PriceFilter{}))
	if string(empty) != `{"sections":[]}` {
		t.Errorf("nil list = %s", empty)
	}
}

func TestGetPriceList(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if strings.HasSuffix(r.URL.Path, "/missing") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"pricelists.billing.miloapis.com \"missing\" not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"name":"public"},"status":{"sections":[{"name":"vpc","title":"Galactic VPC"}]}}`))
	}))
	t.Cleanup(server.Close)
	c := &Client{BaseURL: server.URL, HTTP: server.Client(), Token: func() (string, error) { return "t", nil }}

	pl, err := c.GetPriceList(context.Background(), billingv1alpha1.PublicPriceListName)
	if err != nil || pl.Name != "public" || pl.Status.Sections[0].Title != "Galactic VPC" {
		t.Fatalf("GetPriceList = %+v, %v", pl, err)
	}
	// The platform scope: no control plane in the path.
	if path != "/apis/billing.miloapis.com/v1alpha1/pricelists/public" {
		t.Errorf("path = %s", path)
	}

	_, err = c.GetPriceList(context.Background(), "missing")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("missing list: %v", err)
	}
}

// accountUsage is an account's usage price for a meter.
func accountUsage(metric, unit string, rates ...billingv1alpha1.PricingRate) billingv1alpha1.BillingAccountPrice {
	return billingv1alpha1.BillingAccountPrice{
		Name: "acct-" + unit, DisplayName: "Usage", ChargeType: billingv1alpha1.ChargeTypeUsage, Currency: "USD",
		Metric: metric, PricingUnit: unit, Rates: rates,
	}
}

func tieredMatch(dimension, value string, bands ...string) billingv1alpha1.PricingRate {
	r := tiered(bands...)
	r.Match = &billingv1alpha1.DimensionMatch{Dimension: dimension, Value: value}
	return r
}

// listWith is a public list whose only section shows prices.
func listWith(prices ...billingv1alpha1.PriceListPrice) *billingv1alpha1.PriceList {
	pl := &billingv1alpha1.PriceList{}
	section := billingv1alpha1.PriceListSectionStatus{Name: "all", Title: "All"}
	for _, p := range prices {
		section.Items = append(section.Items, pricedItem(p.ServicePricing, p.DisplayName, p))
	}
	pl.Status.Sections = []billingv1alpha1.PriceListSectionStatus{section}
	return pl
}

func TestStandardPrice(t *testing.T) {
	publicEgress := listUsage("egress-v2", "Egress", "networking.datumapis.com", egressMeter, "GB",
		listTiers("GB", "200", "0", "10240", "0.05", "", "0.04"))
	publicVCPU := listUsage("vcpu-v2", "vCPU", "compute.datumapis.com", vcpuMeter, "vcpu-second", listRate("0.000014", "vcpu-second"))
	publicRequests := listUsage("requests-v1", "Requests", "networking.datumapis.com", requestsMeter, "request", listRate("0.05", "request"))
	publicModel := listUsage("model-v1", "Model", "ai.datumapis.com", modelMeter, "token",
		listMatch("region", "us", listRate("0.000001", "token"), true),
		listMatch("region", "eu", listRate("0.000002", "token"), true),
		func() billingv1alpha1.PriceListRate {
			r := listRate("0.000003", "token")
			r.For = "Everything else"
			return r
		}())
	full := listWith(publicEgress, publicVCPU, publicRequests, publicModel)

	// Only the EU rate is on the list; the rest is unlisted.
	partial := listWith(listUsage("model-v1", "Model", "ai.datumapis.com", modelMeter, "token",
		listMatch("region", "eu", listRate("0.000002", "token"), false)))

	cases := []struct {
		name     string
		list     *billingv1alpha1.PriceList
		price    billingv1alpha1.BillingAccountPrice
		want     *StandardPrice
		compared bool
	}{
		{"identical (default Offer)", full, accountUsage(vcpuMeter, "vcpu-second", flat("0.000014")), nil, true},
		{"equal decimals written differently", full, accountUsage(requestsMeter, "request", flat("0.050")), nil, true},
		{"flat higher than standard", full, accountUsage(vcpuMeter, "vcpu-second", flat("0.00002")),
			&StandardPrice{Price: "$0.00001400 per vCPU per second", PerHour: "$0.0504 per vCPU per hour"}, true},
		{"flat lower than standard is still shown", full, accountUsage(requestsMeter, "request", flat("0.04")),
			&StandardPrice{Price: "$0.05 per request"}, true},
		{"discount alone isn't a difference", full, func() billingv1alpha1.BillingAccountPrice {
			p := accountUsage(vcpuMeter, "vcpu-second", flat("0.000014"))
			p.DiscountPercentage = 100
			return p
		}(), nil, true},
		{"different currency", full, func() billingv1alpha1.BillingAccountPrice {
			p := accountUsage(vcpuMeter, "vcpu-second", flat("0.00002"))
			p.Currency = "EUR"
			return p
		}(), nil, false},
		{"different pricing unit", full, accountUsage(vcpuMeter, "vcpu-hour", flat("0.06")), nil, false},
		{"pricing unit compared ignoring case", full, accountUsage(vcpuMeter, "VCPU-Second", flat("0.000014")), nil, true},
		{"meter not on the list", full, accountUsage("dns.datumapis.com/queries", "query", flat("0.01")), nil, false},
		{"usage price without a meter", full, accountUsage("", "vcpu-second", flat("0.00002")), nil, false},
		{"one band differs: the whole table is shown", full, accountUsage(egressMeter, "GB", tiered("200", "0", "10240", "0.06", "", "0.04")),
			&StandardPrice{Tiers: []PriceTier{
				{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB – 10 TB", Price: "$0.05 per GB"}, {Range: "10 TB+", Price: "$0.04 per GB"},
			}}, true},
		{"a band boundary differs", full, accountUsage(egressMeter, "GB", tiered("100", "0", "10240", "0.05", "", "0.04")),
			&StandardPrice{Tiers: []PriceTier{
				{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB – 10 TB", Price: "$0.05 per GB"}, {Range: "10 TB+", Price: "$0.04 per GB"},
			}}, true},
		{"band count differs", full, accountUsage(egressMeter, "GB", tiered("200", "0", "", "0.05")),
			&StandardPrice{Tiers: []PriceTier{
				{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB – 10 TB", Price: "$0.05 per GB"}, {Range: "10 TB+", Price: "$0.04 per GB"},
			}}, true},
		{"identical tiers", full, accountUsage(egressMeter, "GB", tiered("200", "0", "10240", "0.050", "", "0.04")), nil, true},
		{"flat against tiered", full, accountUsage(egressMeter, "GB", flat("0.05")),
			&StandardPrice{Tiers: []PriceTier{
				{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB – 10 TB", Price: "$0.05 per GB"}, {Range: "10 TB+", Price: "$0.04 per GB"},
			}}, true},
		{"one dimension value differs: only it is shown", full, accountUsage(modelMeter, "token",
			matchRate("region", "us", "0.000001"), matchRate("region", "eu", "0.0000015"), flat("0.000003")),
			&StandardPrice{Rates: []PriceRate{{For: "region: eu", Price: "$2.00 per million tokens"}}}, true},
		{"the rate for everything else differs", full, accountUsage(modelMeter, "token",
			matchRate("region", "us", "0.000001"), matchRate("region", "eu", "0.000002"), flat("0.000004")),
			&StandardPrice{Rates: []PriceRate{{For: "Everything else", Price: "$3.00 per million tokens"}}}, true},
		{"the list prices a value the account doesn't: the account's default applies", full, accountUsage(modelMeter, "token", flat("0.000003")),
			&StandardPrice{Rates: []PriceRate{
				{For: "region: us", Price: "$1.00 per million tokens"}, {For: "region: eu", Price: "$2.00 per million tokens"},
			}}, true},
		{"tiers per dimension value", full, accountUsage(modelMeter, "token",
			tieredMatch("region", "us", "1000", "0", "", "0.000001"), matchRate("region", "eu", "0.000002"), flat("0.000003")),
			&StandardPrice{Rates: []PriceRate{{For: "region: us", Price: "$1.00 per million tokens"}}}, true},
		{"the list shows only some values: the rest are unknown", partial, accountUsage(modelMeter, "token",
			matchRate("region", "us", "0.000009"), matchRate("region", "eu", "0.000002"), flat("0.000009")), nil, true},
		{"the list shows only some values, and one differs", partial, accountUsage(modelMeter, "token",
			matchRate("region", "eu", "0.000001"), flat("0.000009")),
			&StandardPrice{Rates: []PriceRate{{For: "region: eu", Price: "$2.00 per million tokens"}}}, true},
		{"nothing both sides price", partial, accountUsage(modelMeter, "token", matchRate("region", "us", "0.000009")), nil, false},
		{"no public list", nil, accountUsage(vcpuMeter, "vcpu-second", flat("0.00002")), nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, compared := NewPublicPrices(tc.list).standardUsage(tc.price)
			if !reflect.DeepEqual(got, tc.want) || compared != tc.compared {
				t.Errorf("standard = %+v (compared %v), want %+v (compared %v)", got, compared, tc.want, tc.compared)
			}
		})
	}
}

// Usage matches by meter, so an account on an older price for the same
// meter is compared with the new one.
func TestStandardPriceMatchesAcrossPriceVersions(t *testing.T) {
	public := NewPublicPrices(listWith(
		listUsage("compute-vcpu-v2", "vCPU", "compute.datumapis.com", vcpuMeter, "vcpu-second", listRate("0.000014", "vcpu-second"))))
	old := accountUsage(vcpuMeter, "vcpu-second", flat("0.000012"))
	old.Name = "compute-vcpu-v1"
	got, compared := public.standardUsage(old)
	if !compared || got == nil || got.PerHour != "$0.0504 per vCPU per hour" {
		t.Errorf("standard = %+v, compared %v", got, compared)
	}
}

// Hidden prices are billed, so they're standard prices too.
func TestStandardPriceUsesHiddenPrices(t *testing.T) {
	pl := &billingv1alpha1.PriceList{}
	pl.Status.HiddenPrices = []billingv1alpha1.PriceListPrice{
		listUsage("legacy", "Legacy", "networking.datumapis.com", egressMeter, "GB", listRate("0.06", "GB")),
	}
	got, compared := NewPublicPrices(pl).standardUsage(accountUsage(egressMeter, "GB", flat("0.05")))
	if !compared || got == nil || got.Price != "$0.06 per GB" {
		t.Errorf("standard = %+v, compared %v", got, compared)
	}
}

func TestStandardFee(t *testing.T) {
	public := NewPublicPrices(listWith(listFee("support-v1", "Business support", "500.00", 1, billingv1alpha1.ChargeIntervalMonthly)))
	fee := func(amount string, quantity int32, interval billingv1alpha1.ChargeInterval) billingv1alpha1.BillingAccountPrice {
		return billingv1alpha1.BillingAccountPrice{
			Name: "support-v1", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD",
			Amount: amount, Quantity: quantity, Interval: interval,
		}
	}
	cases := []struct {
		name     string
		price    billingv1alpha1.BillingAccountPrice
		differs  bool
		compared bool
	}{
		{"same", fee("500", 0, billingv1alpha1.ChargeIntervalMonthly), false, true},
		{"amount differs", fee("450.00", 1, billingv1alpha1.ChargeIntervalMonthly), true, true},
		{"quantity differs", fee("500.00", 2, billingv1alpha1.ChargeIntervalMonthly), true, true},
		{"interval differs", fee("500.00", 1, billingv1alpha1.ChargeIntervalAnnual), true, true},
		{"another ServicePricing", func() billingv1alpha1.BillingAccountPrice {
			p := fee("450.00", 1, billingv1alpha1.ChargeIntervalMonthly)
			p.Name = "support-v2"
			return p
		}(), false, false},
		{"another currency", func() billingv1alpha1.BillingAccountPrice {
			p := fee("450.00", 1, billingv1alpha1.ChargeIntervalMonthly)
			p.Currency = "EUR"
			return p
		}(), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, compared := public.standardFee(tc.price)
			if (got != nil) != tc.differs || compared != tc.compared {
				t.Fatalf("standard = %+v, compared %v", got, compared)
			}
			if got != nil && got.Price != "$500 / month" {
				t.Errorf("standard price = %q", got.Price)
			}
		})
	}
}

// A contract's fee never has a standard price, even when the plan's fee of
// the same name does.
func TestComparePricesSkipsContractFees(t *testing.T) {
	public := NewPublicPrices(listWith(listFee("support-v1", "Business support", "500.00", 1, billingv1alpha1.ChargeIntervalMonthly)))
	a := accountWithPrices(billingv1alpha1.BillingAccountPrice{
		Name: "support-v1", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "400.00", Interval: billingv1alpha1.ChargeIntervalMonthly,
	})
	a.Status.Contract = &billingv1alpha1.BillingAccountContract{Fees: []billingv1alpha1.BillingAccountContractFee{{
		Name: "support-v1", ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", Amount: "400.00", Interval: billingv1alpha1.ChargeIntervalMonthly,
	}}}
	prices, compared := ComparePrices(a, PriceFilter{}, public)
	if len(prices) != 1 || !prices[0].InContract || prices[0].Standard != nil || compared != 0 {
		t.Errorf("prices = %+v, compared %d", prices, compared)
	}
}

func TestComparePricesCountsTheListedPrices(t *testing.T) {
	public := NewPublicPrices(publicList())
	a := accountWithPrices(
		accountUsage(vcpuMeter, "vcpu-second", flat("0.000014")),
		accountUsage(egressMeter, "GB", tiered("200", "0", "10240", "0.05", "153600", "0.04", "", "0.02")),
		accountUsage("dns.datumapis.com/queries", "query", flat("0.01")),
	)
	a.Status.Prices[0].ServiceRef, a.Status.Prices[0].DisplayName = "compute.datumapis.com", "vCPU"
	a.Status.Prices[1].ServiceRef, a.Status.Prices[1].DisplayName = "networking.datumapis.com", "Egress"

	prices, compared := ComparePrices(a, PriceFilter{}, public)
	if compared != 2 || len(prices) != 3 {
		t.Fatalf("compared %d of %+v", compared, prices)
	}
	for _, p := range prices {
		if (p.Standard != nil) != (p.Name == "Egress") {
			t.Errorf("%s: standard = %+v", p.Name, p.Standard)
		}
	}

	// Only listed prices count.
	if _, compared := ComparePrices(a, PriceFilter{Search: "vcpu"}, public); compared != 1 {
		t.Errorf("filtered: compared %d", compared)
	}
	if _, compared := ComparePrices(a, PriceFilter{Search: "dns"}, public); compared != 0 {
		t.Errorf("no public price: compared %d", compared)
	}
}

// Without a public list, prices come out exactly as SummarizePrices has
// always written them.
func TestComparePricesWithoutAPublicList(t *testing.T) {
	a := pricedAccount()
	if got, want := SummarizePricesWithStandard(a, PriceFilter{}, nil), SummarizePrices(a, PriceFilter{}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if _, compared := ComparePrices(a, PriceFilter{}, nil); compared != 0 {
		t.Errorf("compared %d", compared)
	}
	if got := SummarizePrices(accountWithPrices(), PriceFilter{}); got == nil || len(got) != 0 {
		t.Errorf("no prices = %#v, want an empty list", got)
	}
}

// pricedAccount has a contract fee, a plan fee, tiered, per-second and
// per-dimension usage, and discounts.
func pricedAccount() *billingv1alpha1.BillingAccount {
	a := accountWithPrices(
		billingv1alpha1.BillingAccountPrice{Name: "server-v1", DisplayName: "Dedicated server", SKU: "SKU-SRV-001", ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Interval: billingv1alpha1.ChargeIntervalMonthly, Amount: "1200.00", Quantity: 2, Currency: "USD", DiscountPercentage: 10},
		billingv1alpha1.BillingAccountPrice{Name: "setup-v1", DisplayName: "Setup", ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "250", Currency: "USD"},
		usagePrice("egress", "ALB Egress", "networking.datumapis.com", "GB", tiered("200", "0", "", "0.05")),
		usagePrice("cpu", "Compute vCPU", "compute.datumapis.com", "vcpu-second", flat("0.000014")),
		usagePrice("tokens", "Model tokens", "ai.datumapis.com", "token", matchRate("model", "large", "0.000015"), flat("0.000003")),
	)
	a.Status.Prices[2].DiscountPercentage = 20
	a.Status.Contract = &billingv1alpha1.BillingAccountContract{Fees: []billingv1alpha1.BillingAccountContractFee{{
		Name: "server-v1", DisplayName: "Dedicated server", ChargeType: billingv1alpha1.ChargeTypeRecurring,
		Interval: billingv1alpha1.ChargeIntervalMonthly, Amount: "1200.00", Quantity: 2, Currency: "USD",
	}}}
	return a
}

// pricesGolden is SummarizePrices' JSON for pricedAccount before the
// standard price was added. It must not change (NFR-3).
const pricesGolden = `[{"name":"Dedicated server","type":"Recurring","price":"$2,400 / month","quantity":"2 × $1,200","billed":"In advance","inContract":true,"discountPercent":10,"priceAfterDiscount":"$2,160 / month"},{"name":"Setup","type":"OneTime","price":"$250","billed":"Once"},{"name":"Model tokens","service":"AI","type":"Usage","meter":"ai.datumapis.com/tokens","rates":[{"for":"model: large","price":"$15.00 per million tokens"},{"for":"Everything else","price":"$3.00 per million tokens"}]},{"name":"Compute vCPU","service":"Compute","type":"Usage","meter":"compute.datumapis.com/cpu","price":"$0.00001400 per vCPU per second","perHour":"$0.0504 per vCPU per hour"},{"name":"ALB Egress","service":"Networking","type":"Usage","meter":"networking.datumapis.com/egress","tiers":[{"range":"0 – 200 GB","price":"Free"},{"range":"200 GB+","price":"$0.05 per GB"}],"discountPercent":20}]`

func TestSummarizePricesJSONIsUnchanged(t *testing.T) {
	data, err := json.Marshal(SummarizePrices(pricedAccount(), PriceFilter{}))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != pricesGolden {
		t.Errorf("SummarizePrices JSON changed:\n got %s\nwant %s", data, pricesGolden)
	}
}

// An empty or unpublished list, and a list of only free and announced items,
// summarize without panicking and keep the JSON shape readers rely on.
func TestSummarizePublicPricesEmptyAndNoPrices(t *testing.T) {
	onlyFreeAndAnnounced := &billingv1alpha1.PriceList{}
	onlyFreeAndAnnounced.Status.Sections = []billingv1alpha1.PriceListSectionStatus{{Name: "s", Title: "S", Items: []billingv1alpha1.PriceListItemStatus{
		{Name: "free", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Free thing", Display: "Free"},
		{Name: "soon", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "Soon", Display: "$1 per GB", NotBilled: true},
	}}}

	cases := []struct {
		name   string
		list   *billingv1alpha1.PriceList
		filter PriceFilter
		want   []string
	}{
		{"nil list", nil, PriceFilter{}, nil},
		{"empty list", &billingv1alpha1.PriceList{}, PriceFilter{}, nil},
		{"free and announced are kept with no filter", onlyFreeAndAnnounced, PriceFilter{}, []string{"S/Free thing", "S/Soon"}},
		{"type usage drops them all and the section", onlyFreeAndAnnounced, PriceFilter{Type: PriceTypeUsage}, nil},
		{"type fees drops them all and the section", onlyFreeAndAnnounced, PriceFilter{Type: PriceTypeFees}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := SummarizePublicPrices(tc.list, tc.filter)
			if got := itemNames(l); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("items = %v, want %v", got, tc.want)
			}
			if l.Sections == nil {
				t.Errorf("sections must be an empty list, not null")
			}
			if l.UnlistedPrices != 0 {
				t.Errorf("unlistedPrices = %d", l.UnlistedPrices)
			}
		})
	}
}

// Each item carries its key, which estimates take to name its usage; a
// hidden price has none.
func TestSummarizePublicPricesGivesItemKeys(t *testing.T) {
	pl := &billingv1alpha1.PriceList{}
	pl.Status.Sections = []billingv1alpha1.PriceListSectionStatus{{Title: "Networking", Items: []billingv1alpha1.PriceListItemStatus{
		{Name: "egress", Title: "Egress data", Kind: billingv1alpha1.PriceListItemKindFree, Display: "Free"},
	}}}
	pl.Status.HiddenPrices = []billingv1alpha1.PriceListPrice{{ServicePricing: "legacy-v1", DisplayName: "Legacy"}}
	got := SummarizePublicPrices(pl, PriceFilter{})
	if got.Sections[0].Items[0].Item != "egress" || got.Sections[0].Items[0].Name != "Egress data" || got.Hidden[0].Item != "" {
		t.Errorf("got %+v", got)
	}
}
