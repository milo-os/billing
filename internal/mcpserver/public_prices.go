// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// ToolListPublicPrices lists Datum's public price list. Patch offers it as
// "billing__list_public_prices".
const ToolListPublicPrices = "list_public_prices"

// ListPublicPricesArgs are list_public_prices' arguments.
type ListPublicPricesArgs struct {
	Search string `json:"search,omitempty" jsonschema:"Only items whose name, service or meter contains this text, e.g. egress, compute or dns. Omit for the whole list."`
	Type   string `json:"type,omitempty" jsonschema:"Only usage (metered rates) or fees. Omit for both, and for free and announced items."`
}

// Notes list_public_prices and list_prices give about public prices. The
// agent docs say the same.
const (
	publicPricesLabelNote = "These are Datum's public prices, what a new customer pays. Say so whenever you " +
		"quote one; don't present one as the account's own price."
	publicPricesDiscountNote = "Prices are before discounts and taxes. Where discountPercent is set, the public " +
		"price has that discount today; quote the price itself and don't promise the discount."
	publicPricesNotPublishedNote = "Datum's public price list isn't published yet; point them to their account's " +
		"prices (list_prices) or support."
	publicPricesForAccountNote = "list_public_prices gives Datum's public prices; say they are public prices, " +
		"not this account's."
)

func registerPublicPriceTools(server *mcp.Server, t *tools) {
	addTool(server, &mcp.Tool{
		Name: ToolListPublicPrices,
		Description: "Datum's public price list: what a new customer pays for each service, as the pricing page " +
			"shows it, with every tier, unit and 'contact us' threshold. These are public prices, not any billing " +
			"account's; for this account's own prices call list_prices. Works without a project.",
		Annotations: readOnly(),
	}, t.listPublicPrices)
}

// publicPriceListResult is list_public_prices' result.
type publicPriceListResult struct {
	// Published is false until staff publish the public price list.
	Published bool `json:"published"`
	usagereport.PublicPriceList
	Notes []string `json:"notes"`
}

func (t *tools) listPublicPrices(ctx context.Context, _ *mcp.CallToolRequest, args ListPublicPricesArgs) (*mcp.CallToolResult, any, error) {
	filter, msg := priceFilter(args.Search, args.Type)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	c, err := t.resolveUser(ctx)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	pl, err := c.client.GetPriceList(ctx, billingv1alpha1.PublicPriceListName)
	if isNotFound(err) {
		return jsonResult(publicPriceListResult{
			PublicPriceList: usagereport.SummarizePublicPrices(nil, filter),
			Notes:           []string{publicPricesNotPublishedNote},
		})
	}
	if err != nil {
		return errorResult(describePriceListError(err)), nil, nil
	}

	out := publicPriceListResult{Published: true, PublicPriceList: usagereport.SummarizePublicPrices(pl, filter)}
	out.Notes = append(out.Notes, publicPricesLabelNote, publicPricesDiscountNote)
	if len(out.Sections) == 0 && len(out.Hidden) == 0 {
		out.Notes = append(out.Notes, "Nothing on the public price list matches; call list_public_prices without "+
			"search or type to see the whole list.")
	}
	hidden := len(out.Hidden) > 0
	var announced, contactUs bool
	for _, s := range out.Sections {
		for _, item := range s.Items {
			announced = announced || item.NotBilled
			contactUs = contactUs || item.ContactUsNote != ""
		}
	}
	if hidden {
		out.Notes = append(out.Notes, "Prices under hidden aren't on the pricing page but are billed at the price "+
			"given; say so if you quote one.")
	}
	if announced {
		out.Notes = append(out.Notes, "Items with notBilled are announced: their price isn't billed yet.")
	}
	if contactUs {
		out.Notes = append(out.Notes, "contactUsNote is the pricing page's 'contact us' threshold; give it as "+
			"written. Usage above it is still billed at the listed rate.")
	}
	if n := out.UnlistedPrices; n > 0 {
		unlisted, them := fmt.Sprintf("%d billed prices aren't", n), "they"
		if n == 1 {
			unlisted, them = "1 billed price isn't", "it"
		}
		out.Notes = append(out.Notes, fmt.Sprintf("%s on the public price list yet, so %s can't be quoted from "+
			"it; list_prices has the account's own prices.", unlisted, them))
	}
	return jsonResult(out)
}

// priceFilter reads list_prices' and list_public_prices' search and type.
// The message is a tool error when the type is unknown.
func priceFilter(search, typ string) (usagereport.PriceFilter, string) {
	filter := usagereport.PriceFilter{Search: strings.TrimSpace(search), Type: strings.ToLower(strings.TrimSpace(typ))}
	switch filter.Type {
	case "", usagereport.PriceTypeUsage, usagereport.PriceTypeFees:
	case "fee":
		filter.Type = usagereport.PriceTypeFees
	default:
		return filter, fmt.Sprintf("Unknown type %q; use usage or fees.", typ)
	}
	return filter, ""
}

func isNotFound(err error) bool {
	var apiErr *usagereport.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// describePriceListError explains a failure to read the public price list.
// It belongs to no project, so a 403 gets its own advice; every other
// failure is described as any read is.
func describePriceListError(err error) string {
	if isForbidden(err) {
		return "The person asking can't read Datum's public price list, which anyone signed in normally can. " +
			"Point them to support."
	}
	return describeError(err, "")
}
