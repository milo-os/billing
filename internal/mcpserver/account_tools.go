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

// Account tool names. Patch offers them as "billing__<name>".
const (
	ToolGetBillingAccount  = "get_billing_account"
	ToolListPaymentMethods = "list_payment_methods"
	ToolListInvoices       = "list_invoices"
	ToolListPrices         = "list_prices"
	ToolGetBalance         = "get_balance"
)

const (
	defaultInvoiceLimit = 12
	maxInvoiceLimit     = 50
)

// GetBillingAccountArgs are get_billing_account's arguments; it takes none.
type GetBillingAccountArgs struct{}

// ListPaymentMethodsArgs are list_payment_methods' arguments; it takes none.
type ListPaymentMethodsArgs struct{}

// ListInvoicesArgs are list_invoices' arguments.
type ListInvoicesArgs struct {
	Status string `json:"status,omitempty" jsonschema:"Only invoices in this status: Open, Paid, PastDue or Void."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Most invoices to return, newest first. Defaults to 12, at most 50."`
}

// ListPricesArgs are list_prices' arguments.
type ListPricesArgs struct {
	Search string `json:"search,omitempty" jsonschema:"Only prices whose name, service or meter contains this text, e.g. egress, compute or dns. Omit for every price."`
	Type   string `json:"type,omitempty" jsonschema:"Only usage (metered rates) or fees (one-time and recurring fixed fees). Omit for both."`
}

// GetBalanceArgs are get_balance's arguments.
type GetBalanceArgs struct {
	IncludeEnded bool `json:"includeEnded,omitempty" jsonschema:"Also list credits that expired, were voided or failed. They are only counted otherwise."`
}

func registerAccountTools(server *mcp.Server, t *tools) {
	addTool(server, &mcp.Tool{
		Name: ToolGetBillingAccount,
		Description: "The billing account this project is billed to: whether it is ready or suspended and why, " +
			"its currency, payment terms and current billing cycle, any invoice arrangement, the default payment " +
			"method invoices are charged to, its discounts, and its services: each thing it has besides usage, such as " +
			"racks or support, with the city it's in, how many, the price, when it started, when it renews and when it " +
			"ends if it has an end. Use it for \"what do I have\", \"where are my racks\" and \"when does this renew\" " +
			"as well as discounts and the account's status. When services is missing, say it couldn't be read, not " +
			"that the account has none; contract then has any negotiated fees.",
		Annotations: readOnly(),
	}, t.getBillingAccount)

	addTool(server, &mcp.Tool{
		Name: ToolListPrices,
		Description: "What this project's billing account is charged: every usage rate (per GB, per million " +
			"requests, per vCPU-hour, with tiers and free allowances) and every fixed fee, each with its discount. " +
			"These are the account's own prices, which can differ from the public price list; where one differs, " +
			"standard gives the public price for the same item. Use it for \"what does X cost\" and \"what are my " +
			"rates\"; narrow a long list with search or type.",
		Annotations: readOnly(),
	}, t.listPrices)

	addTool(server, &mcp.Tool{
		Name: ToolGetBalance,
		Description: "Credits and balance for this project's billing account: credit remaining, what is owed on " +
			"invoices already issued, the current billing period so far (usage, how much of it credit covers and " +
			"what would be due), and each credit grant with what is left of it and when it expires.",
		Annotations: readOnly(),
	}, t.getBalance)

	addTool(server, &mcp.Tool{
		Name: ToolListPaymentMethods,
		Description: "The payment methods on this project's billing account: card brand, last four digits and " +
			"expiry, or bank account, with each one's status, any failure, and which is the default.",
		Annotations: readOnly(),
	}, t.listPaymentMethods)

	addTool(server, &mcp.Tool{
		Name: ToolListInvoices,
		Description: "Invoices for this project's billing account, newest first: the period, status (Open, Paid, " +
			"PastDue, Void), total, amount paid and due, due date, and a link to view or pay it when there is one.",
		Annotations: readOnly(),
	}, t.listInvoices)
}

// accountContext is the billing account a tool reads, with how to reach it.
type accountContext struct {
	caller  *caller
	org     string
	account *billingv1alpha1.BillingAccount
}

// errNoAccount is the tool error for a project with no billing account.
const errNoAccount = "This project isn't bound to a billing account, so there is no billing account, payment " +
	"method or invoice to show. An organization owner can bind it to one on the organization's Billing page."

// account finds the billing account the conversation's project is bound to.
// The returned string is a tool error message when something failed,
// including when the project has no billing account.
func (t *tools) account(ctx context.Context) (*accountContext, string) {
	ac, msg, _ := t.lookupAccount(ctx)
	return ac, msg
}

// lookupAccount is account, also saying when the failure is that the person
// has no billing account to read: the project has none, or they may not see
// it. The public price list still answers a price question then.
func (t *tools) lookupAccount(ctx context.Context) (ac *accountContext, msg string, noAccount bool) {
	c, err := t.resolve(ctx)
	if err != nil {
		return nil, err.Error(), false
	}
	org, err := c.client.ProjectOrganization(ctx, c.project)
	if err != nil {
		return nil, describeAccountError(err, c.project), isForbidden(err)
	}
	account, err := c.client.ProjectBillingAccount(ctx, org, c.project)
	if err != nil {
		return nil, describeAccountError(err, c.project), isForbidden(err)
	}
	if account == nil {
		return nil, errNoAccount, true
	}
	return &accountContext{caller: c, org: org, account: account}, "", false
}

func isForbidden(err error) bool {
	var apiErr *usagereport.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden
}

func (t *tools) getBillingAccount(ctx context.Context, _ *mcp.CallToolRequest, _ GetBillingAccountArgs) (*mcp.CallToolResult, any, error) {
	ac, msg := t.account(ctx)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	client := ac.caller.client

	var defaultPM *billingv1alpha1.PaymentMethod
	if ref := ac.account.Spec.DefaultPaymentMethodRef; ref != nil && ref.Name != "" {
		if methods, err := client.ListPaymentMethods(ctx, ac.org, ac.account.Name); err == nil {
			for i := range methods {
				if methods[i].Name == ref.Name {
					defaultPM = &methods[i]
				}
			}
		}
	}
	return jsonResult(usagereport.SummarizeAccount(ac.account, defaultPM, t.now()))
}

// priceList is list_prices' result.
type priceList struct {
	BillingAccount string `json:"billingAccount"`
	Currency       string `json:"currency"`
	// Discounts sums up the discounts across every price, filtered or not.
	Discounts *usagereport.DiscountsSummary `json:"discounts,omitempty"`
	Prices    []usagereport.PriceSummary    `json:"prices"`
	// Total is how many prices the account has when a filter left some out.
	Total int      `json:"total,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// Notes list_prices gives about standard prices. The agent docs say the
// same.
const (
	standardPriceNote = "standard is Datum's public price for the same item, given only where it differs from " +
		"this account's price. Lead with price (the account's own); give standard after it, labelled as the " +
		"standard public price. It can be higher or lower."
	standardSameNote   = "This account's prices are the standard public prices; say so if asked how they compare."
	standardUnreadNote = "The public price list couldn't be read, so standard prices aren't compared."
)

func (t *tools) listPrices(ctx context.Context, _ *mcp.CallToolRequest, args ListPricesArgs) (*mcp.CallToolResult, any, error) {
	filter, msg := priceFilter(args.Search, args.Type)
	if msg != "" {
		return errorResult(msg), nil, nil
	}

	ac, msg, noAccount := t.lookupAccount(ctx)
	if msg != "" {
		if noAccount {
			msg += " " + publicPricesForAccountNote
		}
		return errorResult(msg), nil, nil
	}
	all := usagereport.SummarizePrices(ac.account, usagereport.PriceFilter{})

	// The standard prices only add to the account's: a list that isn't
	// published yet says nothing, and one that can't be read adds a note.
	var public *usagereport.PublicPrices
	unreadable := false
	if len(all) > 0 {
		pl, err := ac.caller.client.GetPriceList(ctx, billingv1alpha1.PublicPriceListName)
		switch {
		case err == nil:
			public = usagereport.NewPublicPrices(pl)
		case !isNotFound(err):
			unreadable = true
		}
	}
	prices, compared := usagereport.ComparePrices(ac.account, filter, public)

	out := priceList{
		BillingAccount: ac.account.Name,
		Currency:       ac.account.Spec.CurrencyCode,
		Discounts:      usagereport.SummarizeDiscounts(ac.account),
		Prices:         prices,
	}
	switch {
	case len(all) == 0:
		out.Notes = append(out.Notes, "This account's prices aren't published: it has no plan yet, or its plan "+
			"isn't published. Call list_public_prices for Datum's public prices and say they are the public "+
			"prices, not this account's.")
	case len(out.Prices) == 0:
		out.Total = len(all)
		out.Notes = append(out.Notes, fmt.Sprintf("None of the account's %d prices match; call list_prices "+
			"without search or type to see them all.", len(all)))
	default:
		if len(out.Prices) < len(all) {
			out.Total = len(all)
		}
		out.Notes = append(out.Notes, "Prices are before discounts and taxes; discountPercent is what comes off each.")
		withStandard := false
		for _, p := range out.Prices {
			withStandard = withStandard || p.Standard != nil
		}
		switch {
		case withStandard:
			out.Notes = append(out.Notes, standardPriceNote)
		case unreadable:
			out.Notes = append(out.Notes, standardUnreadNote)
		case compared > 0:
			out.Notes = append(out.Notes, standardSameNote)
		}
	}
	return jsonResult(out)
}

// balanceResult is get_balance's result.
type balanceResult struct {
	BillingAccount string `json:"billingAccount"`
	usagereport.BalanceSummary
	Notes []string `json:"notes,omitempty"`
}

func (t *tools) getBalance(ctx context.Context, _ *mcp.CallToolRequest, args GetBalanceArgs) (*mcp.CallToolResult, any, error) {
	ac, msg := t.account(ctx)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	client := ac.caller.client

	// The balance and the grants are read separately, and either says
	// something on its own: the balance has what is left, the grants why
	// they were given and the ones that ended.
	balance, balanceErr := client.Balance(ctx, ac.org, ac.account.Name)
	grants, grantsErr := client.ListCreditGrants(ctx, ac.org, ac.account.Name)
	if balanceErr != nil && grantsErr != nil {
		return errorResult(describeAccountError(balanceErr, ac.caller.project)), nil, nil
	}

	out := balanceResult{
		BillingAccount: ac.account.Name,
		BalanceSummary: usagereport.SummarizeBalance(balance, grants, args.IncludeEnded),
	}
	if balanceErr != nil {
		out.Notes = append(out.Notes, "The live balance "+balanceUnavailable(balanceErr)+", so the amount owed and the "+
			"current period are missing. list_invoices shows unpaid invoices.")
	}
	if grantsErr != nil {
		out.Notes = append(out.Notes, "The credit grants couldn't be read, so credits are listed without their reason, "+
			"and expired or voided ones aren't counted.")
	}
	if n := out.EndedCredits; n > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d expired, voided or failed credits are left out; call "+
			"get_balance with includeEnded to list them.", n))
	}
	return jsonResult(out)
}

func (t *tools) listPaymentMethods(ctx context.Context, _ *mcp.CallToolRequest, _ ListPaymentMethodsArgs) (*mcp.CallToolResult, any, error) {
	ac, msg := t.account(ctx)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	methods, err := ac.caller.client.ListPaymentMethods(ctx, ac.org, ac.account.Name)
	if err != nil {
		return errorResult(describeAccountError(err, ac.caller.project)), nil, nil
	}
	defaultName := ""
	if ref := ac.account.Spec.DefaultPaymentMethodRef; ref != nil {
		defaultName = ref.Name
	}
	out := []usagereport.PaymentMethodSummary{}
	for _, pm := range methods {
		out = append(out, usagereport.SummarizePaymentMethod(pm, defaultName, t.now()))
	}
	return jsonResult(map[string]any{"billingAccount": ac.account.Name, "paymentMethods": out})
}

func (t *tools) listInvoices(ctx context.Context, _ *mcp.CallToolRequest, args ListInvoicesArgs) (*mcp.CallToolResult, any, error) {
	switch strings.ToLower(args.Status) {
	case "", "open", "paid", "pastdue", "void":
	default:
		return errorResult(fmt.Sprintf("Unknown status %q; use Open, Paid, PastDue or Void.", args.Status)), nil, nil
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultInvoiceLimit
	}
	limit = min(limit, maxInvoiceLimit)

	ac, msg := t.account(ctx)
	if msg != "" {
		return errorResult(msg), nil, nil
	}
	invoices, err := ac.caller.client.ListInvoices(ctx, ac.org, ac.account.Name)
	if err != nil {
		return errorResult(describeAccountError(err, ac.caller.project)), nil, nil
	}
	return jsonResult(map[string]any{
		"billingAccount": ac.account.Name,
		"invoices":       usagereport.SummarizeInvoices(invoices, args.Status, limit, t.now()),
	})
}

// balanceUnavailable says why the live balance is missing, to follow "The
// live balance".
func balanceUnavailable(err error) string {
	var apiErr *usagereport.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusForbidden:
			return "isn't readable by the person asking"
		case http.StatusNotFound, http.StatusServiceUnavailable:
			return "isn't available right now"
		}
	}
	return "couldn't be read"
}

// describeAccountError explains a failure to read the organization's billing
// resources. They live in the organization, so a project-only member can't
// read them even when they can read the project's usage.
func describeAccountError(err error, project string) string {
	var apiErr *usagereport.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
		return fmt.Sprintf("The person asking can't see the billing account for project %s. Billing accounts, "+
			"payment methods and invoices belong to the organization, so this needs an organization role "+
			"(Viewer, Editor or Owner).", project)
	}
	return describeError(err, project)
}
