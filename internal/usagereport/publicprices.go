// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"context"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The public price list is the PriceList named "public": the default
// Offer's prices, laid out as the pricing page shows them. datumctl and the
// assistant read it as the person asking, show it with --public and
// list_public_prices, and compare an account's prices with it. Every figure
// shown is a display string from its status, so every reader writes a price
// the same way.

// GetPriceList reads a PriceList by name at the platform scope. A missing
// list is an *APIError with Status 404; callers decide what that means.
// Readers only ever pass billingv1alpha1.PublicPriceListName: other lists
// are staff previews.
func (c *Client) GetPriceList(ctx context.Context, name string) (*billingv1alpha1.PriceList, error) {
	var out billingv1alpha1.PriceList
	path := "/apis/billing.miloapis.com/v1alpha1/pricelists/" + url.PathEscape(name)
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PublicPriceList is the public price list as datumctl and the assistant
// show it: the pricing page's sections and items in order, with every price
// exactly.
type PublicPriceList struct {
	// ResolvedAt is when the list's prices or layout last changed (RFC 3339).
	ResolvedAt string               `json:"resolvedAt,omitempty"`
	Sections   []PublicPriceSection `json:"sections"`
	// Hidden are prices left off the pricing page but billed.
	Hidden []PublicPriceItem `json:"hidden,omitempty"`
	// UnlistedPrices counts billed prices that aren't on the list yet. Set
	// only while the list says it is incomplete.
	UnlistedPrices int `json:"unlistedPrices,omitempty"`
}

// PublicPriceSection is one section of the pricing page.
type PublicPriceSection struct {
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	Items       []PublicPriceItem `json:"items"`
}

// PublicPriceItem is one item on the pricing page, or one hidden price.
type PublicPriceItem struct {
	// Name is the item's title, or a hidden price's display name.
	Name string `json:"name"`
	// Item is the item's key on the price list, e.g. "egress": what
	// datumctl billing estimate and estimate_cost take to name its usage.
	// Empty for a hidden price, which is named by its meter.
	Item        string `json:"item,omitempty"`
	Description string `json:"description,omitempty"`
	Badge       string `json:"badge,omitempty"`
	// Kind is Priced, Announced or Free; empty for a hidden price.
	Kind string `json:"kind,omitempty"`
	// Display is the price as the page writes it.
	Display string `json:"display"`
	// NotBilled marks an Announced item: its price isn't charged yet.
	NotBilled bool `json:"notBilled,omitempty"`
	// NotOnPage marks a hidden price: billed, but not on the pricing page.
	NotOnPage     bool   `json:"notOnPage,omitempty"`
	ContactUsNote string `json:"contactUsNote,omitempty"`

	// The exact price, for a Priced item or a hidden price. Absent for Free
	// and Announced items.
	Service     string            `json:"service,omitempty"`
	Type        string            `json:"type,omitempty"`
	Meter       string            `json:"meter,omitempty"`
	Currency    string            `json:"currency,omitempty"`
	PricingUnit string            `json:"pricingUnit,omitempty"`
	Rates       []PublicPriceRate `json:"rates,omitempty"`
	// Amount is a fee's amount for one, as an exact decimal string.
	Amount   string `json:"amount,omitempty"`
	Quantity int32  `json:"quantity,omitempty"`
	Interval string `json:"interval,omitempty"`
	// DiscountPercent is the discount on the price today. The price is
	// before it.
	DiscountPercent int32 `json:"discountPercent,omitempty"`
	// PerHour is a per-second flat price again per hour.
	PerHour string `json:"perHour,omitempty"`
}

// PublicPriceRate is one usage rate, exactly and as written.
type PublicPriceRate struct {
	// For says which usage the rate is for, e.g. "region: eu" or
	// "Everything else".
	For string `json:"for,omitempty"`
	// Flat is a flat rate per pricing unit, as an exact decimal string.
	Flat    string            `json:"flat,omitempty"`
	Display string            `json:"display,omitempty"`
	PerHour string            `json:"perHour,omitempty"`
	Tiers   []PublicPriceTier `json:"tiers,omitempty"`
}

// PublicPriceTier is one graduated band, exactly and as written.
type PublicPriceTier struct {
	From    string `json:"from"`
	UpTo    string `json:"upTo,omitempty"`
	Rate    string `json:"rate"`
	Range   string `json:"range"`
	Display string `json:"display"`
	PerHour string `json:"perHour,omitempty"`
}

// SummarizePublicPrices lists a PriceList's sections, items and hidden
// prices in the page's order, narrowed by filter as an account's prices
// are. Display strings are copied from status; nothing is formatted here
// but the service's name.
func SummarizePublicPrices(pl *billingv1alpha1.PriceList, filter PriceFilter) PublicPriceList {
	out := PublicPriceList{Sections: []PublicPriceSection{}}
	if pl == nil {
		return out
	}
	status := pl.Status
	if status.ResolvedAt != nil && !status.ResolvedAt.IsZero() {
		out.ResolvedAt = status.ResolvedAt.UTC().Format(time.RFC3339)
	}
	for _, section := range status.Sections {
		s := PublicPriceSection{Title: section.Title, Description: section.Description, Items: []PublicPriceItem{}}
		for _, item := range section.Items {
			if p := publicItem(item); filter.matchesPublic(p) {
				s.Items = append(s.Items, p)
			}
		}
		if len(s.Items) > 0 {
			out.Sections = append(out.Sections, s)
		}
	}
	for _, price := range status.HiddenPrices {
		p := PublicPriceItem{Name: label(price.DisplayName, price.ServicePricing), NotOnPage: true}
		withPrice(&p, price)
		p.Display = price.Display
		if filter.matchesPublic(p) {
			out.Hidden = append(out.Hidden, p)
		}
	}
	if apimeta.IsStatusConditionFalse(status.Conditions, billingv1alpha1.PriceListConditionComplete) {
		out.UnlistedPrices = len(status.UnlistedPrices)
	}
	return out
}

func publicItem(item billingv1alpha1.PriceListItemStatus) PublicPriceItem {
	p := PublicPriceItem{
		Name:          item.Title,
		Item:          item.Name,
		Description:   item.Description,
		Badge:         item.Badge,
		Kind:          string(item.Kind),
		Display:       item.Display,
		NotBilled:     item.NotBilled,
		ContactUsNote: item.ContactUsNote,
	}
	if item.Price != nil {
		withPrice(&p, *item.Price)
	}
	return p
}

// withPrice copies a price's exact figures onto p.
func withPrice(p *PublicPriceItem, price billingv1alpha1.PriceListPrice) {
	p.Service = serviceLabel(price.ServiceRef)
	p.Type = string(price.ChargeType)
	p.Meter = price.Metric
	p.Currency = price.Currency
	p.PricingUnit = price.PricingUnit
	p.Amount = price.Amount
	p.Quantity = price.Quantity
	p.Interval = string(price.Interval)
	p.DiscountPercent = price.DiscountPercentage
	p.PerHour = price.PerHour
	for _, r := range price.Rates {
		rate := PublicPriceRate{For: r.For, Flat: r.Flat, Display: r.Display, PerHour: r.PerHour}
		// An item narrowed to one dimension value keeps only that rate,
		// which the price list doesn't label; say which value it is.
		if rate.For == "" && r.Match != nil {
			rate.For = r.Match.Dimension + ": " + r.Match.Value
		}
		for _, t := range r.Tiers {
			rate.Tiers = append(rate.Tiers, PublicPriceTier{
				From: t.From, UpTo: t.UpTo, Rate: t.Rate, Range: t.Range, Display: t.Display, PerHour: t.PerHour,
			})
		}
		p.Rates = append(p.Rates, rate)
	}
}

// matchesPublic is matches for a public item. Free and Announced items have
// no type, so --type leaves them out.
func (f PriceFilter) matchesPublic(p PublicPriceItem) bool {
	if f.Type != "" && p.Type == "" {
		return false
	}
	return f.match(p.Type, p.Name, p.Service, p.Meter)
}

// StandardPrice is the public price for the same meter or fee as one of the
// account's, written as the price list writes it. It's given only where
// the rates, tiers or fee differ.
type StandardPrice struct {
	// Price is a flat rate or a fee, e.g. "$0.05 per GB" or "$1,200 / month".
	Price   string      `json:"price,omitempty"`
	PerHour string      `json:"perHour,omitempty"`
	Tiers   []PriceTier `json:"tiers,omitempty"`
	// Rates are the per-dimension rates that differ, each with the usage
	// it's for.
	Rates []PriceRate `json:"rates,omitempty"`
}

// PublicPrices indexes a PriceList's status for comparing an account's
// prices with the standard ones. A nil *PublicPrices compares nothing.
type PublicPrices struct {
	byMeter          map[string]*publicUsage
	byServicePricing map[string]billingv1alpha1.PriceListPrice
}

// publicUsage is one meter's public rates, merged across every item and
// hidden price that shows them.
type publicUsage struct {
	currency, pricingUnit string
	rates                 map[billingv1alpha1.DimensionMatch]billingv1alpha1.PriceListRate
	// order is the rates' keys in the order the list gives them.
	order []billingv1alpha1.DimensionMatch
}

// defaultRate keys the rate without a match: a DimensionMatch always names a
// dimension, so the zero value can't collide with one.
var defaultRate = billingv1alpha1.DimensionMatch{}

func matchKey(m *billingv1alpha1.DimensionMatch) billingv1alpha1.DimensionMatch {
	if m == nil {
		return defaultRate
	}
	return *m
}

// NewPublicPrices indexes pl's priced items and hidden prices: usage prices
// by meter, fees by ServicePricing. Unlisted prices have no rates, and
// Announced and Free items no price, so they add nothing. Nil for a nil pl.
func NewPublicPrices(pl *billingv1alpha1.PriceList) *PublicPrices {
	if pl == nil {
		return nil
	}
	pp := &PublicPrices{
		byMeter:          map[string]*publicUsage{},
		byServicePricing: map[string]billingv1alpha1.PriceListPrice{},
	}
	for _, section := range pl.Status.Sections {
		for _, item := range section.Items {
			if item.Kind == billingv1alpha1.PriceListItemKindPriced && item.Price != nil {
				pp.add(*item.Price)
			}
		}
	}
	for _, price := range pl.Status.HiddenPrices {
		pp.add(price)
	}
	return pp
}

func (pp *PublicPrices) add(price billingv1alpha1.PriceListPrice) {
	switch price.ChargeType {
	case billingv1alpha1.ChargeTypeUsage:
		// Usage is matched by meter, so a usage price without one can't be.
		if price.Metric == "" {
			return
		}
		u := pp.byMeter[price.Metric]
		if u == nil {
			u = &publicUsage{
				currency: price.Currency, pricingUnit: price.PricingUnit,
				rates: map[billingv1alpha1.DimensionMatch]billingv1alpha1.PriceListRate{},
			}
			pp.byMeter[price.Metric] = u
		}
		// An item narrowed with price.match carries only that rate; one
		// showing the whole price, or a hidden price, carries them all.
		for _, r := range price.Rates {
			key := matchKey(r.Match)
			if _, seen := u.rates[key]; !seen {
				u.rates[key] = r
				u.order = append(u.order, key)
			}
		}
	case billingv1alpha1.ChargeTypeOneTime, billingv1alpha1.ChargeTypeRecurring:
		if _, seen := pp.byServicePricing[price.ServicePricing]; !seen {
			pp.byServicePricing[price.ServicePricing] = price
		}
	}
}

// standardUsage compares an account's usage price with the public price
// for its meter. compared is false when there was nothing to compare it
// with: no public price for the meter, a different currency or pricing
// unit, or no dimension value both sides price.
func (pp *PublicPrices) standardUsage(p billingv1alpha1.BillingAccountPrice) (standard *StandardPrice, compared bool) {
	if pp == nil || p.Metric == "" {
		return nil, false
	}
	pub := pp.byMeter[p.Metric]
	if pub == nil || !strings.EqualFold(pub.currency, p.Currency) || !strings.EqualFold(pub.pricingUnit, p.PricingUnit) {
		return nil, false
	}

	// Every dimension value either side prices, in the account's order,
	// then the public-only ones in the list's order.
	var keys []billingv1alpha1.DimensionMatch
	seen := map[billingv1alpha1.DimensionMatch]bool{}
	addKey := func(k billingv1alpha1.DimensionMatch) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	accountMatched := false
	for _, r := range p.Rates {
		accountMatched = accountMatched || r.Match != nil
		addKey(matchKey(r.Match))
	}
	publicMatched := false
	for _, k := range pub.order {
		publicMatched = publicMatched || k != defaultRate
		addKey(k)
	}
	addKey(defaultRate)

	var differ []billingv1alpha1.DimensionMatch
	for _, k := range keys {
		a, okA := accountRateFor(p.Rates, k)
		b, okP := pub.rateFor(k)
		// A value one side doesn't price (such as a rate the list leaves
		// unshown) is unknown, not different.
		if !okA || !okP {
			continue
		}
		compared = true
		if !sameRate(a, b) {
			differ = append(differ, k)
		}
	}
	if len(differ) == 0 {
		return nil, compared
	}

	if !accountMatched && !publicMatched {
		r, _ := pub.rateFor(defaultRate)
		s := &StandardPrice{}
		s.Price, s.PerHour, s.Tiers = publicRateDisplay(r)
		return s, true
	}
	s := &StandardPrice{}
	for _, k := range differ {
		r, _ := pub.rateFor(k)
		rate := PriceRate{For: "Everything else"}
		if k != defaultRate {
			rate.For = k.Dimension + ": " + k.Value
		}
		rate.Price, rate.PerHour, rate.Tiers = publicRateDisplay(r)
		s.Rates = append(s.Rates, rate)
	}
	return s, true
}

// rateFor is the public rate billing would apply to usage with dimension
// value k: the rate for k, else the rate for everything else.
func (u *publicUsage) rateFor(k billingv1alpha1.DimensionMatch) (billingv1alpha1.PriceListRate, bool) {
	if r, ok := u.rates[k]; ok {
		return r, true
	}
	r, ok := u.rates[defaultRate]
	return r, ok
}

// accountRateFor is the account's rate for dimension value k: the rate for
// k, else its first rate without a match.
func accountRateFor(rates []billingv1alpha1.PricingRate, k billingv1alpha1.DimensionMatch) (billingv1alpha1.PricingRate, bool) {
	if k != defaultRate {
		for _, r := range rates {
			if r.Match != nil && *r.Match == k {
				return r, true
			}
		}
	}
	for _, r := range rates {
		if r.Match == nil {
			return r, true
		}
	}
	return billingv1alpha1.PricingRate{}, false
}

// sameRate compares an account's rate with a public one exactly: a flat
// rate by value, tiers band by band. Flat and tiered always differ.
func sameRate(a billingv1alpha1.PricingRate, p billingv1alpha1.PriceListRate) bool {
	if (len(a.Tiered) > 0) != (len(p.Tiers) > 0) {
		return false
	}
	if len(a.Tiered) == 0 {
		return sameDecimal(a.Flat, p.Flat)
	}
	if len(a.Tiered) != len(p.Tiers) {
		return false
	}
	for i, band := range a.Tiered {
		if !sameDecimal(band.UpTo, p.Tiers[i].UpTo) || !sameDecimal(band.Rate, p.Tiers[i].Rate) {
			return false
		}
	}
	return true
}

// sameDecimal compares two decimal strings exactly, so "0.050" equals
// "0.05". Prices are never compared as floats. Strings that aren't numbers,
// such as the empty upTo of a last band, are compared as written.
func sameDecimal(a, b string) bool {
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	if !okX || !okY {
		return a == b
	}
	return x.Cmp(y) == 0
}

// publicRateDisplay is a public rate in the shape account prices use.
func publicRateDisplay(r billingv1alpha1.PriceListRate) (price, perHour string, tiers []PriceTier) {
	if len(r.Tiers) == 0 {
		return r.Display, r.PerHour, nil
	}
	for _, t := range r.Tiers {
		tiers = append(tiers, PriceTier{Range: t.Range, Price: t.Display, PerHour: t.PerHour})
	}
	return "", "", tiers
}

// standardFee compares a fee on the account's plan with the public fee of
// the same ServicePricing.
func (pp *PublicPrices) standardFee(p billingv1alpha1.BillingAccountPrice) (standard *StandardPrice, compared bool) {
	if pp == nil {
		return nil, false
	}
	pub, ok := pp.byServicePricing[p.Name]
	if !ok || !strings.EqualFold(pub.Currency, p.Currency) {
		return nil, false
	}
	same := pub.ChargeType == p.ChargeType &&
		sameDecimal(pub.Amount, p.Amount) &&
		max(pub.Quantity, 1) == max(p.Quantity, 1) &&
		pub.Interval == p.Interval &&
		strings.EqualFold(pub.PricingUnit, p.PricingUnit)
	if same {
		return nil, true
	}
	return &StandardPrice{Price: pub.Display}, true
}
