// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"go.miloapis.com/billing/internal/usagereport"
)

// priceList is `billing prices` as JSON or YAML.
type priceList struct {
	BillingAccount string                        `json:"billingAccount"`
	Currency       string                        `json:"currency"`
	Discounts      *usagereport.DiscountsSummary `json:"discounts,omitempty"`
	Prices         []usagereport.PriceSummary    `json:"prices"`
}

func newPricesCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	filter := usagereport.PriceFilter{}
	cmd := &cobra.Command{
		Use:   "prices",
		Short: "List what the billing account is charged: usage rates, fees and discounts",
		Long: `List the prices the billing account is charged at: the rate for every meter
(with tiers and free allowances), every fixed fee, and the discount on each.

These are your account's own prices, which can differ from the public price
list. They are before discounts and taxes; the DISCOUNT column says what comes
off. Fees that are part of a contract are marked.`,
		Example: `  # Everything the account is charged for
  datumctl billing prices

  # Prices whose name, service or meter mentions egress
  datumctl billing prices --search egress

  # Only usage rates, or only fees
  datumctl billing prices --type usage
  datumctl billing prices --type fees`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.Flags().StringVar(&filter.Search, "search", "", "Only prices whose name, service or meter contains this text")
	cmd.Flags().StringVar(&filter.Type, "type", "", "Only usage rates (usage) or fixed fees (fees)")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		filter.Type = strings.ToLower(filter.Type)
		switch filter.Type {
		case "", usagereport.PriceTypeUsage, usagereport.PriceTypeFees:
		default:
			return usageErrorf("unknown --type %q; use usage or fees", filter.Type)
		}
		return accountCommand(cmd, newAPI, *name, func(_ context.Context, _ api, target billingAccount, format string) error {
			return runPrices(out, target, format, filter)
		})
	}
	return cmd
}

func runPrices(out io.Writer, target billingAccount, format string, filter usagereport.PriceFilter) error {
	list := priceList{
		BillingAccount: target.account.Name,
		Currency:       target.account.Spec.CurrencyCode,
		Discounts:      usagereport.SummarizeDiscounts(target.account),
		Prices:         usagereport.SummarizePrices(target.account, filter),
	}
	return emit(out, format, list, func() error {
		_, _ = fmt.Fprintf(out, "Prices for billing account %s, before discounts and taxes\n\n", target.title())
		if len(list.Prices) == 0 {
			if len(usagereport.SummarizePrices(target.account, usagereport.PriceFilter{})) > 0 {
				_, _ = fmt.Fprintln(out, "No prices match.")
			} else {
				_, _ = fmt.Fprintln(out, "This account's prices aren't published yet.")
			}
			return nil
		}
		var rows [][]string
		for _, p := range list.Prices {
			lines := priceLines(p)
			service := p.Service
			if p.InContract {
				service = "Contract"
			}
			rows = append(rows, []string{dash(service), p.Name, lines[0], discountCell(p)})
			for _, line := range lines[1:] {
				rows = append(rows, []string{"", "", line, ""})
			}
		}
		if err := printTable(out, []string{"SERVICE", "NAME", "PRICE", "DISCOUNT"}, rows); err != nil {
			return err
		}
		if d := list.Discounts; d != nil {
			_, _ = fmt.Fprintf(out, "\n%s.\n", d.Summary)
		}
		return nil
	})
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

	rate := func(prefix, price, perHour string, tiers []usagereport.PriceTier) []string {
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
	if len(p.Rates) == 0 {
		if lines := rate("", p.Price, p.PerHour, p.Tiers); len(lines) > 0 && lines[0] != "" {
			return lines
		}
		return []string{"—"}
	}
	var lines []string
	for _, r := range p.Rates {
		lines = append(lines, rate(r.For+": ", r.Price, r.PerHour, r.Tiers)...)
	}
	return lines
}
