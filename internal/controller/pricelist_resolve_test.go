// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// meter is a test meter's full name.
func meter(name string) string { return "networking.datumapis.com/" + name }

func offerUsagePricing(name, display, metric, unit string, rates ...billingv1alpha1.PricingRate) billingv1alpha1.ServicePricingSnapshot {
	return billingv1alpha1.ServicePricingSnapshot{
		Name:     name,
		Discount: &billingv1alpha1.Discount{Percentage: 100},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeUsage, ServiceRef: "networking.datumapis.com",
			Currency: "USD", DisplayName: display, Metric: meter(metric),
			PricingUnit: unit, Rates: rates,
		},
	}
}

// publicOffer is an example default Offer, with made-up rates: tiered
// egress, flat requests and vCPU, a per-region rate, model tokens that are
// left off the page, and a monthly fee.
func publicOffer() *billingv1alpha1.Offer {
	return &billingv1alpha1.Offer{
		Spec: billingv1alpha1.OfferSpec{
			LaunchStage: billingv1alpha1.OfferLaunchStageGA,
			ServicePricings: []billingv1alpha1.ServicePricingSnapshot{
				offerUsagePricing("egress-v1", "Egress data", "egress", "GB", billingv1alpha1.PricingRate{Tiered: []billingv1alpha1.PricingTierBand{
					{UpTo: "100", Rate: "0"}, {UpTo: "1024", Rate: "0.08"}, {UpTo: "10240", Rate: "0.06"}, {Rate: "0.04"},
				}}),
				offerUsagePricing("api-requests-v1", "API requests", "api-requests", "request", billingv1alpha1.PricingRate{Flat: "0.000002"}),
				offerUsagePricing("vcpu-v1", "vCPU", "vcpu", "vcpu-hour", billingv1alpha1.PricingRate{Flat: "0.04"}),
				offerUsagePricing("memory-v1", "Memory", "memory", "gib-hour",
					billingv1alpha1.PricingRate{Match: &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "eu"}, Flat: "0.015"},
					billingv1alpha1.PricingRate{Flat: "0.01"}),
				offerUsagePricing("model-tokens-v1", "Model tokens", "model-tokens", "token", billingv1alpha1.PricingRate{Flat: "0.000005"}),
				offerUsagePricing("public-ipv4-v1", "Public IPv4", "public-ipv4", "ip-hour", billingv1alpha1.PricingRate{Flat: "0.01"}),
				{
					Name: "support",
					Spec: billingv1alpha1.ServicePricingSpec{
						ChargeType: billingv1alpha1.ChargeTypeRecurring, Currency: "USD", DisplayName: "Support",
						Amount: "500", Interval: billingv1alpha1.ChargeIntervalMonthly,
					},
				},
			},
		},
	}
}

func byMetric(name string) billingv1alpha1.PriceListPriceSelector {
	return billingv1alpha1.PriceListPriceSelector{Metric: meter(name)}
}

func byServicePricing(name string) billingv1alpha1.PriceListPriceSelector {
	return billingv1alpha1.PriceListPriceSelector{ServicePricing: name}
}

func pricedItem(name string, sel billingv1alpha1.PriceListPriceSelector) billingv1alpha1.PriceListItem {
	return billingv1alpha1.PriceListItem{
		Name: name, Kind: billingv1alpha1.PriceListItemKindPriced, Title: name,
		Price: &billingv1alpha1.PriceListPriceRef{PriceListPriceSelector: sel},
	}
}

func findItem(t *testing.T, r resolvedPriceList, name string) billingv1alpha1.PriceListItemStatus {
	t.Helper()
	for _, s := range r.Sections {
		for _, it := range s.Items {
			if it.Name == name {
				return it
			}
		}
	}
	t.Fatalf("item %q not in resolved list; left off: %+v", name, r.ItemsWithoutPrice)
	return billingv1alpha1.PriceListItemStatus{}
}

func withoutPrice(t *testing.T, r resolvedPriceList, item, reasonHas string) {
	t.Helper()
	for _, it := range r.ItemsWithoutPrice {
		if it.Item == item {
			if !strings.Contains(it.Reason, reasonHas) {
				t.Errorf("%s left off because %q, want it to say %q", item, it.Reason, reasonHas)
			}
			return
		}
	}
	t.Errorf("%s isn't in itemsWithoutPrice: %+v", item, r.ItemsWithoutPrice)
}

func TestResolvePriceListTiers(t *testing.T) {
	egress := pricedItem("egress", byMetric("egress"))
	egress.ContactUsAbove = "102400"
	spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
		{Name: "network", Title: "Networking", Items: []billingv1alpha1.PriceListItem{egress}},
	}}

	item := findItem(t, resolvePriceList(spec, publicOffer()), "egress")

	if item.Price == nil || len(item.Price.Rates) != 1 {
		t.Fatalf("want one tiered rate, got %+v", item.Price)
	}
	want := []billingv1alpha1.PriceListTier{
		{From: "0", UpTo: "100", Rate: "0", Range: "0 – 100 GB", Display: "Free"},
		{From: "100", UpTo: "1024", Rate: "0.08", Range: "100 GB – 1 TB", Display: "$0.08 per GB"},
		{From: "1024", UpTo: "10240", Rate: "0.06", Range: "1 – 10 TB", Display: "$0.06 per GB"},
		{From: "10240", Rate: "0.04", Range: "10 TB+", Display: "$0.04 per GB"},
	}
	if got := item.Price.Rates[0].Tiers; !reflect.DeepEqual(got, want) {
		t.Errorf("tiers:\n got %+v\nwant %+v", got, want)
	}
	if item.Display != "From $0.04 per GB" {
		t.Errorf("display = %q", item.Display)
	}
	// "Contact us" is wording: the last tier keeps its rate.
	if item.ContactUsAbove != "102400" || item.ContactUsNote != "Above 100 TB a month: contact us for volume pricing." {
		t.Errorf("contact us = %q, %q", item.ContactUsAbove, item.ContactUsNote)
	}
	if item.Price.Currency != "USD" || item.Price.DiscountPercentage != 100 || item.Price.Metric != meter("egress") {
		t.Errorf("currency %q, discount %d, metric %q", item.Price.Currency, item.Price.DiscountPercentage, item.Price.Metric)
	}
}

func TestResolvePriceListFlatAndFees(t *testing.T) {
	spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
		{Name: "hosted", Title: "Compute", Items: []billingv1alpha1.PriceListItem{
			pricedItem("api-requests", byMetric("api-requests")),
			pricedItem("vcpu", byMetric("vcpu")),
			pricedItem("support", byServicePricing("support")),
		}},
	}}
	r := resolvePriceList(spec, publicOffer())

	tests := []struct{ item, display, flat string }{
		{"api-requests", "$2.00 per million requests", "0.000002"},
		{"vcpu", "$0.04 per vCPU per hour", "0.04"},
		{"support", "$500 / month", ""},
	}
	for _, tt := range tests {
		it := findItem(t, r, tt.item)
		if it.Display != tt.display || it.Price.Display != tt.display {
			t.Errorf("%s display = %q / %q, want %q", tt.item, it.Display, it.Price.Display, tt.display)
		}
		if tt.flat != "" && it.Price.Rates[0].Flat != tt.flat {
			t.Errorf("%s flat = %q, want exact %q", tt.item, it.Price.Rates[0].Flat, tt.flat)
		}
	}
	if fee := findItem(t, r, "support").Price; fee.Amount != "500" || fee.Quantity != 1 || fee.Interval != billingv1alpha1.ChargeIntervalMonthly {
		t.Errorf("fee = %+v", fee)
	}
}

func TestResolvePriceListMatch(t *testing.T) {
	all := pricedItem("memory", byMetric("memory"))
	eu := pricedItem("memory-eu", byMetric("memory"))
	eu.Price.Match = &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "eu"}
	asia := pricedItem("memory-asia", byMetric("memory"))
	asia.Price.Match = &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "asia"}
	spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
		{Name: "hosted", Title: "Hosted", Items: []billingv1alpha1.PriceListItem{all, eu, asia}},
	}}
	r := resolvePriceList(spec, publicOffer())

	if got := findItem(t, r, "memory"); got.Display != "Varies by region" || len(got.Price.Rates) != 2 ||
		got.Price.Rates[0].For != "region: eu" || got.Price.Rates[1].For != "Everything else" {
		t.Errorf("memory = %q %+v", got.Display, got.Price.Rates)
	}
	if got := findItem(t, r, "memory-eu"); got.Display != "$0.015 per GiB per hour" || len(got.Price.Rates) != 1 {
		t.Errorf("memory-eu = %q %+v", got.Display, got.Price.Rates)
	}
	// The Offer has no asia rate: the item is left off, not shown without a price.
	withoutPrice(t, r, "memory-asia", "no rate for region: asia")
}

// Items showing a price only for some dimension values leave its other
// rates billed but off the page, so the price stays unlisted until every
// rate is shown.
func TestResolvePriceListPartlyShownPrice(t *testing.T) {
	us := &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "us"}
	eu := &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "eu"}
	offer := &billingv1alpha1.Offer{Spec: billingv1alpha1.OfferSpec{
		LaunchStage: billingv1alpha1.OfferLaunchStageGA,
		ServicePricings: []billingv1alpha1.ServicePricingSnapshot{
			offerUsagePricing("memory-v1", "Memory", "memory", "gib-hour",
				billingv1alpha1.PricingRate{Match: us, Flat: "0.012"},
				billingv1alpha1.PricingRate{Match: eu, Flat: "0.015"},
				billingv1alpha1.PricingRate{Flat: "0.01"}),
		},
	}}
	item := func(name string, m *billingv1alpha1.DimensionMatch) billingv1alpha1.PriceListItem {
		it := pricedItem(name, byMetric("memory"))
		it.Price.Match = m
		return it
	}

	tests := []struct {
		name  string
		items []billingv1alpha1.PriceListItem
		want  []billingv1alpha1.PriceListUnshownRate // nil: the price isn't unlisted
	}{
		{"one region", []billingv1alpha1.PriceListItem{item("memory-eu", eu)},
			[]billingv1alpha1.PriceListUnshownRate{{Match: us}, {}}},
		{"every region, not the rest", []billingv1alpha1.PriceListItem{item("memory-us", us), item("memory-eu", eu)},
			[]billingv1alpha1.PriceListUnshownRate{{}}},
		{"one region and the whole price", []billingv1alpha1.PriceListItem{item("memory-eu", eu), item("memory", nil)}, nil},
		{"the whole price", []billingv1alpha1.PriceListItem{item("memory", nil)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
				{Name: "hosted", Title: "Hosted", Items: tt.items},
			}}
			r := resolvePriceList(spec, offer)

			if tt.want == nil {
				if len(r.UnlistedPrices) != 0 {
					t.Errorf("unlisted = %+v, want none", r.UnlistedPrices)
				}
				return
			}
			if len(r.UnlistedPrices) != 1 || r.UnlistedPrices[0].ServicePricing != "memory-v1" ||
				!reflect.DeepEqual(r.UnlistedPrices[0].UnshownRates, tt.want) {
				t.Fatalf("unlisted = %+v, want memory-v1 with unshown rates %+v", r.UnlistedPrices, tt.want)
			}
			// The shown items are still on the page.
			if len(r.Sections[0].Items) != len(tt.items) {
				t.Errorf("items = %+v", r.Sections[0].Items)
			}
		})
	}

	t.Run("message names the missing rates", func(t *testing.T) {
		spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
			{Name: "hosted", Title: "Hosted", Items: []billingv1alpha1.PriceListItem{item("memory-eu", eu)}},
		}}
		c := completeCondition(resolvePriceList(spec, offer), 1)
		want := meter("memory") + " (no item shows its rate for region: us, every other value)"
		if c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, want) {
			t.Errorf("complete = %s %q, want it to say %q", c.Status, c.Message, want)
		}
	})
}

func TestResolvePriceListPlacement(t *testing.T) {
	ingress := billingv1alpha1.PriceListItem{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress"}
	logs := billingv1alpha1.PriceListItem{Name: "audit-logs", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Audit logs", FreeLabel: "Always free"}
	backups := billingv1alpha1.PriceListItem{Name: "backups", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "Backups",
		AnnouncedPrice: "$0.25 per GB per month", Badge: "Soon"}
	spec := billingv1alpha1.PriceListSpec{
		Sections: []billingv1alpha1.PriceListSection{
			{Name: "network", Title: "Networking", Items: []billingv1alpha1.PriceListItem{
				pricedItem("egress", byMetric("egress")), ingress, backups, pricedItem("tunnels", byMetric("tunnels")),
			}},
			{Name: "hosted", Title: "Compute", Items: []billingv1alpha1.PriceListItem{
				pricedItem("vcpu", byMetric("vcpu")), logs,
			}},
		},
		HiddenPrices: []billingv1alpha1.PriceListPriceSelector{byMetric("model-tokens"), byMetric("not-in-offer")},
	}
	r := resolvePriceList(spec, publicOffer())

	if got := findItem(t, r, "ingress"); got.Display != "Free" || got.Price != nil {
		t.Errorf("ingress = %+v", got)
	}
	if got := findItem(t, r, "audit-logs"); got.Display != "Always free" {
		t.Errorf("audit logs = %q", got.Display)
	}
	if got := findItem(t, r, "backups"); got.Display != "$0.25 per GB per month" || !got.NotBilled || got.Badge != "Soon" {
		t.Errorf("backups = %+v", got)
	}
	withoutPrice(t, r, "tunnels", "no price for metric "+meter("tunnels"))
	// A hidden price stays in the list; one the Offer lacks is ignored.
	if len(r.HiddenPrices) != 1 || r.HiddenPrices[0].ServicePricing != "model-tokens-v1" ||
		r.HiddenPrices[0].Display != "$5.00 per million tokens" {
		t.Errorf("hidden = %+v", r.HiddenPrices)
	}
	want := []billingv1alpha1.PriceListUnlistedPrice{
		{Metric: meter("api-requests"), ServicePricing: "api-requests-v1", DisplayName: "API requests"},
		{Metric: meter("memory"), ServicePricing: "memory-v1", DisplayName: "Memory"},
		{Metric: meter("public-ipv4"), ServicePricing: "public-ipv4-v1", DisplayName: "Public IPv4"},
		{ServicePricing: "support", DisplayName: "Support"},
	}
	if !reflect.DeepEqual(r.UnlistedPrices, want) {
		t.Errorf("unlisted:\n got %+v\nwant %+v", r.UnlistedPrices, want)
	}
	// Sections keep their order, and items theirs, minus the one without a price.
	if len(r.Sections) != 2 || r.Sections[0].Name != "network" || len(r.Sections[0].Items) != 3 ||
		r.Sections[0].Items[0].Name != "egress" || r.Sections[0].Items[2].Name != "backups" {
		t.Errorf("sections = %+v", r.Sections)
	}
}

// A price change is a new ServicePricing in a new Offer. Items and hidden
// prices named by meter follow it without an edit.
func TestResolvePriceListFollowsAPriceChange(t *testing.T) {
	spec := billingv1alpha1.PriceListSpec{
		Sections: []billingv1alpha1.PriceListSection{
			{Name: "hosted", Title: "Compute", Items: []billingv1alpha1.PriceListItem{
				pricedItem("vcpu", byMetric("vcpu")),
			}},
		},
		HiddenPrices: []billingv1alpha1.PriceListPriceSelector{byMetric("model-tokens")},
	}
	v2 := &billingv1alpha1.Offer{Spec: billingv1alpha1.OfferSpec{
		LaunchStage: billingv1alpha1.OfferLaunchStageGA,
		ServicePricings: []billingv1alpha1.ServicePricingSnapshot{
			offerUsagePricing("vcpu-v2", "vCPU", "vcpu", "vcpu-hour", billingv1alpha1.PricingRate{Flat: "0.06"}),
			offerUsagePricing("model-tokens-v2", "Model tokens", "model-tokens", "token", billingv1alpha1.PricingRate{Flat: "0.000006"}),
		},
	}}

	r := resolvePriceList(spec, v2)

	vcpu := findItem(t, r, "vcpu")
	if vcpu.Price.ServicePricing != "vcpu-v2" || vcpu.Display != "$0.06 per vCPU per hour" {
		t.Errorf("vcpu = %s, %q", vcpu.Price.ServicePricing, vcpu.Display)
	}
	if len(r.HiddenPrices) != 1 || r.HiddenPrices[0].ServicePricing != "model-tokens-v2" {
		t.Errorf("hidden = %+v", r.HiddenPrices)
	}
	if len(r.UnlistedPrices) != 0 || len(r.ItemsWithoutPrice) != 0 {
		t.Errorf("unlisted %+v, without price %+v", r.UnlistedPrices, r.ItemsWithoutPrice)
	}
}

// An Offer published before Offers had to price each meter once may price
// one twice. The item isn't shown with either price: billing can't tell
// which applies either.
func TestResolvePriceListMeterPricedTwice(t *testing.T) {
	offer := publicOffer()
	offer.Spec.ServicePricings = append(offer.Spec.ServicePricings,
		offerUsagePricing("vcpu-promo", "vCPU", "vcpu", "vcpu-hour", billingv1alpha1.PricingRate{Flat: "0.04"}))
	spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
		{Name: "hosted", Title: "Compute", Items: []billingv1alpha1.PriceListItem{pricedItem("vcpu", byMetric("vcpu"))}},
	}}

	r := resolvePriceList(spec, offer)

	withoutPrice(t, r, "vcpu", "prices metric "+meter("vcpu")+" more than once (vcpu-v1, vcpu-promo)")
}

// A usage price named by its ServicePricing name would drop off the page at
// the next price change, so it isn't shown: the reason says to name the
// meter.
func TestResolvePriceListUsageNamedByServicePricing(t *testing.T) {
	spec := billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
		{Name: "hosted", Title: "Compute", Items: []billingv1alpha1.PriceListItem{
			pricedItem("vcpu", byServicePricing("vcpu-v1")),
			pricedItem("gone", byServicePricing("not-in-offer")),
		}},
	}}

	r := resolvePriceList(spec, publicOffer())

	withoutPrice(t, r, "vcpu", "vcpu-v1 is a usage price: name its metric "+meter("vcpu")+" instead")
	withoutPrice(t, r, "gone", "no price named not-in-offer")
}
