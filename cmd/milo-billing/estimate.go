// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"go.miloapis.com/billing/internal/usagereport"
)

// estimateResult is `billing estimate` as JSON or YAML.
type estimateResult struct {
	// BillingAccount is the account whose prices were used; empty for an
	// estimate at public prices.
	BillingAccount string `json:"billingAccount,omitempty"`
	// Public is true for an estimate at Datum's public prices.
	Public bool `json:"public"`
	usagereport.Estimate
}

// Notes the command adds to an estimate.
const (
	noteStandardUnread = "Standard prices and price list item names couldn't be read, so standard prices aren't " +
		"compared and usage can only be named by meter."
	errNotPublishedEstimate = "this account's prices aren't published yet, so there's nothing to estimate with; " +
		"--public estimates at Datum's public prices"
)

// usageArg is ITEM[dimension=value,...]=QUANTITY. ITEM may be a title with
// spaces ("Egress data").
var usageArg = regexp.MustCompile(`^([^\[\]=]*[^\[\]=\s])\s*(?:\[([^\]]*)\])?\s*=([^=]*)$`)

func newEstimateCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	var usageFlags []string
	cmd := &cobra.Command{
		Use:   "estimate",
		Short: "Estimate a month's cost from expected usage",
		Long: `Estimate what a month of expected usage costs: a line per item with the usage,
each tier it reaches with its rate and amount, and any discount, then the total
before and after discounts. It uses the billing account's own prices, with the
standard public price beside any that differ, or Datum's public prices with
--public.

Give each kind of usage as --usage 'ITEM=QUANTITY'. ITEM is a price list item,
by its key (egress, the item field of datumctl billing prices --public -o json)
or its title ('Egress data'), a meter name, or a price's name. QUANTITY is in
the price's unit, and also takes:

  - data units as the price tables count them, a TB being 1,000 GB and a TiB
    1,024 GiB: 600TB
  - time units for a price over time, as that thing times hours: 4380h of a
    per-second vCPU price is 4,380 vCPU-hours (six vCPUs for a 730-hour month)
  - K, M, B and T (in capitals) for thousands up to trillions: 50M

Where a rate depends on a dimension, name the value in brackets:
--usage 'memory[region=eu]=730'. Without it, the rate for everything else
applies. Usage of the same rate is added together, so it shares one free
allowance and one set of tiers, as on an invoice.

Fixed fees are left out unless --include-fees is given; then recurring fees
count as a month's share and one-time fees are listed but not counted.

Each tier is rounded to the cent and discounted the way an invoice line is, so
for the same usage an invoice comes to the same amounts. When some usage has no
price, the figure is a subtotal, never a total, and what couldn't be priced is
listed. An estimate is before tax and credits; it isn't a quote.`,
		Example: `  # A month of expected usage, at the account's prices
  datumctl billing estimate --usage 'egress=800GB' --usage 'vcpu=4380h'

  # A rate that depends on the region
  datumctl billing estimate --usage 'memory[region=eu]=730'

  # At Datum's public prices, as JSON
  datumctl billing estimate --usage 'egress=600TB' --public -o json

  # With the plan's fixed fees
  datumctl billing estimate --usage 'egress=800GB' --include-fees`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.Flags().StringArrayVar(&usageFlags, "usage", nil,
		"Expected usage for a month, as ITEM=QUANTITY (repeatable); ITEM[dimension=value]=QUANTITY picks a rate")
	public := cmd.Flags().Bool("public", false, "Estimate at Datum's public prices instead of the account's")
	includeFees := cmd.Flags().Bool("include-fees", false,
		"Add the recurring fixed fees, as a month's share, and list the one-time fees")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		usage, err := parseUsageFlags(usageFlags)
		if err != nil {
			return err
		}
		if *public {
			if cmd.Flags().Changed("account") {
				return usageErrorf("--public estimates at the public prices, which aren't any account's; drop --account")
			}
			// Not resolveCommon: public prices need no organization.
			format, err := outputFormat(cmd)
			if err != nil {
				return err
			}
			client, err := newAPI()
			if err != nil {
				return err
			}
			return runPublicEstimate(cmd.Context(), out, client, format, usage, *includeFees)
		}
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runAccountEstimate(ctx, out, client, target, format, usage, *includeFees)
		})
	}
	return cmd
}

// parseUsageFlags reads --usage values. Mistakes are usage errors.
func parseUsageFlags(args []string) ([]usagereport.EstimateUsage, error) {
	if len(args) == 0 {
		return nil, usageErrorf("say what to estimate with --usage 'ITEM=QUANTITY', e.g. --usage 'egress=800GB'")
	}
	out := make([]usagereport.EstimateUsage, 0, len(args))
	for _, arg := range args {
		m := usageArg.FindStringSubmatch(strings.TrimSpace(arg))
		if m == nil {
			return nil, usageErrorf("--usage %q isn't ITEM=QUANTITY (or ITEM[dimension=value]=QUANTITY)", arg)
		}
		u := usagereport.EstimateUsage{Item: m[1], Quantity: strings.TrimSpace(m[3])}
		if u.Quantity == "" {
			return nil, usageErrorf("--usage %q: say how much, e.g. %s=800GB", arg, m[1])
		}
		if strings.Contains(arg, "[") {
			if strings.TrimSpace(m[2]) == "" {
				return nil, usageErrorf("--usage %q: name a dimension value in the brackets, e.g. %s[region=eu]", arg, m[1])
			}
			u.Dimensions = map[string]string{}
			for _, pair := range strings.Split(m[2], ",") {
				k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
				k, v = strings.TrimSpace(k), strings.TrimSpace(v)
				if !ok || k == "" || v == "" {
					return nil, usageErrorf("--usage %q: %q isn't dimension=value", arg, strings.TrimSpace(pair))
				}
				if prev, dup := u.Dimensions[k]; dup && prev != v {
					return nil, usageErrorf("--usage %q gives %s twice", arg, k)
				}
				u.Dimensions[k] = v
			}
		}
		out = append(out, u)
	}
	return out, nil
}

func runAccountEstimate(ctx context.Context, out io.Writer, client api, target billingAccount, format string,
	usage []usagereport.EstimateUsage, includeFees bool) error {
	if len(target.account.Status.Prices) == 0 {
		return errors.New(errNotPublishedEstimate)
	}
	req := usagereport.EstimateRequest{
		Currency:    target.account.Spec.CurrencyCode,
		Prices:      usagereport.EstimatePricesFromAccount(target.account.Status.Prices),
		IncludeFees: includeFees,
		Usage:       usage,
	}
	// The public list only adds to the account's estimate: standard prices
	// and item names. Not published (nil) adds nothing; unreadable adds a
	// note, and never fails the command.
	pl, err := client.publicPriceList(ctx)
	unread, stale := err != nil, ""
	if pl != nil {
		public := usagereport.EstimatePricesFromPublic(pl)
		req.Items, req.Standard, stale = public.Items, public.Prices, public.StaleNote
	}
	est, err := usagereport.EstimateCost(req)
	if err != nil {
		return estimateError(err)
	}
	switch {
	case unread:
		est.Notes = append(est.Notes, noteStandardUnread)
	case stale != "":
		est.Notes = append(est.Notes, stale)
	}
	heading := fmt.Sprintf("Estimate for one month at the prices of billing account %s, in %s",
		target.title(), est.Currency)
	return renderEstimate(out, format, estimateResult{BillingAccount: target.account.Name, Estimate: est}, heading)
}

func runPublicEstimate(ctx context.Context, out io.Writer, client api, format string,
	usage []usagereport.EstimateUsage, includeFees bool) error {
	pl, err := client.publicPriceList(ctx)
	if err != nil {
		return err
	}
	if pl == nil {
		return errors.New("the public price list isn't published yet, so there are no public prices to estimate at")
	}
	public := usagereport.EstimatePricesFromPublic(pl)
	if len(public.Prices) == 0 {
		return errors.New("the public price list has no prices to estimate with yet")
	}
	est, err := usagereport.EstimateCost(usagereport.EstimateRequest{
		Currency:    usagereport.EstimateCurrency(public.Prices),
		Prices:      public.Prices,
		Items:       public.Items,
		Public:      true,
		Unlisted:    public.Unlisted,
		IncludeFees: includeFees,
		Usage:       usage,
	})
	if err != nil {
		return estimateError(err)
	}
	if public.StaleNote != "" {
		est.Notes = append(est.Notes, public.StaleNote)
	}
	heading := fmt.Sprintf("Estimate for one month at public prices, in %s", est.Currency)
	return renderEstimate(out, format, estimateResult{Public: true, Estimate: est}, heading)
}

// estimateError makes a mistake in --usage a usage error.
func estimateError(err error) error {
	var e *usagereport.EstimateError
	if errors.As(err, &e) {
		return usageErrorf("--usage %q: %v", e.Item, e.Err)
	}
	return err
}

func renderEstimate(out io.Writer, format string, result estimateResult, heading string) error {
	return emit(out, format, result, func() error {
		est := result.Estimate
		_, _ = fmt.Fprintf(out, "%s\n\n", heading)

		if len(est.Lines) > 0 {
			withStandard := false
			for _, l := range est.Lines {
				withStandard = withStandard || l.Standard != nil
			}
			var rows [][]string
			for _, l := range est.Lines {
				rows = append(rows, estimateRows(l, withStandard)...)
			}
			header := []string{"ITEM", "USAGE", "RATE", "AMOUNT"}
			if withStandard {
				header = []string{"ITEM", "USAGE", "RATE", "STANDARD", "AMOUNT"}
			}
			if err := printTable(out, header, rows); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(out)
		}

		kind := "Total"
		if !est.Complete {
			kind = "Subtotal"
		}
		totals := [][2]string{{kind + " before discounts", est.SubtotalDisplay}}
		// Discounts are in the currency's own precision ("0" for yen), so
		// compare the amount, not its text.
		if discounts, ok := new(big.Rat).SetString(est.Discounts); ok && discounts.Sign() != 0 {
			totals = append(totals,
				[2]string{"Discounts", "-" + est.DiscountsDisplay},
				[2]string{kind + " after discounts", est.AfterDiscountsDisplay})
		}
		if err := printFields(out, "", totals); err != nil {
			return err
		}

		if len(est.Unpriced) > 0 {
			_, _ = fmt.Fprintln(out, "\nNot priced:")
			for _, u := range est.Unpriced {
				what := u.Item
				if u.Quantity != "" {
					what = u.Quantity + " of " + u.Item
				}
				if len(u.Dimensions) > 0 {
					what += " (" + describeDims(u.Dimensions) + ")"
				}
				_, _ = fmt.Fprintf(out, "  %s: %s\n", what, u.Reason)
			}
		}
		_, _ = fmt.Fprintln(out)
		for _, n := range est.Notes {
			_, _ = fmt.Fprintln(out, n)
		}
		return nil
	})
}

// estimateRows writes a line as table rows: one per band, then its discount
// and note.
func estimateRows(l usagereport.EstimateLineResult, withStandard bool) [][]string {
	item := l.Item
	if l.For != "" {
		item += " (" + l.For + ")"
	}
	standard := ""
	if l.Standard != nil {
		standard = l.Standard.RateDisplay
	}
	row := func(item, usage, rate, std, amount string) []string {
		if withStandard {
			return []string{item, usage, rate, std, amount}
		}
		return []string{item, usage, rate, amount}
	}

	var rows [][]string
	for i, b := range l.Bands {
		rate := b.RateDisplay
		if b.RatePerHour != "" {
			rate += " (" + b.RatePerHour + ")"
		}
		usage := b.QuantityDisplay
		if l.Kind == "fee" {
			usage = ""
		}
		amount := b.AmountDisplay
		if !l.Counted {
			amount = "not counted"
		}
		if i == 0 {
			rows = append(rows, row(item, usage, rate, dash(standard), amount))
			continue
		}
		rows = append(rows, row("", usage, rate, "", amount))
	}
	if len(l.Bands) > 1 {
		rows = append(rows, row("", l.QuantityDisplay, "line total", "", l.AmountDisplay))
	}
	if l.Discount != "" && l.Counted {
		rows = append(rows, row("", "", fmt.Sprintf("less %d%% discount", l.DiscountPercent), "",
			"-"+l.DiscountDisplay))
	}
	if l.Standard != nil {
		rows = append(rows, row("", "", "at the standard price", "", l.Standard.AmountDisplay))
	}
	// A "contact us" note is passed on once, under the totals.
	if l.Note != "" {
		rows = append(rows, row("", "", l.Note, "", ""))
	}
	return rows
}

func describeDims(dims map[string]string) string {
	keys := make([]string, 0, len(dims))
	for k := range dims {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+dims[k])
	}
	return strings.Join(parts, ", ")
}
