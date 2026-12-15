// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// ToolEstimateCost prices a month of expected usage.
const ToolEstimateCost = "estimate_cost"

// EstimateCostArgs are estimate_cost's arguments.
type EstimateCostArgs struct {
	Usage       []EstimateUsageArg `json:"usage,omitempty" jsonschema:"The expected usage for a month, one entry per kind of usage. Usage of the same rate is added together, so it shares one free allowance and one set of tiers."`
	Public      bool               `json:"public,omitempty" jsonschema:"Estimate at Datum's public prices instead of this account's. Say the figures are public prices when you quote them. Needs no project."`
	IncludeFees bool               `json:"includeFees,omitempty" jsonschema:"Add the recurring fixed fees, as a month's share, and list the one-time fees without counting them. Off by default: an estimate is of usage."`
}

// EstimateUsageArg is one kind of expected usage.
type EstimateUsageArg struct {
	Item       string            `json:"item" jsonschema:"What the usage is: a price list item's name as list_public_prices gives it (e.g. egress), a meter name as list_prices gives it, or a price's name."`
	Quantity   string            `json:"quantity" jsonschema:"How much for the month, in the price's unit. Data units work as the price tables count them: a TB is 1,000 GB and a TiB 1,024 GiB (600TB). For a price over time, a time unit means the thing times hours: 4380h of a per-second vCPU price is 4,380 vCPU-hours, six vCPUs for a 730-hour month. K, M, B and T (in capitals) work for counts (50M)."`
	Dimensions map[string]string `json:"dimensions,omitempty" jsonschema:"The dimension values that pick a rate on a price that varies, e.g. {\"region\":\"eu\"}. Omit for the rate that applies to everything else."`
}

// estimateCostResult is estimate_cost's result.
type estimateCostResult struct {
	// Public is true for an estimate at Datum's public prices.
	Public bool `json:"public"`
	// Published is false only for a public estimate made before staff
	// published the public price list.
	Published bool `json:"published"`
	// BillingAccount is the account whose prices were used.
	BillingAccount string `json:"billingAccount,omitempty"`
	usagereport.Estimate
}

const (
	usageNeededMessage = "Give at least one usage entry, each with an item and a quantity, e.g. " +
		"{\"item\": \"egress\", \"quantity\": \"800GB\"}."
	accountPricesUnpublishedMessage = "This account's prices aren't published yet, so there is nothing to estimate " +
		"with. estimate_cost with public: true estimates at Datum's public prices; say they are public prices."
	publicListEmptyMessage     = "Datum's public price list has no prices to estimate with yet."
	estimateStandardUnreadNote = "Datum's public prices couldn't be read, so no standard price is given and usage " +
		"can only be named by meter."
)

func registerEstimateTools(server *mcp.Server, t *tools) {
	addTool(server, &mcp.Tool{
		Name: ToolEstimateCost,
		Description: "Estimate what a month of expected usage costs, with the working: each line's usage, every " +
			"tier it reaches with the tier's rate and amount, and any discount, then the total before and after " +
			"discounts. Uses this account's prices, with the standard public price beside any that differ, or " +
			"Datum's public prices with public. Amounts are rounded per tier and discounted the way an invoice " +
			"line is, so for the same usage an invoice comes to the same amounts. Fixed fees are left out unless " +
			"includeFees. When something asked for has no price the result has complete: false, a subtotal and no " +
			"total, and lists what it couldn't price. It is before tax and credits and isn't a quote. Use it for " +
			"\"what would this cost\", for a design (estimate each kind of usage it bills and state every " +
			"assumption), and to explain a charge (pass the period's actual usage to show the working).",
		Annotations: readOnly(),
	}, t.estimateCost)
}

func estimateUsage(args []EstimateUsageArg) ([]usagereport.EstimateUsage, string) {
	if len(args) == 0 {
		return nil, usageNeededMessage
	}
	out := make([]usagereport.EstimateUsage, 0, len(args))
	for _, u := range args {
		if u.Item == "" || u.Quantity == "" {
			return nil, "Each usage entry needs an item and a quantity, e.g. {\"item\": \"egress\", \"quantity\": \"800GB\"}."
		}
		out = append(out, usagereport.EstimateUsage{Item: u.Item, Dimensions: u.Dimensions, Quantity: u.Quantity})
	}
	return out, ""
}

func estimateErrorMessage(err error) string {
	var e *usagereport.EstimateError
	if errors.As(err, &e) {
		return fmt.Sprintf("Usage %q: %v.", e.Item, e.Err)
	}
	return err.Error()
}

func (t *tools) estimateCost(ctx context.Context, _ *mcp.CallToolRequest, args EstimateCostArgs) (*mcp.CallToolResult, any, error) {
	if args.Public {
		return t.estimatePublic(ctx, args)
	}

	// The account comes first, so a caller without access is told so
	// whatever they asked.
	ac, msg, noAccount := t.lookupAccount(ctx)
	if msg != "" {
		if noAccount {
			msg += " " + publicPricesForAccountNote
		}
		return errorResult(msg), nil, nil
	}
	usage, msg := estimateUsage(args.Usage)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	if len(ac.account.Status.Prices) == 0 {
		return errorResult(accountPricesUnpublishedMessage), nil, nil
	}
	req := usagereport.EstimateRequest{
		Currency:    ac.account.Spec.CurrencyCode,
		Prices:      usagereport.EstimatePricesFromAccount(ac.account.Status.Prices),
		IncludeFees: args.IncludeFees,
		Usage:       usage,
	}
	// The public list only adds standard prices and item names; it never
	// fails the estimate.
	pl, err := ac.caller.client.GetPriceList(ctx, billingv1alpha1.PublicPriceListName)
	unread, stale := err != nil && !isNotFound(err), ""
	if err == nil {
		public := usagereport.EstimatePricesFromPublic(pl)
		req.Items, req.Standard, stale = public.Items, public.Prices, public.StaleNote
	}
	est, err := usagereport.EstimateCost(req)
	if err != nil {
		return errorResult(estimateErrorMessage(err)), nil, nil
	}
	switch {
	case unread:
		est.Notes = append(est.Notes, estimateStandardUnreadNote)
	case stale != "":
		est.Notes = append(est.Notes, stale)
	}
	return jsonResult(estimateCostResult{Published: true, BillingAccount: ac.account.Name, Estimate: est})
}

func (t *tools) estimatePublic(ctx context.Context, args EstimateCostArgs) (*mcp.CallToolResult, any, error) {
	usage, msg := estimateUsage(args.Usage)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	c, err := t.resolveUser(ctx)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	pl, err := c.client.GetPriceList(ctx, billingv1alpha1.PublicPriceListName)
	if isNotFound(err) {
		return jsonResult(estimateCostResult{
			Public:   true,
			Estimate: usagereport.Estimate{Lines: []usagereport.EstimateLineResult{}, Notes: []string{publicPricesNotPublishedNote}},
		})
	}
	if err != nil {
		return errorResult(describePriceListError(err)), nil, nil
	}
	public := usagereport.EstimatePricesFromPublic(pl)
	if len(public.Prices) == 0 {
		return errorResult(publicListEmptyMessage), nil, nil
	}
	est, err := usagereport.EstimateCost(usagereport.EstimateRequest{
		Currency:    usagereport.EstimateCurrency(public.Prices),
		Prices:      public.Prices,
		Items:       public.Items,
		Public:      true,
		Unlisted:    public.Unlisted,
		IncludeFees: args.IncludeFees,
		Usage:       usage,
	})
	if err != nil {
		return errorResult(estimateErrorMessage(err)), nil, nil
	}
	est.Notes = append([]string{publicPricesLabelNote}, est.Notes...)
	if public.StaleNote != "" {
		est.Notes = append(est.Notes, public.StaleNote)
	}
	return jsonResult(estimateCostResult{Public: true, Published: true, Estimate: est})
}
