// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/number"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// Billing copies every pricing in the account's Offer onto
// BillingAccount.status.prices, and what's known of each fee onto
// status.services (status.contract, before it had that), because customers
// can't read the Offer. The summaries
// here write them the way the cloud portal's Billing page and the public
// pricing page do. A pricing's SKU is internal and is never copied into a
// summary.

// PriceTier is one band of a tiered rate.
type PriceTier struct {
	// Range is the usage the band covers, e.g. "0 – 200 GB" or "150 TB+".
	Range string `json:"range"`
	// Price is the band's rate, e.g. "$0.05 per GB", or "Free".
	Price   string `json:"price"`
	PerHour string `json:"perHour,omitempty"`
}

// PriceRate is a usage rate that applies to one value of a dimension.
type PriceRate struct {
	// For says which usage the rate prices, e.g. "model: claude-sonnet-4-6",
	// or "Everything else" for the rate after the matched ones.
	For     string      `json:"for"`
	Price   string      `json:"price,omitempty"`
	PerHour string      `json:"perHour,omitempty"`
	Tiers   []PriceTier `json:"tiers,omitempty"`
}

// PriceSummary is one thing a billing account is charged for: a usage rate
// or a fixed fee, before its discount.
type PriceSummary struct {
	// Name is the price's label, as invoices show it.
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	// Location is where a fee is supplied: its city, such as "Dallas", or a
	// Location's name when billing doesn't say. The same fee is listed once
	// for each.
	Location string `json:"location,omitempty"`
	// Type is Usage for metered usage billed at rates, OneTime for a fee
	// charged once, or Recurring for a fee charged every interval.
	Type string `json:"type"`
	// Meter is the meter a usage price bills, by its meter name.
	Meter string `json:"meter,omitempty"`
	// Price is a flat usage rate ("$0.05 per GB", "$1.00 per million
	// requests") or what a fee charges ("$5,000", "$1,200 / month"). A
	// usage price with tiers or per-dimension rates has those instead.
	Price string `json:"price,omitempty"`
	// PerHour is a per-second rate again per hour.
	PerHour string      `json:"perHour,omitempty"`
	Tiers   []PriceTier `json:"tiers,omitempty"`
	Rates   []PriceRate `json:"rates,omitempty"`
	// Quantity is how a fee's amount is made up, e.g. "4 × $300 / port".
	Quantity string `json:"quantity,omitempty"`
	// Billed is when a fee is invoiced: "Once", "In advance" (at the start
	// of each period) or "In arrears" (at its end, with that period's
	// usage). Unset when billing doesn't say.
	Billed string `json:"billed,omitempty"`
	// Duration is how long a recurring fee runs, e.g. "For 36 months".
	// Unset for a fee without an end.
	Duration string `json:"duration,omitempty"`
	EndsAt   string `json:"endsAt,omitempty"`
	// ServicePeriod is the dates a one-time fee is for, when they aren't
	// the day it's charged.
	ServicePeriod string `json:"servicePeriod,omitempty"`
	Description   string `json:"description,omitempty"`
	// InContract marks a fee that is part of the account's contract.
	InContract bool `json:"inContract,omitempty"`
	// DiscountPercent is the whole-number discount off the price. The
	// price itself is before it.
	DiscountPercent int32 `json:"discountPercent,omitempty"`
	// PriceAfterDiscount is what a discounted fee comes to.
	PriceAfterDiscount string `json:"priceAfterDiscount,omitempty"`
	// Standard is the public price for the same meter or fee, set only
	// where it differs from this one, whether higher or lower.
	Standard *StandardPrice `json:"standard,omitempty"`
}

// PriceFilter narrows a price list.
type PriceFilter struct {
	// Search keeps prices whose name, service or meter contains it,
	// ignoring case.
	Search string
	// Type keeps "usage" prices or "fees"; empty keeps both.
	Type string
}

// Price list types for PriceFilter.Type.
const (
	PriceTypeUsage = "usage"
	PriceTypeFees  = "fees"
)

// SummarizePrices lists everything the account is charged for, in the
// portal's order: the contract's fees, then other fees on the plan, then
// usage rates by service and name. It is empty when billing publishes no
// prices, which is the case until the account's plan is published.
func SummarizePrices(a *billingv1alpha1.BillingAccount, filter PriceFilter) []PriceSummary {
	prices, _ := ComparePrices(a, filter, nil)
	return prices
}

// SummarizePricesWithStandard is SummarizePrices with each price's Standard
// set where the public price for the same item differs. A nil public
// compares nothing.
func SummarizePricesWithStandard(a *billingv1alpha1.BillingAccount, filter PriceFilter, public *PublicPrices) []PriceSummary {
	prices, _ := ComparePrices(a, filter, public)
	return prices
}

// ComparePrices is SummarizePricesWithStandard, also counting how many of
// the listed prices had a public price to compare with. A reader says the
// account's prices are the standard ones only when that count is above zero
// and no price has a Standard: an empty Standard alone can also mean
// nothing was compared.
func ComparePrices(a *billingv1alpha1.BillingAccount, filter PriceFilter, public *PublicPrices) (prices []PriceSummary, compared int) {
	type entry struct {
		summary  PriceSummary
		compared bool
	}
	discounts := discountsByPricing(a)
	inContract := map[string]bool{}
	var all []entry

	services := map[string]billingv1alpha1.BillingAccountService{}
	for _, svc := range a.Status.Services {
		services[svc.Key] = svc
	}
	// Billing that lists the account's services says as much about each fee
	// there as on the contract, and more.
	if contract := a.Status.Contract; contract != nil && len(services) == 0 {
		for _, fee := range contract.Fees {
			key := lineKey(fee.Key, fee.Name)
			inContract[key] = true
			s := contractFeeSummary(fee, discounts[key])
			s.InContract = true
			// A contract's fees are negotiated, so they never have a
			// standard price.
			all = append(all, entry{summary: s})
		}
	}
	for _, p := range a.Status.Prices {
		if p.ChargeType != billingv1alpha1.ChargeTypeUsage && !inContract[lineKey(p.Key, p.Name)] {
			e := entry{summary: planFeeSummary(p)}
			if svc, ok := services[lineKey(p.Key, p.Name)]; ok {
				e.summary = serviceSummary(svc).PriceSummary
				// Having two of something isn't a different price.
				p.Quantity = 0
			}
			e.summary.Standard, e.compared = public.standardFee(p)
			all = append(all, e)
		}
	}
	var usage []entry
	for _, p := range a.Status.Prices {
		if p.ChargeType == billingv1alpha1.ChargeTypeUsage {
			e := entry{summary: usagePriceSummary(p)}
			e.summary.Standard, e.compared = public.standardUsage(p)
			usage = append(usage, e)
		}
	}
	sort.SliceStable(usage, func(i, j int) bool {
		if usage[i].summary.Service != usage[j].summary.Service {
			return usage[i].summary.Service < usage[j].summary.Service
		}
		return usage[i].summary.Name < usage[j].summary.Name
	})
	all = append(all, usage...)

	prices = []PriceSummary{}
	for _, e := range all {
		if filter.matches(e.summary) {
			prices = append(prices, e.summary)
			if e.compared {
				compared++
			}
		}
	}
	return prices, compared
}

func (f PriceFilter) matches(p PriceSummary) bool {
	return f.match(p.Type, p.Name, p.Service, p.Meter)
}

// match keeps a price of charge type typ when it is of the filter's type and
// one of fields contains the search text.
func (f PriceFilter) match(typ string, fields ...string) bool {
	isUsage := typ == string(billingv1alpha1.ChargeTypeUsage)
	switch f.Type {
	case PriceTypeUsage:
		if !isUsage {
			return false
		}
	case PriceTypeFees:
		if isUsage {
			return false
		}
	}
	if f.Search == "" {
		return true
	}
	want := strings.ToLower(f.Search)
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), want) {
			return true
		}
	}
	return false
}

// lineKey is what tells an Offer's lines apart: its key, or its pricing's
// name.
func lineKey(key, name string) string {
	if key != "" {
		return key
	}
	return name
}

// discountsByPricing is each line's discount by its lineKey, from the
// prices and, for a line that isn't among them, from status.discounts.
func discountsByPricing(a *billingv1alpha1.BillingAccount) map[string]int32 {
	out := map[string]int32{}
	for _, d := range a.Status.Discounts {
		out[lineKey(d.Key, d.Name)] = d.Percentage
	}
	for _, p := range a.Status.Prices {
		out[lineKey(p.Key, p.Name)] = p.DiscountPercentage
	}
	return out
}

func usagePriceSummary(p billingv1alpha1.BillingAccountPrice) PriceSummary {
	s := PriceSummary{
		Name:            label(p.DisplayName, p.Name),
		Service:         serviceLabel(p.ServiceRef),
		Type:            string(p.ChargeType),
		Meter:           p.Metric,
		DiscountPercent: p.DiscountPercentage,
	}
	unit := parseRateUnit(p.PricingUnit)
	matched := false
	for _, r := range p.Rates {
		matched = matched || r.Match != nil
	}
	rates := make([]PriceRate, 0, len(p.Rates))
	for _, r := range p.Rates {
		rate := PriceRate{}
		switch {
		case r.Match != nil:
			rate.For = r.Match.Dimension + ": " + r.Match.Value
		case matched:
			// Billing applies the first matching rate, so a rate without a
			// match after matched ones covers everything else.
			rate.For = "Everything else"
		}
		if len(r.Tiered) > 0 {
			rate.Tiers = tiers(r.Tiered, unit, p.Currency)
		} else {
			rate.Price, rate.PerHour = formatRate(ParseDecimal(r.Flat), unit, p.Currency)
		}
		rates = append(rates, rate)
	}
	// Rates that differ only by dimension but cost the same read as one.
	if len(rates) > 0 && (len(rates) == 1 || sameRates(rates)) {
		s.Price, s.PerHour, s.Tiers = rates[0].Price, rates[0].PerHour, rates[0].Tiers
	} else {
		s.Rates = rates
	}
	return s
}

func sameRates(rates []PriceRate) bool {
	key := func(r PriceRate) string { return fmt.Sprintf("%s|%s|%v", r.Price, r.PerHour, r.Tiers) }
	for _, r := range rates[1:] {
		if key(r) != key(rates[0]) {
			return false
		}
	}
	return true
}

func tiers(bands []billingv1alpha1.PricingTierBand, unit rateUnit, currency string) []PriceTier {
	out := make([]PriceTier, 0, len(bands))
	from := ""
	for i, band := range bands {
		t := PriceTier{Range: tierRange(from, band.UpTo, i == 0, unit)}
		t.Price, t.PerHour = formatRate(ParseDecimal(band.Rate), unit, currency)
		out = append(out, t)
		from = band.UpTo
	}
	return out
}

// fee is what a contract fee and a fee on the plan have in common.
type fee struct {
	name, displayName, serviceRef string
	chargeType                    billingv1alpha1.ChargeType
	amount, currency, pricingUnit string
	quantity                      int32
	interval                      billingv1alpha1.ChargeInterval
	discount                      int32
}

var intervalSuffix = map[billingv1alpha1.ChargeInterval]string{
	billingv1alpha1.ChargeIntervalMonthly:   " / month",
	billingv1alpha1.ChargeIntervalQuarterly: " / quarter",
	billingv1alpha1.ChargeIntervalAnnual:    " / year",
}

var intervalPeriods = map[billingv1alpha1.ChargeInterval][2]string{
	billingv1alpha1.ChargeIntervalMonthly:   {"month", "months"},
	billingv1alpha1.ChargeIntervalQuarterly: {"quarter", "quarters"},
	billingv1alpha1.ChargeIntervalAnnual:    {"year", "years"},
}

// summary is the fee as the customer is charged it. Billing publishes the
// unit amount and how many are charged (1 when unset), so the total is
// worked out here, to the cent.
func (f fee) summary() PriceSummary {
	s := PriceSummary{
		Name:            label(f.displayName, f.name),
		Service:         serviceLabel(f.serviceRef),
		Type:            string(f.chargeType),
		DiscountPercent: f.discount,
	}
	suffix := ""
	if f.chargeType == billingv1alpha1.ChargeTypeRecurring {
		suffix = intervalSuffix[f.intervalOrMonthly()]
	} else {
		s.Billed = "Once"
	}
	quantity := max(f.quantity, 1)
	unit := ParseDecimal(f.amount)
	total := math.Round(unit*float64(quantity)*100) / 100
	s.Price = FormatAmount(total, f.currency) + suffix

	unitPrice := FormatAmount(unit, f.currency)
	switch {
	case f.pricingUnit != "":
		s.Quantity = fmt.Sprintf("%d × %s / %s", quantity, unitPrice, f.pricingUnit)
	case quantity > 1:
		s.Quantity = fmt.Sprintf("%d × %s", quantity, unitPrice)
	}
	if f.discount > 0 {
		after := math.Round(total*float64(100-f.discount)) / 100
		s.PriceAfterDiscount = FormatAmount(after, f.currency) + suffix
	}
	return s
}

func (f fee) intervalOrMonthly() billingv1alpha1.ChargeInterval {
	if _, ok := intervalSuffix[f.interval]; ok {
		return f.interval
	}
	return billingv1alpha1.ChargeIntervalMonthly
}

func planFeeSummary(p billingv1alpha1.BillingAccountPrice) PriceSummary {
	s := fee{
		name: p.Name, displayName: p.DisplayName, serviceRef: p.ServiceRef, chargeType: p.ChargeType,
		amount: p.Amount, currency: p.Currency, pricingUnit: p.PricingUnit, quantity: p.Quantity,
		interval: p.Interval, discount: p.DiscountPercentage,
	}.summary()
	s.Location = p.Location
	return s
}

func contractFeeSummary(c billingv1alpha1.BillingAccountContractFee, discount int32) PriceSummary {
	f := fee{
		name: c.Name, displayName: c.DisplayName, serviceRef: c.ServiceRef, chargeType: c.ChargeType,
		amount: c.Amount, currency: c.Currency, pricingUnit: c.PricingUnit, quantity: c.Quantity,
		interval: c.Interval, discount: discount,
	}
	s := f.summary()
	s.Description, s.Location = c.Description, c.Location
	if c.ChargeType == billingv1alpha1.ChargeTypeRecurring {
		// Billing reads a recurring fee as in advance unless it says otherwise.
		s.Billed = "In advance"
		if c.BillingTiming == billingv1alpha1.BillingTimingInArrears {
			s.Billed = "In arrears"
		}
		if c.Periods > 0 {
			names := intervalPeriods[f.intervalOrMonthly()]
			name := names[1]
			if c.Periods == 1 {
				name = names[0]
			}
			s.Duration = fmt.Sprintf("For %d %s", c.Periods, name)
		}
		s.EndsAt = dateOf(c.EndsAt)
	}
	if p := c.ServicePeriod; p != nil && p.Start != "" {
		s.ServicePeriod = p.Start + " to " + p.End
	}
	return s
}

func label(displayName, name string) string {
	if displayName != "" {
		return displayName
	}
	return name
}

// serviceLabel is a pricing's service as usage reports name it; empty for a
// fee that isn't for any one service.
func serviceLabel(serviceRef string) string {
	if serviceRef == "" {
		return ""
	}
	return ServiceName(serviceRef)
}

// DiscountItem is one price's discount.
type DiscountItem struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Percent int32  `json:"percent"`
}

// DiscountsSummary is the discounts on a billing account's prices.
type DiscountsSummary struct {
	// Summary says it in a few words, e.g. "20% off every price".
	Summary string `json:"summary"`
	// Percent is set when every price has the same discount.
	Percent int32 `json:"percent,omitempty"`
	// Items lists the discounted prices when they differ.
	Items []DiscountItem `json:"items,omitempty"`
}

// SummarizeDiscounts describes the account's discounts the way the portal's
// discounts card does: one percentage when every price has the same, else
// the discounted prices by name. Nil when nothing is discounted.
func SummarizeDiscounts(a *billingv1alpha1.BillingAccount) *DiscountsSummary {
	all := a.Status.Discounts
	var discounted []DiscountItem
	uniform := true
	for _, d := range all {
		if d.Percentage > 0 {
			discounted = append(discounted, DiscountItem{
				Name: label(d.DisplayName, d.Name), Service: serviceLabel(d.ServiceRef), Percent: d.Percentage,
			})
		}
		uniform = uniform && d.Percentage == all[0].Percentage
	}
	if len(discounted) == 0 {
		return nil
	}
	if uniform {
		return &DiscountsSummary{
			Summary: fmt.Sprintf("%d%% off every price on the account", discounted[0].Percent),
			Percent: discounted[0].Percent,
		}
	}
	sort.SliceStable(discounted, func(i, j int) bool { return discounted[i].Name < discounted[j].Name })
	return &DiscountsSummary{
		Summary: fmt.Sprintf("Discounts on %d of the account's %d prices", len(discounted), len(all)),
		Items:   discounted,
	}
}

// FormatAmount renders an amount the way the portal's billing pages write
// fees: whole amounts without cents ("$5,000"), others to the cent
// ("$12.50").
func FormatAmount(amount float64, currency string) string {
	if amount == math.Trunc(amount) {
		return formatCurrency(amount, currency, 0, 0)
	}
	return formatCurrency(amount, currency, 2, 2)
}

// formatCurrency renders an amount with between minDigits and maxDigits
// decimals.
func formatCurrency(amount float64, currency string, minDigits, maxDigits int) string {
	s := printer.Sprint(number.Decimal(amount, number.MinFractionDigits(minDigits), number.MaxFractionDigits(maxDigits)))
	if symbol, ok := currencySymbols[currency]; ok {
		return symbol + s
	}
	return s + " " + currency
}

func formatCount(v float64) string {
	return printer.Sprint(number.Decimal(v, number.MaxFractionDigits(3)))
}

var unitWords = map[string]string{
	"vcpu": "vCPU", "gib": "GiB", "gb": "GB", "mib": "MiB", "mb": "MB", "tib": "TiB", "tb": "TB",
}

// largerDataUnit is the next data unit up and how many of this one make it:
// decimal for GB, binary for GiB.
var largerDataUnit = map[string]struct {
	unit string
	size float64
}{
	"GB": {"TB", 1000}, "MB": {"GB", 1000}, "GiB": {"TiB", 1024}, "MiB": {"GiB", 1024},
}

var timeUnits = map[string]bool{"second": true, "minute": true, "hour": true, "day": true, "month": true}

// FormatPricingUnit writes a pricing unit's well-known words in their usual
// capitals: "vcpu-second" is "vCPU-second", "gb" is "GB".
func FormatPricingUnit(unit string) string {
	var b strings.Builder
	word := func(w string) {
		if known, ok := unitWords[strings.ToLower(w)]; ok {
			w = known
		}
		b.WriteString(w)
	}
	start := 0
	for i, r := range unit {
		if r == '-' || r == ' ' {
			word(unit[start:i])
			b.WriteRune(r)
			start = i + 1
		}
	}
	word(unit[start:])
	return b.String()
}

// rateUnit is what a rate is per, split from the pricing unit:
// "vcpu-second" is a vCPU per second, "GB" is data, "request" is a count.
type rateUnit struct {
	// thing is "vCPU", "GiB" or "request"; empty when the pricing has no unit.
	thing string
	// per is "second" for "vcpu-second"; empty when usage isn't priced over time.
	per string
	// counted things (requests, tokens) read best per million.
	counted bool
}

func parseRateUnit(pricingUnit string) rateUnit {
	parts := strings.Split(FormatPricingUnit(pricingUnit), "-")
	last := strings.ToLower(parts[len(parts)-1])
	u := rateUnit{thing: strings.Join(parts, "-")}
	if len(parts) > 1 && timeUnits[last] {
		u.per = last
		u.thing = strings.Join(parts[:len(parts)-1], "-")
	}
	// Unit words like GB or vCPU are written in capitals; counted things aren't.
	u.counted = u.per == "" && u.thing != "" && u.thing == strings.ToLower(u.thing)
	return u
}

func plural(word string) string {
	if strings.HasSuffix(strings.ToLower(word), "s") {
		return word
	}
	return word + "s"
}

// formatRate writes a rate as the pricing page does: per million for tiny
// rates on counted things ("$1.00 per million requests"), to eight places
// per second with the hourly rate beside it ("$0.00001400 per vCPU per
// second", "$0.0504 per vCPU per hour"), otherwise per unit ("$0.05 per
// GB").
func formatRate(value float64, unit rateUnit, currency string) (price, perHour string) {
	if value == 0 {
		return "Free", ""
	}
	thing := ""
	if unit.thing != "" {
		thing = " per " + unit.thing
	}
	switch {
	case unit.per == "second":
		return formatCurrency(value, currency, 8, 8) + thing + " per second",
			formatCurrency(value*3600, currency, 2, 4) + thing + " per hour"
	case unit.per != "":
		return formatCurrency(value, currency, 2, 6) + thing + " per " + unit.per, ""
	case unit.counted && value < 0.01:
		return formatCurrency(value*1_000_000, currency, 2, 4) + " per million " + plural(unit.thing), ""
	}
	return formatCurrency(value, currency, 2, 6) + thing, ""
}

// tierBound is a tier boundary with its unit: 10,000 GB is "10" TB, 10,240
// GiB is "10" TiB, 500,000 requests is "500K".
func tierBound(raw string, unit rateUnit) (n, of string) {
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return raw, unit.thing
	}
	if larger, ok := largerDataUnit[unit.thing]; ok && value >= larger.size && math.Mod(value, larger.size) == 0 {
		return formatCount(value / larger.size), larger.unit
	}
	if unit.counted {
		things := plural(unit.thing)
		for _, scale := range []struct {
			size   float64
			suffix string
		}{{1e9, "B"}, {1e6, "M"}, {1e3, "K"}} {
			if value >= scale.size && math.Mod(value, scale.size/10) == 0 {
				return formatCount(value/scale.size) + scale.suffix, things
			}
		}
		return formatCount(value), things
	}
	return formatCount(value), unit.thing
}

func withUnit(n, unit string) string {
	if unit == "" {
		return n
	}
	return n + " " + unit
}

// tierRange is "0 – 200 GB", "200 GB – 10 TB", "10 – 150 TB" or "150 TB+".
func tierRange(from, upTo string, first bool, unit rateUnit) string {
	if upTo == "" {
		if first {
			return "All usage"
		}
		return withUnit(tierBound(from, unit)) + "+"
	}
	if first {
		from = "0"
	}
	endN, endUnit := tierBound(upTo, unit)
	startN, startUnit := tierBound(from, unit)
	// Only write the unit once when both ends share it.
	if first || startUnit == endUnit {
		return startN + " – " + withUnit(endN, endUnit)
	}
	return withUnit(startN, startUnit) + " – " + withUnit(endN, endUnit)
}

// longDate writes a date for a sentence, e.g. "18 April 2029".
func longDate(t metav1.Time) string {
	return t.UTC().Format("2 January 2006")
}

func longDatePtr(t *metav1.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return longDate(*t)
}

func reached(t *metav1.Time, now time.Time) bool {
	return t != nil && !t.IsZero() && !now.Before(t.Time)
}
