// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"fmt"
	"sort"
	"strings"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
	"go.miloapis.com/billing/internal/validation"
)

// resolvedPriceList is a price list's layout with an Offer's prices filled
// in: everything PriceList.status holds apart from its bookkeeping.
type resolvedPriceList struct {
	Sections          []billingv1alpha1.PriceListSectionStatus
	HiddenPrices      []billingv1alpha1.PriceListPrice
	UnlistedPrices    []billingv1alpha1.PriceListUnlistedPrice
	ItemsWithoutPrice []billingv1alpha1.PriceListItemWithoutPrice
}

// defaultFreeLabel is how a Free item is written when it doesn't say.
const defaultFreeLabel = "Free"

// offerPrices finds an Offer's prices the way a price list names them: a
// usage price by its meter, a fee by its ServicePricing name.
type offerPrices struct {
	byName   map[string]billingv1alpha1.ServicePricingSnapshot
	byMetric map[string][]billingv1alpha1.ServicePricingSnapshot
	order    []string
}

func newOfferPrices(offer *billingv1alpha1.Offer) offerPrices {
	p := offerPrices{
		byName:   map[string]billingv1alpha1.ServicePricingSnapshot{},
		byMetric: map[string][]billingv1alpha1.ServicePricingSnapshot{},
	}
	for _, sp := range offer.Spec.ServicePricings {
		p.byName[sp.Name] = sp
		p.order = append(p.order, sp.Name)
		if metric := usageMetric(sp); metric != "" {
			p.byMetric[metric] = append(p.byMetric[metric], sp)
		}
	}
	return p
}

// usageMetric is the meter a usage price bills, or empty for a fee or a
// usage price that names no meter.
func usageMetric(sp billingv1alpha1.ServicePricingSnapshot) string {
	if sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
		return ""
	}
	return sp.Spec.Metric
}

// find is the price sel names, or why there's none. An Offer prices each
// meter once (the Offer controller won't publish one that doesn't), but an
// Offer published before that rule may price one twice; then nothing is
// guessed.
func (p offerPrices) find(sel billingv1alpha1.PriceListPriceSelector) (billingv1alpha1.ServicePricingSnapshot, string) {
	if sel.Metric != "" {
		found := p.byMetric[sel.Metric]
		switch len(found) {
		case 0:
			return billingv1alpha1.ServicePricingSnapshot{}, "the default Offer has no price for metric " + sel.Metric
		case 1:
			return found[0], ""
		}
		names := make([]string, 0, len(found))
		for _, sp := range found {
			names = append(names, sp.Name)
		}
		return billingv1alpha1.ServicePricingSnapshot{}, fmt.Sprintf(
			"the default Offer prices metric %s more than once (%s)", sel.Metric, strings.Join(names, ", "))
	}

	sp, ok := p.byName[sel.ServicePricing]
	if !ok {
		return billingv1alpha1.ServicePricingSnapshot{}, "the default Offer has no price named " + sel.ServicePricing
	}
	if metric := usageMetric(sp); metric != "" {
		// Named this way, the item would drop off the page at the next
		// price change, which is a new ServicePricing.
		return billingv1alpha1.ServicePricingSnapshot{}, fmt.Sprintf(
			"%s is a usage price: name its metric %s instead", sel.ServicePricing, metric)
	}
	return sp, ""
}

// resolvePriceList applies offer's prices to the layout in spec. The Offer
// alone decides what a price is; spec decides only what's shown. A Priced
// item whose price can't be shown is left out and listed in
// ItemsWithoutPrice with why, so the page never shows an item without its
// price or a price we no longer bill. A price in the Offer that no item
// shows and that isn't hidden is listed in UnlistedPrices.
func resolvePriceList(spec billingv1alpha1.PriceListSpec, offer *billingv1alpha1.Offer) resolvedPriceList {
	prices := newOfferPrices(offer)

	var out resolvedPriceList
	// shown records the prices an item shows whole; shownRates, the rates
	// items show of a price only for some dimension values.
	shown := map[string]bool{}
	shownRates := map[string]map[billingv1alpha1.DimensionMatch]bool{}
	for _, section := range spec.Sections {
		resolved := billingv1alpha1.PriceListSectionStatus{
			Name: section.Name, Title: section.Title, Description: section.Description,
		}
		for _, item := range section.Items {
			status, reason := resolveItem(item, prices)
			if reason != "" {
				out.ItemsWithoutPrice = append(out.ItemsWithoutPrice,
					billingv1alpha1.PriceListItemWithoutPrice{Item: item.Name, Reason: reason})
				continue
			}
			if status.Price != nil {
				name := status.Price.ServicePricing
				if m := item.Price.Match; m != nil {
					if shownRates[name] == nil {
						shownRates[name] = map[billingv1alpha1.DimensionMatch]bool{}
					}
					shownRates[name][*m] = true
				} else {
					shown[name] = true
				}
			}
			resolved.Items = append(resolved.Items, status)
		}
		out.Sections = append(out.Sections, resolved)
	}

	hidden := map[string]bool{}
	for _, sel := range spec.HiddenPrices {
		// A hidden price the Offer no longer has is simply not there.
		sp, reason := prices.find(sel)
		if reason != "" || hidden[sp.Name] {
			continue
		}
		hidden[sp.Name] = true
		if !shown[sp.Name] && shownRates[sp.Name] == nil {
			out.HiddenPrices = append(out.HiddenPrices, priceListPrice(sp, nil))
		}
	}

	for _, name := range prices.order {
		if shown[name] || hidden[name] {
			continue
		}
		sp := prices.byName[name]
		var unshown []billingv1alpha1.PriceListUnshownRate
		if covered := shownRates[name]; covered != nil {
			unshown = unshownRates(sp, covered)
			if len(unshown) == 0 {
				continue
			}
		}
		out.UnlistedPrices = append(out.UnlistedPrices, billingv1alpha1.PriceListUnlistedPrice{
			Metric: usageMetric(sp), ServicePricing: sp.Name, DisplayName: sp.Spec.DisplayName,
			UnshownRates: unshown,
		})
	}
	sort.Slice(out.UnlistedPrices, func(i, j int) bool {
		return out.UnlistedPrices[i].ServicePricing < out.UnlistedPrices[j].ServicePricing
	})
	sort.Slice(out.ItemsWithoutPrice, func(i, j int) bool {
		return out.ItemsWithoutPrice[i].Item < out.ItemsWithoutPrice[j].Item
	})
	return out
}

// resolveItem is item as it's shown, or why a Priced item's price can't be.
func resolveItem(item billingv1alpha1.PriceListItem, prices offerPrices) (billingv1alpha1.PriceListItemStatus, string) {
	status := billingv1alpha1.PriceListItemStatus{
		Name: item.Name, Kind: item.Kind, Title: item.Title,
		Description: item.Description, Tooltip: item.Tooltip, Badge: item.Badge,
	}

	switch item.Kind {
	case billingv1alpha1.PriceListItemKindFree:
		status.Display = item.FreeLabel
		if status.Display == "" {
			status.Display = defaultFreeLabel
		}
		return status, ""

	case billingv1alpha1.PriceListItemKindAnnounced:
		status.Display = item.AnnouncedPrice
		status.NotBilled = true
		return status, ""
	}

	if item.Price == nil {
		return status, "the item names no price"
	}
	sp, reason := prices.find(item.Price.PriceListPriceSelector)
	if reason != "" {
		return status, reason
	}
	price := priceListPrice(sp, item.Price.Match)
	if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage && len(price.Rates) == 0 {
		m := item.Price.Match
		return status, fmt.Sprintf("the price %s has no rate for %s: %s", sp.Name, m.Dimension, m.Value)
	}
	status.Price = &price
	status.Display = item.PriceDisplay
	if status.Display == "" {
		status.Display = itemDisplay(price)
	}
	if item.ContactUsAbove != "" {
		status.ContactUsAbove = item.ContactUsAbove
		status.ContactUsNote = "Above " + usagereport.QuantityDisplay(item.ContactUsAbove, price.PricingUnit) +
			" a month: contact us for volume pricing."
	}
	return status, ""
}

// unshownRates are sp's rates that no item shows, given the dimension values
// items show it for. A rate without a match applies to every other value, so
// only an item showing the whole price shows it.
func unshownRates(sp billingv1alpha1.ServicePricingSnapshot, covered map[billingv1alpha1.DimensionMatch]bool) []billingv1alpha1.PriceListUnshownRate {
	var unshown []billingv1alpha1.PriceListUnshownRate
	for _, r := range sp.Spec.Rates {
		if r.Match != nil && covered[*r.Match] {
			continue
		}
		var m *billingv1alpha1.DimensionMatch
		if r.Match != nil {
			mm := *r.Match
			m = &mm
		}
		unshown = append(unshown, billingv1alpha1.PriceListUnshownRate{Match: m})
	}
	return unshown
}

// priceListPrice copies a snapshot's price exactly and writes it for
// people. With match set, only the rate for that dimension value is kept.
func priceListPrice(sp billingv1alpha1.ServicePricingSnapshot, match *billingv1alpha1.DimensionMatch) billingv1alpha1.PriceListPrice {
	spec := sp.Spec
	price := billingv1alpha1.PriceListPrice{
		ServicePricing: sp.Name,
		DisplayName:    spec.DisplayName,
		ServiceRef:     spec.ServiceRef,
		ChargeType:     spec.ChargeType,
		Currency:       spec.Currency,
		PricingUnit:    spec.PricingUnit,
	}
	if sp.Discount != nil {
		price.DiscountPercentage = sp.Discount.Percentage
	}

	switch spec.ChargeType {
	case billingv1alpha1.ChargeTypeUsage:
		price.Metric = spec.Metric
		matched := false
		for _, r := range spec.Rates {
			matched = matched || r.Match != nil
		}
		for _, r := range spec.Rates {
			if match != nil && (r.Match == nil || *r.Match != *match) {
				continue
			}
			price.Rates = append(price.Rates, priceListRate(r, matched && match == nil, spec))
		}
		if len(price.Rates) == 1 && price.Rates[0].Flat != "" {
			price.Display, price.PerHour = price.Rates[0].Display, price.Rates[0].PerHour
		}

	case billingv1alpha1.ChargeTypeOneTime, billingv1alpha1.ChargeTypeRecurring:
		price.Amount = spec.Amount
		price.Quantity = validation.SnapshotQuantity(sp)
		if spec.ChargeType == billingv1alpha1.ChargeTypeRecurring {
			price.Interval = spec.Interval
		}
		price.Display = usagereport.FeeDisplay(billingv1alpha1.BillingAccountPrice{
			Name: sp.Name, ChargeType: spec.ChargeType, Currency: spec.Currency, PricingUnit: spec.PricingUnit,
			Amount: price.Amount, Quantity: price.Quantity, Interval: price.Interval,
		})
	}
	return price
}

// priceListRate copies one rate. labelled says the pricing has rates per
// dimension value, so each rate says which usage it's for.
func priceListRate(r billingv1alpha1.PricingRate, labelled bool, spec billingv1alpha1.ServicePricingSpec) billingv1alpha1.PriceListRate {
	rate := billingv1alpha1.PriceListRate{}
	if r.Match != nil {
		m := *r.Match
		rate.Match = &m
	}
	if labelled {
		rate.For = "Everything else"
		if r.Match != nil {
			rate.For = r.Match.Dimension + ": " + r.Match.Value
		}
	}
	if len(r.Tiered) == 0 {
		rate.Flat = r.Flat
		rate.Display, rate.PerHour = usagereport.RateDisplay(r.Flat, spec.PricingUnit, spec.Currency)
		return rate
	}
	from := "0"
	for i, band := range r.Tiered {
		tier := billingv1alpha1.PriceListTier{
			From:  from,
			UpTo:  band.UpTo,
			Rate:  band.Rate,
			Range: usagereport.TierRangeDisplay(from, band.UpTo, i == 0, spec.PricingUnit),
		}
		tier.Display, tier.PerHour = usagereport.RateDisplay(band.Rate, spec.PricingUnit, spec.Currency)
		rate.Tiers = append(rate.Tiers, tier)
		from = band.UpTo
	}
	return rate
}

// itemDisplay is a price in a few words for its row: the price itself when
// it's flat or a fee, "From <lowest rate>" when it's tiered, and "Varies by
// <dimension>" when it has a rate per dimension value. Readers show tiers
// and rates in full beside it.
func itemDisplay(price billingv1alpha1.PriceListPrice) string {
	if price.Display != "" {
		return price.Display
	}
	if len(price.Rates) > 1 {
		for _, r := range price.Rates {
			if r.Match != nil {
				return "Varies by " + r.Match.Dimension
			}
		}
	}
	if len(price.Rates) == 0 || len(price.Rates[0].Tiers) == 0 {
		return ""
	}
	lowest := ""
	var lowestValue float64
	for _, t := range price.Rates[0].Tiers {
		v := usagereport.ParseDecimal(t.Rate)
		if v > 0 && (lowest == "" || v < lowestValue) {
			lowest, lowestValue = t.Display, v
		}
	}
	if lowest == "" {
		return defaultFreeLabel
	}
	return "From " + lowest
}
