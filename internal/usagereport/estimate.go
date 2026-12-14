// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"

	apimeta "k8s.io/apimachinery/pkg/api/meta"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// An estimate applies an Offer's prices to expected usage for a month. The
// calculator is shared by datumctl, Patch and the billing plugin, so the
// three always agree.
//
// It prices usage the way an invoice line does (OpenMeter's rating engine):
// every tier's amount is worked out exactly and rounded to the cent, half
// away from zero, and a percentage discount is taken off each tier as that
// percentage of the tier's rounded amount, rounded the same way. A line is
// the sum of its tiers and the total the sum of its lines, so everything
// adds up. Rates are never rounded.

// EstimateUsage is one kind of usage to price for a month.
type EstimateUsage struct {
	// Item names the usage: a meter name, a public price list item's key
	// ("egress") or title ("Egress data"), or a usage price's
	// ServicePricing name.
	Item string `json:"item"`
	// Dimensions pick the rate on a price that varies by dimension, e.g.
	// {"region": "eu"}. Without them the rate for everything else applies.
	Dimensions map[string]string `json:"dimensions,omitempty"`
	// Quantity is the expected usage for the month. See parseQuantity for
	// the units it accepts.
	Quantity string `json:"quantity"`
}

// EstimatePrice is one price an estimate can use: a usage rate or a fee.
// Both the account's prices and the public price list convert to it.
type EstimatePrice struct {
	// ServicePricing is the price's name in the Offer.
	ServicePricing string
	// Name is what a line is called, e.g. "Egress data".
	Name        string
	Service     string
	Meter       string
	ChargeType  billingv1alpha1.ChargeType
	Currency    string
	PricingUnit string
	Rates       []EstimateRate
	// DiscountPercentage is the whole-number discount off this price.
	DiscountPercentage int32
	// Amount, Quantity and Interval describe a fee; Amount is per interval.
	Amount   string
	Quantity int32
	Interval billingv1alpha1.ChargeInterval
}

// EstimateRate is one usage rate, optionally for one dimension value.
type EstimateRate struct {
	Match *billingv1alpha1.DimensionMatch
	Flat  string
	Tiers []EstimateTier
}

// EstimateTier is one band of a graduated rate. A band starts where the
// one before it ends.
type EstimateTier struct {
	UpTo string
	Rate string
}

// EstimateItem is an item on the public price list, so usage can be named
// the way the pricing page names it.
type EstimateItem struct {
	Title string
	// Kind is Priced, Free or Announced.
	Kind billingv1alpha1.PriceListItemKind
	// Meter is the meter a Priced usage item shows, with Match when the item
	// shows only the rate for one dimension value.
	Meter string
	Match *billingv1alpha1.DimensionMatch
	// Fee is set when a Priced item shows a fee.
	Fee bool
	// ContactUsAbove is the usage, in the price's pricing unit, above which
	// the pricing page says to contact us, and ContactUsNote says so.
	ContactUsAbove string
	ContactUsNote  string
}

// EstimateRequest is what to estimate and at which prices.
type EstimateRequest struct {
	// Currency is the estimate's currency: the billing account's, or the
	// public prices'. Prices in any other currency aren't added to it.
	Currency string
	Prices   []EstimatePrice
	// Items are the public price list's items by name. Nil when the list
	// can't be read; usage can then only be named by meter or price.
	Items map[string]EstimateItem
	// Standard are the public prices, given beside an account's own where
	// they differ. Nil for an estimate at public prices.
	Standard []EstimatePrice
	// Public is set for an estimate at the public prices. It passes on the
	// pricing page's "contact us" notes when the usage reaches them, and
	// prices usage of an item the page lists as free at nothing. An
	// account's estimate uses only the account's prices: a free or
	// announced public item says nothing about them.
	Public bool
	// Unlisted are prices billed but not published, by meter and
	// ServicePricing name, so usage of one says why it has no price. Only
	// the public price list has any.
	Unlisted map[string]bool
	// IncludeFees adds the recurring fees, as a month's share, and lists the
	// one-time fees without counting them.
	IncludeFees bool
	Usage       []EstimateUsage
}

// Estimate is a month's cost from expected usage.
type Estimate struct {
	Currency string `json:"currency"`
	// Complete is true when everything asked for had a price. An
	// incomplete estimate has a subtotal and no total.
	Complete bool                 `json:"complete"`
	Lines    []EstimateLineResult `json:"lines"`
	// Subtotal is the sum of the lines before discounts, Discounts what the
	// discounts take off it, and AfterDiscounts the subtotal less them.
	// All are exact decimal strings in Currency, with the display beside.
	Subtotal              string `json:"subtotal"`
	SubtotalDisplay       string `json:"subtotalDisplay"`
	Discounts             string `json:"discounts"`
	DiscountsDisplay      string `json:"discountsDisplay"`
	AfterDiscounts        string `json:"afterDiscounts"`
	AfterDiscountsDisplay string `json:"afterDiscountsDisplay"`
	// Total is AfterDiscounts when the estimate is complete, and empty when
	// it isn't: a subtotal is never a total.
	Total        string `json:"total,omitempty"`
	TotalDisplay string `json:"totalDisplay,omitempty"`
	// Unpriced is what was asked for that has no price.
	Unpriced []EstimateUnpriced `json:"unpriced,omitempty"`
	Notes    []string           `json:"notes"`
}

// EstimateLineResult is one line of an estimate: one rate's usage, or a fee.
type EstimateLineResult struct {
	Item    string `json:"item"`
	Service string `json:"service,omitempty"`
	// ServicePricing is the price's name in the Offer.
	ServicePricing string `json:"servicePricing,omitempty"`
	Meter          string `json:"meter,omitempty"`
	// Kind is "usage" or "fee".
	Kind string `json:"kind"`
	// For is the dimension value the line's rate applies to, e.g.
	// "region: eu", or "Everything else" for the rate after the matched
	// ones. Empty for a price with one rate.
	For string `json:"for,omitempty"`
	// Quantity is the usage in the price's pricing unit, as an exact
	// decimal, and Unit that pricing unit.
	Quantity        string `json:"quantity,omitempty"`
	QuantityDisplay string `json:"quantityDisplay,omitempty"`
	Unit            string `json:"unit,omitempty"`
	// Entries is how many usage entries were added together into the line.
	Entries int `json:"entries,omitempty"`
	// Bands are how the amount was reached: one per tier the usage reached,
	// or one for a flat rate or a fee.
	Bands []EstimateBand `json:"bands"`
	// Amount is the line before its discount: the sum of its bands.
	Amount        string `json:"amount"`
	AmountDisplay string `json:"amountDisplay"`
	// DiscountPercent is the price's discount, Discount what it takes off
	// the line, and AfterDiscount the line less it.
	DiscountPercent      int32  `json:"discountPercent,omitempty"`
	Discount             string `json:"discount,omitempty"`
	DiscountDisplay      string `json:"discountDisplay,omitempty"`
	AfterDiscount        string `json:"afterDiscount"`
	AfterDiscountDisplay string `json:"afterDiscountDisplay"`
	// Standard is the same usage at the public price, given on an account's
	// estimate only where the public price differs.
	Standard *EstimateStandard `json:"standard,omitempty"`
	// Counted is false for a line not added to the total: a one-time fee.
	Counted bool `json:"counted"`
	// Free marks usage of an item the pricing page lists as free.
	Free bool `json:"free,omitempty"`
	// ContactUsNote is the pricing page's "contact us" note, passed on when
	// the usage reaches it.
	ContactUsNote string `json:"contactUsNote,omitempty"`
	Note          string `json:"note,omitempty"`
}

// EstimateBand is one tier the usage reached, a flat rate or a fee.
type EstimateBand struct {
	// Range is the tier's span, e.g. "200 GB – 10 TB". Empty for a flat
	// rate or a fee.
	Range string `json:"range,omitempty"`
	// Quantity is the usage in this band, exact, in the pricing unit.
	Quantity        string `json:"quantity"`
	QuantityDisplay string `json:"quantityDisplay"`
	// Rate is the band's rate per pricing unit (or a fee's amount), exact.
	Rate        string `json:"rate"`
	RateDisplay string `json:"rateDisplay"`
	// RatePerHour is a per-second rate again per hour.
	RatePerHour string `json:"ratePerHour,omitempty"`
	// Amount is the band rounded to the cent, and Discount the discount
	// taken off it, rounded the same way.
	Amount          string `json:"amount"`
	AmountDisplay   string `json:"amountDisplay"`
	Discount        string `json:"discount,omitempty"`
	DiscountDisplay string `json:"discountDisplay,omitempty"`
}

// EstimateStandard is a line's usage at the public price.
type EstimateStandard struct {
	ServicePricing string `json:"servicePricing"`
	// RateDisplay is the public rate in a few words, e.g. "$0.0504 per vCPU
	// per hour" or "From $0.03 per GB".
	RateDisplay string `json:"rateDisplay"`
	// Amount is the line at the public price, before any discount.
	Amount        string `json:"amount"`
	AmountDisplay string `json:"amountDisplay"`
}

// EstimateUnpriced is something asked for that has no price.
type EstimateUnpriced struct {
	// Item is the usage or fee as it was given.
	Item       string            `json:"item"`
	Meter      string            `json:"meter,omitempty"`
	Dimensions map[string]string `json:"dimensions,omitempty"`
	Quantity   string            `json:"quantity,omitempty"`
	Reason     string            `json:"reason"`
}

// EstimateError is a mistake in what was asked for, such as a quantity
// that can't be read. It isn't a missing price: those are Unpriced.
type EstimateError struct {
	Item string
	Err  error
}

func (e *EstimateError) Error() string { return fmt.Sprintf("usage %q: %v", e.Item, e.Err) }
func (e *EstimateError) Unwrap() error { return e.Err }

// Notes an estimate carries. NoteInvoiceDifference is the issue's "how far
// it can differ from an invoice".
const (
	NoteRounding = "Each tier is worked out exactly, rounded to the currency's smallest unit, the cent for most " +
		"(half away from zero), and discounted " +
		"the way an invoice line is: the discount is its percentage of the tier's rounded amount, rounded the " +
		"same way. Lines are the sums of their tiers and the total the sum of the lines."
	NoteInvoiceDifference = "For the same usage in one billing period, measured in each price's unit, an invoice " +
		"comes to the same amounts. It " +
		"differs when the usage does, because free allowances and tiers count all of the billing account's usage " +
		"in the period; and when an invoice splits a period's usage into more than one line, each line is rounded " +
		"on its own, so it can differ by up to half a cent per tier in each line."
	NoteNotAQuote = "An estimate is before tax and credits, and only as good as the usage it was given; it " +
		"isn't a quote."
	NoteAllowance = "Free allowances and tiers count across the whole billing account each month, so an " +
		"estimate for one workload assumes none of the allowance is used elsewhere."
	NoteFeeShare = "Recurring fees are counted for one month: a quarterly or annual fee is invoiced whole once a " +
		"quarter or year, and the estimate counts a third or a twelfth of it. One-time fees are listed but not " +
		"counted."
	NoteFeesLeftOut = "Fixed fees on these prices aren't included; ask for them to see recurring fees as a " +
		"month's share."
	NoteIncomplete = "Some of what was asked for has no price, so this is a subtotal, not a total."
)

// EstimateCost prices a month of usage, and the fees when asked.
func EstimateCost(req EstimateRequest) (Estimate, error) {
	est := Estimate{Currency: req.Currency, Lines: []EstimateLineResult{}}
	idx := newPriceIndex(req.Prices)
	standard := newPriceIndex(req.Standard)

	// Usage of the same rate is priced together, so it shares one allowance
	// and one set of tiers, as on an invoice.
	type group struct {
		price EstimatePrice
		rate  int
		qty   *big.Rat
		dims  []map[string]string
		items []string
		notes []string
		order int
	}
	groups := map[string]*group{}
	var free []EstimateLineResult
	for _, u := range req.Usage {
		// A quantity that can't be read is a mistake, whether or not its
		// usage turns out to have a price.
		if _, _, err := readQuantity(u.Quantity); err != nil {
			return Estimate{}, &EstimateError{Item: u.Item, Err: err}
		}
		r, err := resolveUsage(u, idx, req.Items, req.Public, req.Unlisted)
		if err != nil {
			return Estimate{}, &EstimateError{Item: u.Item, Err: err}
		}
		switch {
		case r.fee && req.IncludeFees:
			// The fee has its own line; this entry adds nothing to it.
			addNote(&est, fmt.Sprintf("%s is a fixed fee, so it's counted once, on its own line, not as usage.", u.Item))
			continue
		case r.fee:
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{
				Item: u.Item, Quantity: u.Quantity, Reason: "it's a fixed fee, not usage; ask for fees to include it",
			})
			continue
		case r.reason != "":
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{
				Item: u.Item, Meter: r.meter, Dimensions: u.Dimensions, Quantity: u.Quantity, Reason: r.reason,
			})
			continue
		case r.free != nil:
			free = append(free, freeLine(u, *r.free, req.Currency))
			continue
		}
		price := r.price
		if !strings.EqualFold(price.Currency, req.Currency) {
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{
				Item: u.Item, Meter: price.Meter, Dimensions: u.Dimensions, Quantity: u.Quantity,
				Reason: fmt.Sprintf("it's priced in %s, and an estimate in %s adds nothing in another currency",
					price.Currency, req.Currency),
			})
			continue
		}
		rate, reason := selectEstimateRate(price, r.dims)
		if reason != "" && req.Public {
			reason = "on the public price list, " + reason
		}
		if reason != "" {
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{
				Item: u.Item, Meter: price.Meter, Dimensions: r.dims, Quantity: u.Quantity, Reason: reason,
			})
			continue
		}
		qty, err := parseQuantity(u.Quantity, price.PricingUnit)
		if err != nil {
			return Estimate{}, &EstimateError{Item: u.Item, Err: err}
		}
		key := fmt.Sprintf("%s\x00%d", price.ServicePricing, rate)
		g, ok := groups[key]
		if !ok {
			g = &group{price: price, rate: rate, qty: new(big.Rat), order: len(groups)}
			groups[key] = g
		}
		g.qty.Add(g.qty, qty)
		g.dims = append(g.dims, r.dims)
		g.items = append(g.items, u.Item)
		if note := fallbackNote(price, rate, r.dims); note != "" && !containsString(g.notes, note) {
			g.notes = append(g.notes, note)
		}
	}

	ordered := make([]*group, 0, len(groups))
	for _, g := range groups {
		ordered = append(ordered, g)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].order < ordered[j].order })

	sawTiers := false
	for _, g := range ordered {
		rate := g.price.Rates[g.rate]
		line, err := usageLine(g.price, rate, g.qty, req.Currency)
		var beyond *beyondLastTierError
		if errors.As(err, &beyond) {
			// A last tier with an end prices nothing past it: that usage
			// is listed, never priced at a guess.
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{
				Item: strings.Join(g.items, ", "), Meter: g.price.Meter,
				Quantity: quantityDisplay(g.qty, g.price.PricingUnit),
				Reason: fmt.Sprintf("its last tier ends at %s, and %s is past it",
					QuantityDisplay(beyond.upTo, g.price.PricingUnit), quantityDisplay(beyond.over, g.price.PricingUnit)),
			})
			continue
		}
		if err != nil {
			return Estimate{}, err
		}
		line.Note = strings.Join(g.notes, " ")
		line.Entries = len(g.items)
		line.For = rateFor(g.price, g.rate)
		if title := itemTitle(g.price, rate, req.Items); title != "" {
			line.Item = title
		}
		sawTiers = sawTiers || len(rate.Tiers) > 0
		if req.Standard != nil {
			line.Standard = standardFor(g.price, rate, g.qty, g.dims, standard, req.Currency)
		}
		if req.Public {
			line.ContactUsNote = contactUsNote(g.price, rate, g.qty, req.Items)
		}
		est.Lines = append(est.Lines, line)
	}
	est.Lines = append(est.Lines, free...)

	sawFees, feesLeftOut := false, false
	for _, p := range req.Prices {
		if p.ChargeType != billingv1alpha1.ChargeTypeRecurring && p.ChargeType != billingv1alpha1.ChargeTypeOneTime {
			continue
		}
		if !req.IncludeFees {
			feesLeftOut = true
			continue
		}
		sawFees = true
		line, reason := feeLine(p, req.Currency)
		if reason != "" {
			est.Unpriced = append(est.Unpriced, EstimateUnpriced{Item: p.Name, Reason: reason})
			continue
		}
		est.Lines = append(est.Lines, line)
	}

	subtotal, discounts := new(big.Int), new(big.Int)
	for _, l := range est.Lines {
		if !l.Counted {
			continue
		}
		subtotal.Add(subtotal, parseMinor(l.Amount, req.Currency))
		if l.Discount != "" {
			discounts.Add(discounts, parseMinor(l.Discount, req.Currency))
		}
	}
	after := new(big.Int).Sub(subtotal, discounts)
	est.Complete = len(est.Unpriced) == 0
	est.Subtotal, est.SubtotalDisplay = estimateMoney(subtotal, req.Currency)
	est.Discounts, est.DiscountsDisplay = estimateMoney(discounts, req.Currency)
	est.AfterDiscounts, est.AfterDiscountsDisplay = estimateMoney(after, req.Currency)
	if est.Complete {
		est.Total, est.TotalDisplay = est.AfterDiscounts, est.AfterDiscountsDisplay
	}

	extra := est.Notes
	est.Notes = []string{NoteRounding, NoteInvoiceDifference, NoteNotAQuote}
	if sawTiers {
		est.Notes = append(est.Notes, NoteAllowance)
	}
	if sawFees {
		est.Notes = append(est.Notes, NoteFeeShare)
	}
	if feesLeftOut {
		est.Notes = append(est.Notes, NoteFeesLeftOut)
	}
	seen := map[string]bool{}
	for _, l := range est.Lines {
		if l.ContactUsNote != "" && !seen[l.ContactUsNote] {
			seen[l.ContactUsNote] = true
			est.Notes = append(est.Notes, l.ContactUsNote)
		}
	}
	est.Notes = append(est.Notes, extra...)
	if !est.Complete {
		est.Notes = append(est.Notes, NoteIncomplete)
	}
	return est, nil
}

func addNote(est *Estimate, note string) {
	if !containsString(est.Notes, note) {
		est.Notes = append(est.Notes, note)
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// fallbackNote says when dimension values that were given matched no rate,
// so the rate for everything else applies: a typo there changes the price.
func fallbackNote(p EstimatePrice, rate int, dims map[string]string) string {
	if len(dims) == 0 || p.Rates[rate].Match != nil {
		return ""
	}
	var unmatched []string
	for _, r := range p.Rates {
		if r.Match == nil {
			continue
		}
		if v, ok := dims[r.Match.Dimension]; ok && !containsString(unmatched, r.Match.Dimension+" "+v) {
			unmatched = append(unmatched, r.Match.Dimension+" "+v)
		}
	}
	if len(unmatched) == 0 {
		return ""
	}
	sort.Strings(unmatched)
	return fmt.Sprintf("No rate is for %s, so the rate for everything else applies.", strings.Join(unmatched, " or "))
}

// priceIndex finds usage prices by meter and by ServicePricing name.
type priceIndex struct {
	byMeter map[string][]EstimatePrice
	byName  map[string]EstimatePrice
}

func newPriceIndex(prices []EstimatePrice) priceIndex {
	idx := priceIndex{byMeter: map[string][]EstimatePrice{}, byName: map[string]EstimatePrice{}}
	for _, p := range prices {
		if p.ServicePricing != "" {
			idx.byName[p.ServicePricing] = p
		}
		if p.ChargeType == billingv1alpha1.ChargeTypeUsage && p.Meter != "" {
			idx.byMeter[p.Meter] = append(idx.byMeter[p.Meter], p)
		}
	}
	return idx
}

// byMeterOnly is the one usage price for meter, or why there isn't one.
func (idx priceIndex) byMeterOnly(meter string) (EstimatePrice, string) {
	found := idx.byMeter[meter]
	switch len(found) {
	case 0:
		return EstimatePrice{}, "there's no price for this meter"
	case 1:
		return found[0], ""
	}
	names := make([]string, 0, len(found))
	for _, p := range found {
		names = append(names, p.ServicePricing)
	}
	sort.Strings(names)
	return EstimatePrice{}, fmt.Sprintf("the meter is priced more than once (%s), so its price isn't guessed",
		strings.Join(names, ", "))
}

type resolvedUsage struct {
	price EstimatePrice
	dims  map[string]string
	meter string
	free  *EstimateItem
	// fee is set when the usage names a fixed fee.
	fee    bool
	reason string
}

// resolveUsage finds the price u names: by meter, then by price list item,
// then by ServicePricing name. An error is a mistake in u; a reason is a
// missing price.
func resolveUsage(u EstimateUsage, idx priceIndex, items map[string]EstimateItem, public bool,
	unlisted map[string]bool) (resolvedUsage, error) {
	name := strings.TrimSpace(u.Item)
	if name == "" {
		return resolvedUsage{}, fmt.Errorf("say which meter or price list item")
	}
	dims := copyDims(u.Dimensions)

	// The prices decide first: a meter, then a price's name.
	if _, ok := idx.byMeter[name]; ok {
		price, reason := idx.byMeterOnly(name)
		return resolvedUsage{price: price, dims: dims, meter: name, reason: reason}, nil
	}
	if p, ok := idx.byName[name]; ok {
		if p.ChargeType != billingv1alpha1.ChargeTypeUsage {
			return resolvedUsage{fee: true}, nil
		}
		// p bills its meter, so byMeterOnly finds p or says it's priced twice.
		price, reason := idx.byMeterOnly(p.Meter)
		return resolvedUsage{price: price, dims: dims, meter: p.Meter, reason: reason}, nil
	}

	// Then the price list, which only says which meter an item shows.
	item, ok := lookupItem(items, name)
	if !ok {
		if unlisted[name] {
			return resolvedUsage{meter: name, reason: "it's billed, but the public price list doesn't publish its rate yet"}, nil
		}
		return resolvedUsage{reason: "there's no price for this meter or price list item"}, nil
	}
	switch {
	case item.Kind == billingv1alpha1.PriceListItemKindFree && public:
		return resolvedUsage{free: &item}, nil
	case item.Kind == billingv1alpha1.PriceListItemKindAnnounced && public:
		return resolvedUsage{reason: "it's announced and isn't billed yet"}, nil
	case item.Kind != billingv1alpha1.PriceListItemKindPriced:
		return resolvedUsage{reason: fmt.Sprintf("the public price list lists it as %s, which says nothing about "+
			"this account's prices; name its meter to price it", strings.ToLower(string(item.Kind)))}, nil
	case item.Fee:
		return resolvedUsage{fee: true}, nil
	}
	if item.Match != nil {
		if v, ok := dims[item.Match.Dimension]; ok && v != item.Match.Value {
			return resolvedUsage{}, fmt.Errorf("item %q is for %s %s, not %s", name,
				item.Match.Dimension, item.Match.Value, v)
		}
		if dims == nil {
			dims = map[string]string{}
		}
		dims[item.Match.Dimension] = item.Match.Value
	}
	price, reason := idx.byMeterOnly(item.Meter)
	return resolvedUsage{price: price, dims: dims, meter: item.Meter, reason: reason}, nil
}

// lookupItem finds a price list item by its key ("egress"), ignoring case,
// or by its title ("Egress data").
func lookupItem(items map[string]EstimateItem, name string) (EstimateItem, bool) {
	if item, ok := items[name]; ok {
		return item, true
	}
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if strings.EqualFold(key, name) {
			return items[key], true
		}
	}
	for _, key := range keys {
		if strings.EqualFold(items[key].Title, name) {
			return items[key], true
		}
	}
	return EstimateItem{}, false
}

func copyDims(dims map[string]string) map[string]string {
	if len(dims) == 0 {
		return nil
	}
	out := make(map[string]string, len(dims))
	for k, v := range dims {
		out[k] = v
	}
	return out
}

// selectEstimateRate picks the rate for the dimensions given: a rate whose
// match is among them, otherwise the rate for everything else.
func selectEstimateRate(p EstimatePrice, dims map[string]string) (int, string) {
	if len(p.Rates) == 0 {
		return 0, "its price has no rates"
	}
	fallback := -1
	for i, r := range p.Rates {
		if r.Match == nil {
			if fallback < 0 {
				fallback = i
			}
			continue
		}
		if v, ok := dims[r.Match.Dimension]; ok && v == r.Match.Value {
			return i, ""
		}
	}
	if fallback >= 0 {
		return fallback, ""
	}
	dimension := p.Rates[0].Match.Dimension
	if v, ok := dims[dimension]; ok {
		return 0, fmt.Sprintf("it has no rate for %s %s, and no rate for everything else", dimension, v)
	}
	return 0, fmt.Sprintf("its rate depends on %s, so say which %s", dimension, dimension)
}

// rateFor says which usage a line's rate prices, when the price has more
// than one rate.
func rateFor(p EstimatePrice, i int) string {
	if len(p.Rates) < 2 {
		return ""
	}
	if m := p.Rates[i].Match; m != nil {
		return m.Dimension + ": " + m.Value
	}
	return "Everything else"
}

// bandsFor splits qty into the bands of rate and prices each, rounded.
func bandsFor(p EstimatePrice, rate EstimateRate, qty *big.Rat, currency string) ([]EstimateBand, *big.Int, error) {
	total := new(big.Int)
	var bands []EstimateBand
	add := func(rangeText string, take *big.Rat, rateText string) error {
		r, err := decimalRat(rateText)
		if err != nil {
			return fmt.Errorf("price %s: rate %w", p.ServicePricing, err)
		}
		cents := toMinor(new(big.Rat).Mul(take, r), currency)
		display, perHour := RateDisplay(rateText, p.PricingUnit, currency)
		b := EstimateBand{
			Range: rangeText, Quantity: exactDecimal(take), QuantityDisplay: quantityDisplay(take, p.PricingUnit),
			Rate: rateText, RateDisplay: display, RatePerHour: perHour,
		}
		b.Amount, b.AmountDisplay = estimateMoney(cents, currency)
		bands = append(bands, b)
		total.Add(total, cents)
		return nil
	}

	if len(rate.Tiers) == 0 {
		if err := add("", qty, rate.Flat); err != nil {
			return nil, nil, err
		}
		return bands, total, nil
	}
	remaining := new(big.Rat).Set(qty)
	from := new(big.Rat)
	fromText := "0"
	for i, band := range rate.Tiers {
		take := new(big.Rat).Set(remaining)
		if band.UpTo != "" {
			upTo, err := decimalRat(band.UpTo)
			if err != nil {
				return nil, nil, fmt.Errorf("price %s: tier %w", p.ServicePricing, err)
			}
			width := new(big.Rat).Sub(upTo, from)
			if width.Sign() < 0 {
				return nil, nil, fmt.Errorf("price %s: tier %d ends at %s, before it starts", p.ServicePricing, i+1, band.UpTo)
			}
			if take.Cmp(width) > 0 {
				take.Set(width)
			}
		}
		// A band the usage reaches is shown even when it takes nothing
		// more, so that zero usage still says what the first band costs.
		if take.Sign() > 0 || (i == 0 && qty.Sign() == 0) {
			if err := add(TierRangeDisplay(fromText, band.UpTo, i == 0, p.PricingUnit), take, band.Rate); err != nil {
				return nil, nil, err
			}
			remaining.Sub(remaining, take)
		}
		if band.UpTo == "" || remaining.Sign() <= 0 {
			break
		}
		from, _ = decimalRat(band.UpTo)
		fromText = band.UpTo
	}
	if remaining.Sign() > 0 {
		return nil, nil, &beyondLastTierError{upTo: fromText, over: remaining}
	}
	return bands, total, nil
}

// beyondLastTierError is usage past a last tier that has an end.
type beyondLastTierError struct {
	upTo string
	over *big.Rat
}

func (e *beyondLastTierError) Error() string {
	return fmt.Sprintf("usage goes %s past the last tier, which ends at %s", exactDecimal(e.over), e.upTo)
}

func usageLine(p EstimatePrice, rate EstimateRate, qty *big.Rat, currency string) (EstimateLineResult, error) {
	line := EstimateLineResult{
		Item: p.Name, Service: p.Service, ServicePricing: p.ServicePricing, Meter: p.Meter, Kind: "usage",
		Quantity: exactDecimal(qty), QuantityDisplay: quantityDisplay(qty, p.PricingUnit),
		Unit: p.PricingUnit, Counted: true,
	}
	bands, cents, err := bandsFor(p, rate, qty, currency)
	if err != nil {
		return line, err
	}
	line.Bands = bands
	applyDiscount(&line, cents, p.DiscountPercentage, currency)
	return line, nil
}

// applyDiscount takes a percentage discount off each band the way an
// invoice does, and sets the line's totals.
func applyDiscount(line *EstimateLineResult, cents *big.Int, percent int32, currency string) {
	line.Amount, line.AmountDisplay = estimateMoney(cents, currency)
	discount := new(big.Int)
	if percent > 0 {
		line.DiscountPercent = percent
		for i := range line.Bands {
			b := &line.Bands[i]
			d := divHalfAway(new(big.Int).Mul(parseMinor(b.Amount, currency), big.NewInt(int64(percent))), big.NewInt(100))
			b.Discount, b.DiscountDisplay = estimateMoney(d, currency)
			discount.Add(discount, d)
		}
		line.Discount, line.DiscountDisplay = estimateMoney(discount, currency)
	}
	line.AfterDiscount, line.AfterDiscountDisplay = estimateMoney(new(big.Int).Sub(cents, discount), currency)
}

func freeLine(u EstimateUsage, item EstimateItem, currency string) EstimateLineResult {
	line := EstimateLineResult{
		Item: label(item.Title, u.Item), Kind: "usage", QuantityDisplay: u.Quantity, Counted: true, Free: true,
		Bands: []EstimateBand{{QuantityDisplay: u.Quantity, Rate: "0", RateDisplay: "Free"}},
		Note:  "The pricing page lists this as free.",
	}
	line.Bands[0].Amount, line.Bands[0].AmountDisplay = estimateMoney(new(big.Int), currency)
	applyDiscount(&line, new(big.Int), 0, currency)
	return line
}

// feeLine is a fee for one month, or why it can't be counted.
func feeLine(p EstimatePrice, currency string) (EstimateLineResult, string) {
	if !strings.EqualFold(p.Currency, currency) {
		return EstimateLineResult{}, fmt.Sprintf("this fee is in %s, and an estimate in %s adds nothing in another "+
			"currency", p.Currency, currency)
	}
	amount, err := decimalRat(p.Amount)
	if err != nil || p.Amount == "" {
		return EstimateLineResult{}, "this fee's amount can't be read"
	}
	quantity := max(p.Quantity, 1)
	line := EstimateLineResult{
		Item: p.Name, Service: p.Service, ServicePricing: p.ServicePricing, Kind: "fee",
		Quantity: fmt.Sprint(quantity), QuantityDisplay: fmt.Sprint(quantity), Counted: true,
	}
	rateDisplay := FeeDisplay(billingv1alpha1.BillingAccountPrice{
		ChargeType: p.ChargeType, Amount: p.Amount, Quantity: quantity, Interval: p.Interval,
		Currency: p.Currency, PricingUnit: p.PricingUnit,
	})
	total := new(big.Rat).Mul(amount, new(big.Rat).SetInt64(int64(quantity)))
	if p.ChargeType == billingv1alpha1.ChargeTypeOneTime {
		line.Counted = false
		line.Note = "Charged once, so it isn't counted in a month."
		line.Bands = []EstimateBand{{
			Quantity: fmt.Sprint(quantity), QuantityDisplay: fmt.Sprint(quantity),
			Rate: p.Amount, RateDisplay: rateDisplay,
		}}
		b := &line.Bands[0]
		b.Amount, b.AmountDisplay = estimateMoney(toMinor(total, currency), currency)
		applyDiscount(&line, toMinor(total, currency), p.DiscountPercentage, currency)
		return line, ""
	}
	months, every := int64(1), ""
	switch p.Interval {
	case billingv1alpha1.ChargeIntervalQuarterly:
		months, every = 3, "each quarter"
	case billingv1alpha1.ChargeIntervalAnnual:
		months, every = 12, "each year"
	}
	if months > 1 {
		total.Quo(total, new(big.Rat).SetInt64(months))
		line.Note = fmt.Sprintf("Invoiced whole %s; this is a month's share.", every)
	}
	cents := toMinor(total, currency)
	line.Bands = []EstimateBand{{
		Quantity: fmt.Sprint(quantity), QuantityDisplay: fmt.Sprint(quantity),
		Rate: p.Amount, RateDisplay: rateDisplay,
	}}
	line.Bands[0].Amount, line.Bands[0].AmountDisplay = estimateMoney(cents, currency)
	applyDiscount(&line, cents, p.DiscountPercentage, currency)
	return line, ""
}

// standardFor is the same usage at the public price, when that differs.
func standardFor(p EstimatePrice, rate EstimateRate, qty *big.Rat, dims []map[string]string,
	standard priceIndex, currency string) *EstimateStandard {
	pub, reason := standard.byMeterOnly(p.Meter)
	if reason != "" || !strings.EqualFold(pub.Currency, currency) || !strings.EqualFold(pub.PricingUnit, p.PricingUnit) {
		return nil
	}
	// Every entry of the line has to fall on the same public rate.
	chosen := -1
	for _, d := range dims {
		i, why := selectEstimateRate(pub, d)
		if why != "" || (chosen >= 0 && i != chosen) {
			return nil
		}
		chosen = i
	}
	pubRate := pub.Rates[chosen]
	if sameEstimateRate(rate, pubRate) {
		return nil
	}
	_, cents, err := bandsFor(pub, pubRate, qty, currency)
	if err != nil {
		return nil
	}
	s := &EstimateStandard{ServicePricing: pub.ServicePricing, RateDisplay: rateSummary(pub, pubRate, currency)}
	s.Amount, s.AmountDisplay = estimateMoney(cents, currency)
	return s
}

func sameEstimateRate(a, b EstimateRate) bool {
	if len(a.Tiers) != len(b.Tiers) {
		return false
	}
	if len(a.Tiers) == 0 {
		return sameDecimal(a.Flat, b.Flat)
	}
	for i := range a.Tiers {
		if !sameDecimal(a.Tiers[i].Rate, b.Tiers[i].Rate) || !sameDecimal(a.Tiers[i].UpTo, b.Tiers[i].UpTo) {
			return false
		}
	}
	return true
}

// rateSummary is a rate in a few words: the rate itself, or "From" the
// lowest paid tier.
func rateSummary(p EstimatePrice, r EstimateRate, currency string) string {
	if len(r.Tiers) == 0 {
		display, _ := RateDisplay(r.Flat, p.PricingUnit, currency)
		return display
	}
	var lowest *big.Rat
	lowestText := ""
	for _, t := range r.Tiers {
		v, err := decimalRat(t.Rate)
		if err != nil || v.Sign() == 0 {
			continue
		}
		if lowest == nil || v.Cmp(lowest) < 0 {
			lowest, lowestText = v, t.Rate
		}
	}
	if lowest == nil {
		return "Free"
	}
	display, _ := RateDisplay(lowestText, p.PricingUnit, currency)
	return "From " + display
}

// itemTitle is the price list's name for the item that shows this rate:
// an item for the rate's own dimension value first, then one showing the
// whole price. Empty when no item shows it.
func itemTitle(p EstimatePrice, rate EstimateRate, items map[string]EstimateItem) string {
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	sort.Strings(names)
	whole := ""
	for _, name := range names {
		item := items[name]
		if item.Kind != billingv1alpha1.PriceListItemKindPriced || item.Meter != p.Meter || item.Title == "" {
			continue
		}
		switch {
		case item.Match != nil && rate.Match != nil && *item.Match == *rate.Match:
			return item.Title
		case item.Match == nil && whole == "":
			whole = item.Title
		}
	}
	return whole
}

// contactUsNote is the pricing page's note for the item that shows this
// rate, when the usage is above its threshold.
func contactUsNote(p EstimatePrice, rate EstimateRate, qty *big.Rat, items map[string]EstimateItem) string {
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		item := items[name]
		if item.Meter != p.Meter || item.ContactUsAbove == "" || item.ContactUsNote == "" {
			continue
		}
		if item.Match != nil && (rate.Match == nil || *item.Match != *rate.Match) {
			continue
		}
		above, err := decimalRat(item.ContactUsAbove)
		if err == nil && qty.Cmp(above) > 0 {
			return item.ContactUsNote
		}
	}
	return ""
}

// Converting prices.

// EstimatePricesFromAccount converts a billing account's published prices.
func EstimatePricesFromAccount(prices []billingv1alpha1.BillingAccountPrice) []EstimatePrice {
	out := make([]EstimatePrice, 0, len(prices))
	for _, p := range prices {
		rates := make([]EstimateRate, 0, len(p.Rates))
		for _, r := range p.Rates {
			rate := EstimateRate{Match: copyMatch(r.Match), Flat: r.Flat}
			for _, t := range r.Tiered {
				rate.Tiers = append(rate.Tiers, EstimateTier{UpTo: t.UpTo, Rate: t.Rate})
			}
			rates = append(rates, rate)
		}
		out = append(out, EstimatePrice{
			ServicePricing: p.Name, Name: label(p.DisplayName, p.Name), Service: serviceLabel(p.ServiceRef),
			Meter: p.Metric, ChargeType: p.ChargeType, Currency: p.Currency, PricingUnit: p.PricingUnit,
			Rates: rates, DiscountPercentage: p.DiscountPercentage,
			Amount: p.Amount, Quantity: p.Quantity, Interval: p.Interval,
		})
	}
	return out
}

// PublicEstimatePrices is what the public price list gives an estimate.
type PublicEstimatePrices struct {
	// Prices are the prices the list publishes: those its items show and
	// its hidden prices. A price shown by several items, one per dimension
	// value, has every rate those items show.
	Prices []EstimatePrice
	Items  map[string]EstimateItem
	// Unlisted are the prices the default Offer bills that the list doesn't
	// publish a rate for yet, by meter and by ServicePricing name.
	Unlisted map[string]bool
	// StaleNote is set while the list can't read the default Offer and
	// keeps the last prices it had.
	StaleNote string
}

// EstimatePricesFromPublic converts a public PriceList: the prices its
// items show and its hidden prices, and its items by name. Free and
// announced items have no price; usage of a free item is estimated at
// nothing.
func EstimatePricesFromPublic(pl *billingv1alpha1.PriceList) PublicEstimatePrices {
	out := PublicEstimatePrices{Items: map[string]EstimateItem{}, Unlisted: map[string]bool{}}
	if pl == nil {
		return out
	}
	status := pl.Status
	byName := map[string]int{}
	add := func(p billingv1alpha1.PriceListPrice) {
		price := publicEstimatePrice(p)
		i, seen := byName[p.ServicePricing]
		if !seen {
			byName[p.ServicePricing] = len(out.Prices)
			out.Prices = append(out.Prices, price)
			return
		}
		// Another item showing the same price: add the rates it shows.
		for _, r := range price.Rates {
			if !hasRateFor(out.Prices[i].Rates, r.Match) {
				out.Prices[i].Rates = append(out.Prices[i].Rates, r)
			}
		}
	}
	for _, s := range status.Sections {
		for _, item := range s.Items {
			if item.Price != nil {
				add(*item.Price)
			}
			e := EstimateItem{
				Title: item.Title, Kind: item.Kind,
				ContactUsAbove: item.ContactUsAbove, ContactUsNote: item.ContactUsNote,
			}
			if p := item.Price; p != nil {
				e.Meter = p.Metric
				e.Fee = p.ChargeType != billingv1alpha1.ChargeTypeUsage
				if len(p.Rates) == 1 && p.Rates[0].Match != nil {
					e.Match = copyMatch(p.Rates[0].Match)
				}
			}
			out.Items[item.Name] = e
		}
	}
	for _, p := range status.HiddenPrices {
		add(p)
	}
	for _, u := range status.UnlistedPrices {
		out.Unlisted[u.ServicePricing] = true
		if u.Metric != "" {
			out.Unlisted[u.Metric] = true
		}
	}
	if apimeta.IsStatusConditionFalse(status.Conditions, priceListConditionReady) {
		out.StaleNote = "The public price list can't read the default Offer right now, so its prices are the " +
			"last ones it had"
		if status.OfferRef != nil && status.OfferRef.Name != "" {
			out.StaleNote += ", from Offer " + status.OfferRef.Name
		}
		out.StaleNote += "."
	}
	return out
}

// priceListConditionReady is False on a PriceList while it can't read the
// default Offer and keeps its last prices.
const priceListConditionReady = "Ready"

func hasRateFor(rates []EstimateRate, m *billingv1alpha1.DimensionMatch) bool {
	for _, r := range rates {
		if (r.Match == nil) == (m == nil) && (m == nil || *r.Match == *m) {
			return true
		}
	}
	return false
}

func publicEstimatePrice(p billingv1alpha1.PriceListPrice) EstimatePrice {
	rates := make([]EstimateRate, 0, len(p.Rates))
	for _, r := range p.Rates {
		rate := EstimateRate{Match: copyMatch(r.Match), Flat: r.Flat}
		for _, t := range r.Tiers {
			rate.Tiers = append(rate.Tiers, EstimateTier{UpTo: t.UpTo, Rate: t.Rate})
		}
		rates = append(rates, rate)
	}
	return EstimatePrice{
		ServicePricing: p.ServicePricing, Name: label(p.DisplayName, p.ServicePricing), Service: serviceLabel(p.ServiceRef),
		Meter: p.Metric, ChargeType: p.ChargeType, Currency: p.Currency, PricingUnit: p.PricingUnit,
		Rates: rates, DiscountPercentage: p.DiscountPercentage,
		Amount: p.Amount, Quantity: p.Quantity, Interval: p.Interval,
	}
}

func copyMatch(m *billingv1alpha1.DimensionMatch) *billingv1alpha1.DimensionMatch {
	if m == nil {
		return nil
	}
	c := *m
	return &c
}

// EstimateCurrency is the currency most of the prices are in, for an
// estimate at public prices, which have no account to take one from. Ties
// go to the earliest in alphabetical order, so the choice is stable.
func EstimateCurrency(prices []EstimatePrice) string {
	counts := map[string]int{}
	for _, p := range prices {
		if p.Currency != "" {
			counts[strings.ToUpper(p.Currency)]++
		}
	}
	best, n := "", 0
	for currency, count := range counts {
		if count > n || (count == n && currency < best) {
			best, n = currency, count
		}
	}
	return best
}

// Quantities.

// quantityPattern is a number, optionally with a unit. A comma only
// separates thousands ("1,234,567"), never decimals.
var quantityPattern = regexp.MustCompile(`^((?:[0-9]{1,3}(?:,[0-9]{3})+|[0-9][0-9_]*)(?:\.[0-9]+)?|\.[0-9]+)\s*([A-Za-z][A-Za-z-]*)?$`)

// decimalComma is a number written with a decimal comma, such as "1,5".
var decimalComma = regexp.MustCompile(`^[0-9]+,[0-9]+\s*[A-Za-z-]*$`)

// readQuantity reads a quantity's number and unit, refusing what would be
// guessed at whatever the price: a decimal comma, bits, and a lower-case
// m, b or t on its own.
func readQuantity(s string) (*big.Rat, string, error) {
	text := strings.TrimSpace(s)
	m := quantityPattern.FindStringSubmatch(text)
	if m == nil {
		if decimalComma.MatchString(text) {
			return nil, "", fmt.Errorf("quantity %q: write decimals with a dot, e.g. %s", s,
				strings.Replace(text, ",", ".", 1))
		}
		return nil, "", fmt.Errorf("quantity %q isn't a number, optionally with a unit (800GB, 730h, 50M)", s)
	}
	qty, err := decimalRat(strings.NewReplacer(",", "", "_", "").Replace(m[1]))
	if err != nil {
		return nil, "", fmt.Errorf("quantity %q: %w", s, err)
	}
	unit := m[2]
	switch {
	case len(unit) > 1 && strings.HasSuffix(unit, "b") && strings.ToLower(unit) != unit:
		// "Gb" and "Mb" are bits, not bytes.
		return nil, "", fmt.Errorf("quantity %q: %q reads as bits; give bytes, e.g. %sB",
			s, unit, strings.TrimSuffix(unit, "b"))
	case unit == "m":
		return nil, "", fmt.Errorf("quantity %q: %q could be minutes, months or millions; write min, mo or M", s, unit)
	case unit == "b":
		return nil, "", fmt.Errorf("quantity %q: write B, for bytes or billions", s)
	case unit == "t":
		return nil, "", fmt.Errorf("quantity %q: write T for trillions", s)
	}
	return qty, unit, nil
}

// Data units in bytes, the way the price tables count them: decimal names
// step at 1,000 (a TB is 1,000 GB) and binary names at 1,024 (a TiB is
// 1,024 GiB).
var dataBytes = map[string]*big.Int{
	"b": big.NewInt(1), "byte": big.NewInt(1), "bytes": big.NewInt(1),
	"kb": pow(1000, 1), "mb": pow(1000, 2), "gb": pow(1000, 3), "tb": pow(1000, 4), "pb": pow(1000, 5),
	"kib": pow(1024, 1), "mib": pow(1024, 2), "gib": pow(1024, 3), "tib": pow(1024, 4), "pib": pow(1024, 5),
}

func pow(base, exp int64) *big.Int {
	return new(big.Int).Exp(big.NewInt(base), big.NewInt(exp), nil)
}

// Time units in seconds. A month isn't one: it's never converted.
var timeSeconds = map[string]int64{
	"s": 1, "sec": 1, "secs": 1, "second": 1, "seconds": 1,
	"min": 60, "mins": 60, "minute": 60, "minutes": 60,
	"h": 3600, "hr": 3600, "hrs": 3600, "hour": 3600, "hours": 3600,
	"d": 86400, "day": 86400, "days": 86400,
}

// Count multipliers. K may be either case; M, B and T must be capitals, so
// "30m" is never read as 30 million when minutes or months were meant.
var countMultipliers = map[string]int64{"K": 1e3, "k": 1e3, "M": 1e6, "B": 1e9, "T": 1e12}

// parseQuantity reads usage in pricingUnit's terms. It takes a number,
// optionally with:
//   - the pricing unit itself, singular or plural ("800GB", "730 vcpu-hours");
//   - for data, any data unit: decimal ones at 1,000 a step ("600TB" is
//     600,000 GB) and binary ones at 1,024 ("10TiB" is 10,240 GiB);
//   - for usage priced over time, a time unit ("4380h" of a per-second
//     vCPU price is 15,768,000 vCPU-seconds);
//   - otherwise K, M, B or T for thousands up to trillions ("50M").
func parseQuantity(s, pricingUnit string) (*big.Rat, error) {
	qty, unitText, err := readQuantity(s)
	if err != nil {
		return nil, err
	}
	m := []string{s, "", unitText}
	suffix := strings.ToLower(unitText)
	if suffix == "" {
		return qty, nil
	}

	unit := parseRateUnit(pricingUnit)
	thing := strings.ToLower(unit.thing)
	whole := strings.ToLower(pricingUnit)
	if suffix == whole || suffix == strings.ToLower(plural(pricingUnit)) ||
		(unit.per == "" && (suffix == thing || suffix == strings.ToLower(plural(unit.thing)))) {
		return qty, nil
	}
	// "vcpu-hours" for a per-second vCPU price: drop the thing, convert the time.
	if unit.per != "" && thing != "" && strings.HasPrefix(suffix, thing+"-") {
		suffix = strings.TrimPrefix(suffix, thing+"-")
	}

	thingBytes, isData := dataBytes[thing]
	if isData {
		bytes, ok := dataBytes[suffix]
		switch {
		case ok && unit.per == "":
			return qty.Mul(qty, new(big.Rat).SetFrac(bytes, thingBytes)), nil
		case ok:
			return nil, fmt.Errorf("quantity %q: this price is per %s; give %s-%ss (e.g. 730)",
				s, pricingUnit, unit.thing, unit.per)
		}
	}

	// A price per "h" or "hour" is over time too.
	per := unit.per
	if per == "" {
		if _, ok := timeSeconds[thing]; ok {
			per = thing
		}
	}
	if seconds, ok := timeSeconds[suffix]; ok {
		perSeconds, convertible := timeSeconds[per]
		switch {
		case per == "":
			return nil, fmt.Errorf("quantity %q: this price is per %s, not per unit of time", s, pricingUnitWord(pricingUnit))
		case !convertible:
			return nil, fmt.Errorf("quantity %q: this price is per %s; give %ss", s, per, per)
		}
		return qty.Mul(qty, big.NewRat(seconds, perSeconds)), nil
	}
	if per == "month" && (suffix == "mo" || suffix == "month" || suffix == "months") {
		return qty, nil
	}

	if mult, ok := countMultipliers[m[2]]; ok && !isData {
		return qty.Mul(qty, new(big.Rat).SetInt64(mult)), nil
	}
	return nil, fmt.Errorf("quantity %q: %q isn't a unit this price takes; it's per %s%s",
		s, m[2], pricingUnitWord(pricingUnit), acceptedHint(unit, isData))
}

func pricingUnitWord(pricingUnit string) string {
	if pricingUnit == "" {
		return "unit"
	}
	return FormatPricingUnit(pricingUnit)
}

func acceptedHint(unit rateUnit, isData bool) string {
	switch {
	case isData && unit.per == "":
		return " (data units such as GB or TB also work, at 1,000 a step, and GiB or TiB at 1,024)"
	case unit.per != "" && unit.per != "month":
		return " (time units such as h or d also work)"
	case !isData:
		return " (K, M, B and T, in capitals, also work)"
	}
	return ""
}

// quantityDisplay writes usage with its unit: "600 TB", "50M requests",
// "15,768,000 vCPU-seconds (4,380 vCPU-hours)".
func quantityDisplay(q *big.Rat, pricingUnit string) string {
	unit := parseRateUnit(pricingUnit)
	f, _ := q.Float64()
	if unit.per == "" {
		// A price per "h" or "second" is over time, with no thing.
		if _, ok := timeSeconds[strings.ToLower(unit.thing)]; !ok {
			return QuantityDisplay(exactDecimal(q), pricingUnit)
		}
		unit = rateUnit{per: timeWord(strings.ToLower(unit.thing))}
	}
	text := formatCount(f) + " " + unit.thing + "-" + plural(unit.per)
	if unit.thing == "" {
		text = formatCount(f) + " " + plural(unit.per)
	}
	if unit.per == "second" && f >= 3600 {
		hours := formatCount(f / 3600)
		if unit.thing == "" {
			return text + " (" + hours + " hours)"
		}
		return text + " (" + hours + " " + unit.thing + "-hours)"
	}
	return text
}

// timeWord is a time unit's word: "h" is "hour".
func timeWord(unit string) string {
	switch timeSeconds[unit] {
	case 1:
		return "second"
	case 60:
		return "minute"
	case 3600:
		return "hour"
	}
	return "day"
}

// Exact money.

func decimalRat(s string) (*big.Rat, error) {
	if s == "" {
		return new(big.Rat), nil
	}
	if strings.ContainsAny(s, "eE/") {
		return nil, fmt.Errorf("%q isn't a decimal", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("%q isn't a decimal", s)
	}
	if r.Sign() < 0 {
		return nil, fmt.Errorf("%q is negative", s)
	}
	return r, nil
}

// Currency precision, as ISO 4217 gives it: most currencies have cents,
// these have none or more. OpenMeter rounds to the same precision.
var currencyDecimals = map[string]int{
	"BIF": 0, "CLP": 0, "DJF": 0, "GNF": 0, "ISK": 0, "JPY": 0, "KMF": 0, "KRW": 0, "PYG": 0,
	"RWF": 0, "UGX": 0, "UYI": 0, "VND": 0, "VUV": 0, "XAF": 0, "XOF": 0, "XPF": 0,
	"BHD": 3, "IQD": 3, "JOD": 3, "KWD": 3, "LYD": 3, "OMR": 3, "TND": 3,
	"CLF": 4, "UYW": 4,
}

func decimalsOf(currency string) int {
	if d, ok := currencyDecimals[strings.ToUpper(currency)]; ok {
		return d
	}
	return 2
}

func minorScale(currency string) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimalsOf(currency))), nil)
}

// toMinor rounds a money amount to the currency's smallest unit (the cent,
// for most), half away from zero.
func toMinor(r *big.Rat, currency string) *big.Int {
	return divHalfAway(new(big.Int).Mul(r.Num(), minorScale(currency)), r.Denom())
}

// divHalfAway divides num by den (> 0), rounding half away from zero.
func divHalfAway(num, den *big.Int) *big.Int {
	n := new(big.Int).Abs(num)
	q := new(big.Int).Mul(n, big.NewInt(2))
	q.Add(q, den)
	q.Quo(q, new(big.Int).Mul(den, big.NewInt(2)))
	if num.Sign() < 0 {
		q.Neg(q)
	}
	return q
}

// estimateMoney is an amount in the currency's smallest unit, as an exact
// decimal and as displayed, always to the currency's precision ("$0.00",
// "$20,060.40", "¥1,200"), so a column of amounts lines up.
func estimateMoney(minor *big.Int, currency string) (string, string) {
	s := minorDecimal(minor, decimalsOf(currency))
	whole, frac, hasFrac := strings.Cut(strings.TrimPrefix(s, "-"), ".")
	display := groupThousands(whole)
	if hasFrac {
		display += "." + frac
	}
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign = "-"
	}
	if symbol, ok := currencySymbols[strings.ToUpper(currency)]; ok {
		return s, sign + symbol + display
	}
	return s, sign + display + " " + strings.ToUpper(currency)
}

// groupThousands writes digits with a comma every three: "20060" is
// "20,060".
func groupThousands(digits string) string {
	if len(digits) <= 3 {
		return digits
	}
	var b strings.Builder
	head := len(digits) % 3
	if head > 0 {
		b.WriteString(digits[:head])
	}
	for i := head; i < len(digits); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

// minorDecimal writes an amount in smallest units as a decimal with the
// given places: 1234 with 2 is "12.34", 1234 with 0 is "1234".
func minorDecimal(minor *big.Int, places int) string {
	m := new(big.Int).Abs(minor)
	sign := ""
	if minor.Sign() < 0 {
		sign = "-"
	}
	if places == 0 {
		return sign + m.String()
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	whole, frac := new(big.Int).QuoRem(m, scale, new(big.Int))
	return fmt.Sprintf("%s%s.%0*d", sign, whole, places, frac)
}

// parseMinor reads an amount the estimate wrote itself, in the currency's
// smallest unit.
func parseMinor(s, currency string) *big.Int {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return new(big.Int)
	}
	return toMinor(r, currency)
}

// exactDecimal writes a rational exactly when it has a finite decimal
// form, and to 12 places otherwise, without trailing zeros.
func exactDecimal(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	d := new(big.Int).Set(r.Denom())
	places := 0
	for _, f := range []int64{2, 5} {
		n := 0
		for new(big.Int).Mod(d, big.NewInt(f)).Sign() == 0 {
			d.Quo(d, big.NewInt(f))
			n++
		}
		places = max(places, n)
	}
	if d.Cmp(big.NewInt(1)) != 0 {
		places = 12
	}
	s := r.FloatString(places)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}
