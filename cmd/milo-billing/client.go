// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.datum.net/datumctl/plugin"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// api is what the commands need from Datum Cloud; tests swap in a fake.
type api interface {
	queryUsage(ctx context.Context, s usagereport.Scope, spec usagev1alpha1.UsageQuerySpec) (*usagev1alpha1.UsageQuery, error)
	listMeterDefinitions(ctx context.Context) ([]billingv1alpha1.MeterDefinition, error)
	// paymentTerms returns the billing account's terms for the scope, or nil
	// when they can't be read; callers fall back to calendar months.
	cycleAccount(ctx context.Context, s usagereport.Scope) *billingv1alpha1.BillingAccount

	// projectOrganization returns the organization a project belongs to.
	projectOrganization(ctx context.Context, project string) (string, error)
	// billingAccounts lists an organization's billing accounts.
	billingAccounts(ctx context.Context, org string) ([]billingv1alpha1.BillingAccount, error)
	// projectBillingAccount returns the account a project is bound to, or
	// nil when it has none.
	projectBillingAccount(ctx context.Context, org, project string) (*billingv1alpha1.BillingAccount, error)
	paymentMethods(ctx context.Context, org, account string) ([]billingv1alpha1.PaymentMethod, error)
	invoices(ctx context.Context, org, account string) ([]billingv1alpha1.Invoice, error)
	creditGrants(ctx context.Context, org, account string) ([]billingv1alpha1.CreditGrant, error)
	balance(ctx context.Context, org, account string) (*usagev1alpha1.BillingAccountBalance, error)
	// publicPriceList returns the public PriceList, or nil when it isn't
	// published yet.
	publicPriceList(ctx context.Context) (*billingv1alpha1.PriceList, error)
}

// datumClient reads through Milo as the datumctl session that runs the
// plugin, turning API errors into advice for the person at the terminal.
type datumClient struct {
	client *usagereport.Client
}

// newDatumClient builds a client from the context datumctl injects into a
// plugin it runs. The plugin never stores a credential: it asks datumctl's
// credentials helper for a fresh token before every request.
func newDatumClient() (api, error) {
	ctx := plugin.Context()
	if ctx.APIHost == "" || ctx.CredentialsHelper == "" {
		return nil, fmt.Errorf("no Datum Cloud session found; run this as `datumctl billing`")
	}
	return &datumClient{client: &usagereport.Client{
		BaseURL:   strings.TrimRight(ensureScheme(ctx.APIHost), "/"),
		HTTP:      &http.Client{Timeout: 90 * time.Second},
		Token:     plugin.Token,
		UserAgent: userAgent(pluginVersion),
	}}, nil
}

// userAgent is the User-Agent of every request to Datum Cloud. The platform
// attributes a request to the CLI by its first product token, which must stay
// "datumctl-<plugin>".
func userAgent(version string) string {
	return usagereport.UserAgent("datumctl-"+pluginName, version)
}

// ensureScheme prepends https:// when datumctl provides a bare host.
func ensureScheme(host string) string {
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return host
	}
	return "https://" + host
}

func (c *datumClient) queryUsage(ctx context.Context, s usagereport.Scope, spec usagev1alpha1.UsageQuerySpec) (*usagev1alpha1.UsageQuery, error) {
	q, err := c.client.QueryUsage(ctx, s, spec)
	if err != nil {
		return nil, describeError(err, s)
	}
	return q, nil
}

func (c *datumClient) listMeterDefinitions(ctx context.Context) ([]billingv1alpha1.MeterDefinition, error) {
	return c.client.ListMeterDefinitions(ctx)
}

func (c *datumClient) cycleAccount(ctx context.Context, s usagereport.Scope) *billingv1alpha1.BillingAccount {
	return c.client.CycleAccount(ctx, s)
}

func (c *datumClient) projectOrganization(ctx context.Context, project string) (string, error) {
	org, err := c.client.ProjectOrganization(ctx, project)
	if err != nil {
		return "", describeError(err, usagereport.Scope{Project: project})
	}
	return org, nil
}

func (c *datumClient) billingAccounts(ctx context.Context, org string) ([]billingv1alpha1.BillingAccount, error) {
	accounts, err := c.client.ListBillingAccounts(ctx, org)
	return accounts, describeBillingError(err, org)
}

func (c *datumClient) projectBillingAccount(ctx context.Context, org, project string) (*billingv1alpha1.BillingAccount, error) {
	account, err := c.client.ProjectBillingAccount(ctx, org, project)
	return account, describeBillingError(err, org)
}

func (c *datumClient) paymentMethods(ctx context.Context, org, account string) ([]billingv1alpha1.PaymentMethod, error) {
	methods, err := c.client.ListPaymentMethods(ctx, org, account)
	return methods, describeBillingError(err, org)
}

func (c *datumClient) invoices(ctx context.Context, org, account string) ([]billingv1alpha1.Invoice, error) {
	invoices, err := c.client.ListInvoices(ctx, org, account)
	return invoices, describeBillingError(err, org)
}

func (c *datumClient) creditGrants(ctx context.Context, org, account string) ([]billingv1alpha1.CreditGrant, error) {
	grants, err := c.client.ListCreditGrants(ctx, org, account)
	return grants, describeBillingError(err, org)
}

func (c *datumClient) balance(ctx context.Context, org, account string) (*usagev1alpha1.BillingAccountBalance, error) {
	balance, err := c.client.Balance(ctx, org, account)
	if apiErr, ok := err.(*usagereport.APIError); ok && apiErr.Status == http.StatusNotFound {
		// Not served in this environment, or the account isn't known to
		// the usage service yet.
		return nil, fmt.Errorf("no balance is available for this account")
	}
	return balance, describeBillingError(err, org)
}

// publicPriceList reads the public PriceList, or nil when it isn't published
// yet. The list belongs to no organization, so a 403 gets its own advice;
// every other failure is described as any billing read is.
func (c *datumClient) publicPriceList(ctx context.Context) (*billingv1alpha1.PriceList, error) {
	pl, err := c.client.GetPriceList(ctx, billingv1alpha1.PublicPriceListName)
	if apiErr, ok := err.(*usagereport.APIError); ok {
		switch apiErr.Status {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusForbidden:
			return nil, fmt.Errorf("you can't read the public price list; it's readable by anyone signed in, " +
				"so check `datumctl auth` and your session")
		}
	}
	if err != nil {
		return nil, describeBillingError(err, "")
	}
	return pl, nil
}

// describeBillingError turns a failure to read an organization's billing
// resources into advice. They belong to the organization, so a member of
// only one of its projects can't read them.
func describeBillingError(err error, org string) error {
	apiErr, ok := err.(*usagereport.APIError)
	if !ok {
		return err
	}
	switch apiErr.Status {
	case http.StatusUnauthorized:
		return fmt.Errorf("your session has expired; run `datumctl login`")
	case http.StatusForbidden:
		return fmt.Errorf("you don't have access to billing in organization %s: billing accounts belong to the "+
			"organization, so this needs an organization role (Viewer, Editor or Owner)", org)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("the billing service is unavailable; try again shortly")
	}
	return err
}

// describeError turns the UsageQuery errors a user can act on into advice.
func describeError(err error, s usagereport.Scope) error {
	apiErr, ok := err.(*usagereport.APIError)
	if !ok {
		return err
	}
	switch apiErr.Status {
	case http.StatusUnauthorized:
		return fmt.Errorf("your session has expired; run `datumctl login`")
	case http.StatusForbidden:
		return fmt.Errorf("you don't have access to usage in %s: %s", s, apiErr.Message)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("the usage service is unavailable; try again shortly")
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return usageErrorf("%s", apiErr.Message)
	}
	return err
}
