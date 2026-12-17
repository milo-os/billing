// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// Lines closing the account's price table about the standard prices.
const (
	standardColumnNote = "STANDARD is the public price for the same item, shown where it differs from yours."
	standardSameNote   = "Your prices are the standard prices."
	standardUnreadNote = "Standard prices couldn't be read, so they aren't compared."
)

// priceList is `billing prices` as JSON or YAML.
type priceList struct {
	BillingAccount string                        `json:"billingAccount"`
	Currency       string                        `json:"currency"`
	Discounts      *usagereport.DiscountsSummary `json:"discounts,omitempty"`
	Prices         []usagereport.PriceSummary    `json:"prices"`
}

// publicPriceList is `billing prices --public` as JSON or YAML.
type publicPriceList struct {
	// Published is false until staff publish the public price list.
	Published bool `json:"published"`
	usagereport.PublicPriceList
}

func newPricesCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	filter := usagereport.PriceFilter{}
	cmd := &cobra.Command{
		Use:   "prices",
		Short: "List what the billing account is charged: usage rates, fees and discounts",
		Long: `List the prices the billing account is charged at: the rate for every meter
(with tiers and free allowances), every fixed fee, and the discount on each.

These are your account's own prices, which can differ from the public price
list. Where one of your rates or fees differs from the public price for the
same item, higher or lower, the STANDARD column gives the public price beside
it. Prices are before discounts and taxes; the DISCOUNT column says what comes
off. Fees that are part of a contract are marked.

With --public, list Datum's public price list instead: what a new customer
pays, in the pricing page's sections and order, with every tier. It needs no
organization, project or billing account.`,
		Example: `  # Everything the account is charged for
  datumctl billing prices

  # Prices whose name, service or meter mentions egress
  datumctl billing prices --search egress

  # Only usage rates, or only fees
  datumctl billing prices --type usage
  datumctl billing prices --type fees

  # Datum's public price list
  datumctl billing prices --public
  datumctl billing prices --public --search egress -o yaml`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.Flags().StringVar(&filter.Search, "search", "", "Only prices whose name, service or meter contains this text")
	cmd.Flags().StringVar(&filter.Type, "type", "", "Only usage rates (usage) or fixed fees (fees)")
	public := cmd.Flags().Bool("public", false, "List Datum's public price list instead of the account's prices")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		filter.Type = strings.ToLower(filter.Type)
		switch filter.Type {
		case "", usagereport.PriceTypeUsage, usagereport.PriceTypeFees:
		default:
			return usageErrorf("unknown --type %q; use usage or fees", filter.Type)
		}
		if *public {
			if cmd.Flags().Changed("account") {
				return usageErrorf("--public shows the public price list, which isn't any account's; drop --account")
			}
			// Not resolveCommon: the public list needs no organization, and
			// --org and --project, which datumctl fills in, don't apply.
			format, err := outputFormat(cmd)
			if err != nil {
				return err
			}
			client, err := newAPI()
			if err != nil {
				return err
			}
			return runPublicPrices(cmd.Context(), out, client, format, filter)
		}
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runPrices(ctx, out, client, target, format, filter)
		})
	}
	return cmd
}

func runPrices(ctx context.Context, out io.Writer, client api, target billingAccount, format string, filter usagereport.PriceFilter) error {
	all := usagereport.SummarizePrices(target.account, usagereport.PriceFilter{})

	// Standard prices only add to the account's; failing to read them never
	// fails the command. Not published yet (nil) says nothing.
	var public *usagereport.PublicPrices
	unreadable := false
	if len(all) > 0 {
		pl, err := client.publicPriceList(ctx)
		unreadable = err != nil
		public = usagereport.NewPublicPrices(pl)
	}
	prices, compared := usagereport.ComparePrices(target.account, filter, public)

	list := priceList{
		BillingAccount: target.account.Name,
		Currency:       target.account.Spec.CurrencyCode,
		Discounts:      usagereport.SummarizeDiscounts(target.account),
		Prices:         prices,
	}
	return emit(out, format, list, func() error {
		_, _ = fmt.Fprintf(out, "Prices for billing account %s, before discounts and taxes\n\n", target.title())
		if len(list.Prices) == 0 {
			if len(all) > 0 {
				_, _ = fmt.Fprintln(out, "No prices match.")
			} else {
				_, _ = fmt.Fprintln(out, "This account's prices aren't published yet.")
			}
			return nil
		}
		withStandard := false
		for _, p := range list.Prices {
			withStandard = withStandard || p.Standard != nil
		}

		var rows [][]string
		for _, p := range list.Prices {
			service := p.Service
			if p.InContract {
				service = "Contract"
			}
			name := p.Name
			if p.Location != "" {
				name += " · " + p.Location
			}
			if !withStandard {
				lines := priceLines(p)
				rows = append(rows, []string{dash(service), name, lines[0], discountCell(p)})
				for _, line := range lines[1:] {
					rows = append(rows, []string{"", "", line, ""})
				}
				continue
			}
			lines := standardLines(p)
			// A dash says there's no standard price to compare; a price
			// whose standard starts on a later line leaves the cell blank.
			standard := lines[0][1]
			if p.Standard == nil {
				standard = dash(standard)
			}
			rows = append(rows, []string{dash(service), name, lines[0][0], standard, discountCell(p)})
			for _, line := range lines[1:] {
				rows = append(rows, []string{"", "", line[0], line[1], ""})
			}
		}
		header := []string{"SERVICE", "NAME", "PRICE", "DISCOUNT"}
		if withStandard {
			header = []string{"SERVICE", "NAME", "PRICE", "STANDARD", "DISCOUNT"}
		}
		if err := printTable(out, header, rows); err != nil {
			return err
		}
		if d := list.Discounts; d != nil {
			_, _ = fmt.Fprintf(out, "\n%s.\n", d.Summary)
		}
		switch {
		case withStandard:
			_, _ = fmt.Fprintf(out, "\n%s\n", standardColumnNote)
		case unreadable:
			_, _ = fmt.Fprintf(out, "\n%s\n", standardUnreadNote)
		case compared > 0:
			_, _ = fmt.Fprintf(out, "\n%s\n", standardSameNote)
		}
		return nil
	})
}

// standardLines pairs a price's lines with its standard price's, so a
// standard rate sits beside the account's rate for the same usage. A
// standard rate the account prices with its rate for everything else gets
// a line of its own.
func standardLines(p usagereport.PriceSummary) [][2]string {
	priced := priceLines(p)
	s := p.Standard
	if s == nil {
		return pairLines(priced, nil)
	}
	if len(s.Rates) == 0 {
		return pairTiers(priced, rateLines("", s.Price, s.PerHour, s.Tiers), p.Tiers, s.Tiers)
	}

	standard := map[string]usagereport.PriceRate{}
	for _, r := range s.Rates {
		standard[r.For] = r
	}
	if len(p.Rates) == 0 {
		// The account's rates read as one price; every standard rate says
		// which usage it's for, on lines of its own.
		lines := pairLines(priced, nil)
		for _, r := range s.Rates {
			lines = append(lines, pairLines(nil, rateLines(r.For+": ", r.Price, r.PerHour, r.Tiers))...)
		}
		return lines
	}
	var lines [][2]string
	for _, r := range p.Rates {
		var std []string
		var stdTiers []usagereport.PriceTier
		if sr, ok := standard[r.For]; ok {
			std, stdTiers = rateLines("", sr.Price, sr.PerHour, sr.Tiers), sr.Tiers
			delete(standard, r.For)
		}
		lines = append(lines, pairTiers(rateLines(r.For+": ", r.Price, r.PerHour, r.Tiers), std, r.Tiers, stdTiers)...)
	}
	for _, r := range s.Rates {
		if _, left := standard[r.For]; left {
			lines = append(lines, pairLines(nil, rateLines(r.For+": ", r.Price, r.PerHour, r.Tiers))...)
		}
	}
	return lines
}

// pairTiers lays a rate's lines beside its standard rate's. Tiers sit side
// by side only when both have the same ranges; otherwise the standard tiers
// start below the account's, so no tier reads as the other's counterpart.
func pairTiers(own, standard []string, ownTiers, standardTiers []usagereport.PriceTier) [][2]string {
	if len(ownTiers) > 0 && len(standardTiers) > 0 && !sameRanges(ownTiers, standardTiers) {
		return append(pairLines(own, nil), pairLines(nil, standard)...)
	}
	return pairLines(own, standard)
}

func sameRanges(a, b []usagereport.PriceTier) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Range != b[i].Range {
			return false
		}
	}
	return true
}

// pairLines lays two columns of lines side by side.
func pairLines(left, right []string) [][2]string {
	n := max(len(left), len(right))
	out := make([][2]string, n)
	for i := range n {
		if i < len(left) {
			out[i][0] = left[i]
		}
		if i < len(right) {
			out[i][1] = right[i]
		}
	}
	return out
}

// priceLines writes a price over as many lines as it has tiers or rates.
func priceLines(p usagereport.PriceSummary) []string {
	if p.Type != "Usage" {
		line := feePrice(p)
		var details []string
		switch p.Billed {
		case "Once":
			details = append(details, "one-time")
		case "":
		default:
			details = append(details, "billed "+strings.ToLower(p.Billed))
		}
		if p.Duration != "" {
			details = append(details, strings.ToLower(p.Duration))
		}
		if len(details) > 0 {
			line += ", " + strings.Join(details, ", ")
		}
		return []string{line}
	}

	if len(p.Rates) == 0 {
		if lines := rateLines("", p.Price, p.PerHour, p.Tiers); len(lines) > 0 && lines[0] != "" {
			return lines
		}
		return []string{"—"}
	}
	var lines []string
	for _, r := range p.Rates {
		lines = append(lines, rateLines(r.For+": ", r.Price, r.PerHour, r.Tiers)...)
	}
	return lines
}

// rateLines writes one rate: a flat rate on one line, per hour when it has
// that, or a line per tier.
func rateLines(prefix, price, perHour string, tiers []usagereport.PriceTier) []string {
	if len(tiers) == 0 {
		if perHour != "" {
			price = perHour
		}
		return []string{prefix + price}
	}
	var lines []string
	for _, t := range tiers {
		price := t.Price
		if t.PerHour != "" {
			price = t.PerHour
		}
		lines = append(lines, fmt.Sprintf("%s%s: %s", prefix, t.Range, price))
	}
	return lines
}

func runPublicPrices(ctx context.Context, out io.Writer, client api, format string, filter usagereport.PriceFilter) error {
	pl, err := client.publicPriceList(ctx)
	if err != nil {
		return err
	}
	list := publicPriceList{Published: pl != nil, PublicPriceList: usagereport.SummarizePublicPrices(pl, filter)}
	return emit(out, format, list, func() error {
		if pl == nil {
			_, _ = fmt.Fprintln(out, "The public price list isn't published yet.")
			return nil
		}
		return renderPublicPrices(out, list.PublicPriceList, pl)
	})
}

// notOnPage heads the hidden prices: billed, but left off the pricing page.
const notOnPage = "Not on the page"

func renderPublicPrices(out io.Writer, l usagereport.PublicPriceList, pl *billingv1alpha1.PriceList) error {
	currencies := map[string]bool{}
	each := func(fn func(item usagereport.PublicPriceItem)) {
		for _, s := range l.Sections {
			for _, item := range s.Items {
				fn(item)
			}
		}
		for _, item := range l.Hidden {
			fn(item)
		}
	}
	each(func(item usagereport.PublicPriceItem) {
		if item.Currency != "" {
			currencies[item.Currency] = true
		}
	})
	mixed := len(currencies) > 1
	if len(currencies) == 1 {
		for c := range currencies {
			_, _ = fmt.Fprintf(out, "Public prices in %s, before discounts and taxes\n\n", c)
		}
	} else {
		_, _ = fmt.Fprint(out, "Public prices, before discounts and taxes\n\n")
	}

	if len(l.Sections) == 0 && len(l.Hidden) == 0 {
		all := usagereport.SummarizePublicPrices(pl, usagereport.PriceFilter{})
		if len(all.Sections) > 0 || len(all.Hidden) > 0 {
			_, _ = fmt.Fprintln(out, "No public prices match.")
		} else {
			_, _ = fmt.Fprintln(out, "The public price list has no prices yet.")
		}
		return nil
	}

	var rows [][]string
	add := func(section string, items []usagereport.PublicPriceItem) {
		for i, item := range items {
			title := ""
			if i == 0 {
				title = section
			}
			lines := publicItemLines(item)
			if mixed && item.Currency != "" {
				lines[0] += " (" + item.Currency + ")"
			}
			rows = append(rows, []string{title, item.Name, lines[0]})
			for _, line := range lines[1:] {
				rows = append(rows, []string{"", "", line})
			}
		}
	}
	for _, s := range l.Sections {
		add(s.Title, s.Items)
	}
	add(notOnPage, l.Hidden)
	if err := printTable(out, []string{"SECTION", "ITEM", "PRICE"}, rows); err != nil {
		return err
	}

	var notes []string
	each(func(item usagereport.PublicPriceItem) {
		if item.ContactUsNote != "" {
			notes = append(notes, item.ContactUsNote)
		}
	})
	if n := l.UnlistedPrices; n > 0 {
		notes = append(notes, fmt.Sprintf("%d billed %s listed yet.", n, plural(n, "price isn't", "prices aren't")))
	}
	if len(notes) > 0 {
		_, _ = fmt.Fprintf(out, "\n%s\n", strings.Join(notes, "\n"))
	}
	return nil
}

// publicItemLines writes an item's price as the list has it: its display
// for a flat rate, a fee, a free or an announced item, and every tier and
// rate in full otherwise.
func publicItemLines(item usagereport.PublicPriceItem) []string {
	if item.NotBilled {
		return []string{item.Display + " (announced, not billed yet)"}
	}
	rates := item.Rates
	if len(rates) == 0 || (len(rates) == 1 && len(rates[0].Tiers) == 0 && rates[0].For == "") {
		display := item.Display
		// The hourly figure reads better than a per-second rate, unless
		// staff wrote the item's price their own way.
		if item.PerHour != "" && len(rates) == 1 && item.Display == rates[0].Display {
			display = item.PerHour
		}
		return []string{dash(display)}
	}
	tiers := func(t []usagereport.PublicPriceTier) []usagereport.PriceTier {
		out := make([]usagereport.PriceTier, 0, len(t))
		for _, band := range t {
			out = append(out, usagereport.PriceTier{Range: band.Range, Price: band.Display, PerHour: band.PerHour})
		}
		return out
	}
	var lines []string
	for _, r := range rates {
		prefix := ""
		if r.For != "" {
			prefix = r.For + ": "
		}
		lines = append(lines, rateLines(prefix, r.Display, r.PerHour, tiers(r.Tiers))...)
	}
	return lines
}
