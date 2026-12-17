// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

const displayNameAnnotation = "kubernetes.io/display-name"

// addAccountFlag adds --account to a command that reads one billing account.
func addAccountFlag(cmd *cobra.Command) *string {
	return cmd.Flags().String("account", "", "Billing account to show, when the organization has more than one")
}

// billingAccount is the account a command reads, with the organization it
// belongs to.
type billingAccount struct {
	org     string
	account *billingv1alpha1.BillingAccount
}

// title names the account for a table's heading.
func (b billingAccount) title() string {
	if name := b.account.Annotations[displayNameAnnotation]; name != "" && name != b.account.Name {
		return fmt.Sprintf("%s (%s)", b.account.Name, name)
	}
	return b.account.Name
}

// resolveAccount finds the billing account a command is about: the one named
// with --account, else the one the project is billed to, else the
// organization's only account.
func resolveAccount(ctx context.Context, client api, s usagereport.Scope, name string) (billingAccount, error) {
	org := s.Org
	if s.Project != "" {
		// The project says which organization it belongs to; --org and the
		// datumctl context only do when no project is involved.
		owner, err := client.projectOrganization(ctx, s.Project)
		if err != nil {
			return billingAccount{}, err
		}
		org = owner
	}

	if name == "" && s.Project != "" {
		account, err := client.projectBillingAccount(ctx, org, s.Project)
		if err != nil {
			return billingAccount{}, err
		}
		if account == nil {
			return billingAccount{}, fmt.Errorf("project %s isn't billed to a billing account yet; an organization "+
				"owner can bind it on the organization's Billing page", s.Project)
		}
		return billingAccount{org: org, account: account}, nil
	}

	accounts, err := client.billingAccounts(ctx, org)
	if err != nil {
		return billingAccount{}, err
	}
	if name != "" {
		for i := range accounts {
			if accounts[i].Name == name {
				return billingAccount{org: org, account: &accounts[i]}, nil
			}
		}
		return billingAccount{}, usageErrorf("organization %s has no billing account named %q%s", org, name, accountChoices(accounts))
	}
	switch len(accounts) {
	case 0:
		return billingAccount{}, fmt.Errorf("organization %s has no billing account", org)
	case 1:
		return billingAccount{org: org, account: &accounts[0]}, nil
	}
	return billingAccount{}, usageErrorf("organization %s has %d billing accounts; choose one with --account, or a "+
		"project with --project%s", org, len(accounts), accountChoices(accounts))
}

// accountChoices lists an organization's accounts for an error message.
func accountChoices(accounts []billingv1alpha1.BillingAccount) string {
	if len(accounts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(":")
	for _, a := range accounts {
		b.WriteString("\n  " + billingAccount{account: &a}.title())
		if a.Status.Phase != "" && a.Status.Phase != billingv1alpha1.BillingAccountPhaseReady {
			b.WriteString(" [" + string(a.Status.Phase) + "]")
		}
	}
	return b.String()
}

// accountCommand runs a command that reads one billing account.
func accountCommand(cmd *cobra.Command, newAPI func() (api, error), name string,
	run func(ctx context.Context, client api, target billingAccount, format string) error) error {
	s, format, err := resolveCommon(cmd)
	if err != nil {
		return err
	}
	client, err := newAPI()
	if err != nil {
		return err
	}
	target, err := resolveAccount(cmd.Context(), client, s, name)
	if err != nil {
		return err
	}
	return run(cmd.Context(), client, target, format)
}

func newAccountCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "account",
		Short: "Show the billing account: status, payment terms, discounts and services",
		Long: `Show the billing account your organization or project is billed to: whether
it is ready, its currency, billing cycle and payment terms, the payment method
invoices are charged to, its discounts, and its services: what you have besides
usage, where it is, its price, and when it renews or ends.

With a project selected (in your context or with --project), this is the
account the project is billed to. Otherwise it is the organization's account;
pass --account when the organization has more than one.`,
		Example: `  # The billing account for the active project or organization
  datumctl billing account

  # One of an organization's billing accounts
  datumctl billing account --org my-org --account my-account

  # As JSON, for a script
  datumctl billing account -o json`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runAccount(ctx, out, client, target, format, time.Now())
		})
	}
	return cmd
}

func runAccount(ctx context.Context, out io.Writer, client api, target billingAccount, format string, now time.Time) error {
	// The default payment method only adds detail; the account stands
	// without it.
	var defaultPM *billingv1alpha1.PaymentMethod
	if ref := target.account.Spec.DefaultPaymentMethodRef; ref != nil && ref.Name != "" {
		if methods, err := client.paymentMethods(ctx, target.org, target.account.Name); err == nil {
			for i := range methods {
				if methods[i].Name == ref.Name {
					defaultPM = &methods[i]
				}
			}
		}
	}
	summary := usagereport.SummarizeAccount(target.account, defaultPM, now)
	return emit(out, format, summary, func() error { return renderAccount(out, target, summary) })
}

func renderAccount(out io.Writer, target billingAccount, s usagereport.AccountSummary) error {
	_, _ = fmt.Fprintf(out, "Billing account %s, organization %s\n\n", target.title(), target.org)

	status := s.Phase
	if s.Status != "" {
		status += ": " + s.Status
	}
	fields := [][2]string{
		{"Status", status},
		{"Currency", s.Currency},
	}
	if c := s.CurrentCycle; c != nil {
		fields = append(fields, [2]string{"Billing cycle", c.Label})
	}
	if t := s.PaymentTerms; t != nil {
		fields = append(fields, [2]string{"Payment terms", paymentTerms(*t)})
	}
	if a := s.Arrangement; a != nil {
		fields = append(fields, [2]string{"Invoice terms", invoiceTerms(*a, s.Currency)})
	}
	if pm := s.DefaultPaymentMethod; pm != nil {
		fields = append(fields, [2]string{"Payment method", fmt.Sprintf("%s (%s)", paymentMethodDetails(*pm), pm.Status)})
	} else {
		fields = append(fields, [2]string{"Payment method", "none set as default"})
	}
	fields = append(fields, [2]string{"Projects", fmt.Sprint(s.LinkedProjects)})
	if d := s.Discounts; d != nil {
		fields = append(fields, [2]string{"Discounts", d.Summary})
	}
	if err := printFields(out, "", fields); err != nil {
		return err
	}
	if d := s.Discounts; d != nil && len(d.Items) > 0 {
		for _, item := range d.Items {
			_, _ = fmt.Fprintf(out, "  %d%% off %s\n", item.Percent, item.Name)
		}
	}

	if len(s.Issues) > 0 {
		_, _ = fmt.Fprintln(out, "\nIssues")
		for _, issue := range s.Issues {
			_, _ = fmt.Fprintf(out, "  %s\n", issue)
		}
	}

	if len(s.Services) > 0 {
		return renderServices(out, s.Services)
	}
	c := s.Contract
	if c == nil {
		return nil
	}
	_, _ = fmt.Fprintf(out, "\nContract\n  %s\n", c.Summary)
	if c.Billing != "" {
		_, _ = fmt.Fprintf(out, "  %s\n", c.Billing)
	}
	if t := c.Term; t != nil && t.Notice != "" {
		_, _ = fmt.Fprintf(out, "  %s\n", t.Notice)
	}
	if len(c.Fees) == 0 {
		return nil
	}
	_, _ = fmt.Fprintln(out)
	rows := make([][]string, 0, len(c.Fees))
	for _, fee := range c.Fees {
		rows = append(rows, []string{fee.Name, feePrice(fee), discountCell(fee), dash(fee.Billed), dash(fee.EndsAt)})
	}
	return printTable(out, []string{"FEE", "PRICE", "DISCOUNT", "BILLED", "ENDS"}, rows)
}

func renderServices(out io.Writer, services []usagereport.ServiceSummary) error {
	_, _ = fmt.Fprintln(out, "\nServices")
	rows := make([][]string, 0, len(services))
	for _, svc := range services {
		rows = append(rows, []string{
			svc.Name, dash(svc.Location), feePrice(svc.PriceSummary), discountCell(svc.PriceSummary), renews(svc), dash(svc.LastDay),
		})
	}
	return printTable(out, []string{"SERVICE", "LOCATION", "PRICE", "DISCOUNT", "RENEWS", "LAST DAY"}, rows)
}

// renews is when a service's next period starts, or that it's charged once.
func renews(svc usagereport.ServiceSummary) string {
	if svc.Type == string(billingv1alpha1.ChargeTypeOneTime) {
		return "charged once"
	}
	if svc.RenewsAt != "" && svc.RenewsAt == svc.StartsAt {
		return "starts " + svc.RenewsAt
	}
	return dash(svc.RenewsAt)
}

// paymentTerms reads "Invoiced monthly on the 1st, due in 30 days".
func paymentTerms(t usagereport.TermsSummary) string {
	var parts []string
	if t.InvoiceFrequency != "" {
		part := "Invoiced " + strings.ToLower(t.InvoiceFrequency)
		if t.InvoiceDayOfMonth > 0 {
			part += " on the " + usagereport.Ordinal(int(t.InvoiceDayOfMonth))
		}
		parts = append(parts, part)
	}
	if t.NetDays > 0 {
		parts = append(parts, fmt.Sprintf("due in %d days", t.NetDays))
	}
	if t.NextInvoice != "" {
		parts = append(parts, "next invoice "+t.NextInvoice)
	}
	return strings.Join(parts, ", ")
}

// invoiceTerms reads "Pay by invoice, due in 45 days, valid while the
// contract runs".
func invoiceTerms(a usagereport.ArrangementTerms, currency string) string {
	parts := []string{"Pay by " + strings.ToLower(a.Type)}
	if a.NetDays > 0 {
		parts = append(parts, fmt.Sprintf("due in %d days", a.NetDays))
	}
	if a.CreditLimit != "" {
		parts = append(parts, "credit limit "+usagereport.FormatAmount(usagereport.ParseDecimal(a.CreditLimit), currency))
	}
	switch {
	case a.EndsAt != "":
		parts = append(parts, "until "+a.EndsAt)
	case a.EndsWithContract:
		parts = append(parts, "valid while the contract runs")
	}
	return strings.Join(parts, ", ")
}

// feePrice is a fee's price with how it is made up, e.g. "$4,000 / month
// (4 × $1,000 / server)".
func feePrice(p usagereport.PriceSummary) string {
	if p.Quantity != "" {
		return fmt.Sprintf("%s (%s)", p.Price, p.Quantity)
	}
	return p.Price
}

// discountCell is a price's discount, with what a fee comes to after it.
func discountCell(p usagereport.PriceSummary) string {
	if p.DiscountPercent == 0 {
		return "—"
	}
	if p.PriceAfterDiscount != "" {
		return fmt.Sprintf("%d%% off: %s", p.DiscountPercent, p.PriceAfterDiscount)
	}
	return fmt.Sprintf("%d%% off", p.DiscountPercent)
}
