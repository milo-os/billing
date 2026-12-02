// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"go.miloapis.com/billing/internal/usagereport"
)

// paymentMethodList is `billing payment-methods` as JSON or YAML.
type paymentMethodList struct {
	BillingAccount string                             `json:"billingAccount"`
	PaymentMethods []usagereport.PaymentMethodSummary `json:"paymentMethods"`
}

func newPaymentMethodsCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "payment-methods",
		Short: "List the billing account's payment methods and which is the default",
		Long: `List the payment methods on the billing account: the card brand, last four
digits and expiry, or the bank account, with each one's status and which one
invoices are charged to. Card and account numbers are never shown.

Payment methods are added and changed on the organization's Billing page in
the Datum Cloud portal.`,
		Example: `  datumctl billing payment-methods
  datumctl billing payment-methods --org my-org --account my-account -o json`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runPaymentMethods(ctx, out, client, target, format, time.Now())
		})
	}
	return cmd
}

func runPaymentMethods(ctx context.Context, out io.Writer, client api, target billingAccount, format string, now time.Time) error {
	methods, err := client.paymentMethods(ctx, target.org, target.account.Name)
	if err != nil {
		return err
	}
	defaultName := ""
	if ref := target.account.Spec.DefaultPaymentMethodRef; ref != nil {
		defaultName = ref.Name
	}
	list := paymentMethodList{BillingAccount: target.account.Name, PaymentMethods: []usagereport.PaymentMethodSummary{}}
	for _, pm := range methods {
		list.PaymentMethods = append(list.PaymentMethods, usagereport.SummarizePaymentMethod(pm, defaultName, now))
	}

	return emit(out, format, list, func() error {
		_, _ = fmt.Fprintf(out, "Payment methods for billing account %s\n\n", target.title())
		if len(list.PaymentMethods) == 0 {
			_, _ = fmt.Fprintln(out, "No payment methods. Add one on the organization's Billing page in the Datum Cloud portal.")
			return nil
		}
		rows := make([][]string, 0, len(list.PaymentMethods))
		var problems []string
		for _, pm := range list.PaymentMethods {
			isDefault := ""
			if pm.Default {
				isDefault = "default"
			}
			name := pm.DisplayName
			if name == "" {
				name = pm.Name
			}
			rows = append(rows, []string{name, paymentMethodDetails(pm), pm.Status, dash(isDefault)})
			if pm.Problem != "" {
				problems = append(problems, fmt.Sprintf("%s: %s", name, pm.Problem))
			}
		}
		if err := printTable(out, []string{"NAME", "PAYMENT METHOD", "STATUS", "DEFAULT"}, rows); err != nil {
			return err
		}
		if len(problems) > 0 {
			_, _ = fmt.Fprintln(out)
			for _, p := range problems {
				_, _ = fmt.Fprintln(out, p)
			}
		}
		return nil
	})
}

var cardBrands = map[string]string{
	"visa": "Visa", "mastercard": "Mastercard", "amex": "American Express", "discover": "Discover",
	"diners": "Diners Club", "jcb": "JCB", "unionpay": "UnionPay",
}

// paymentMethodDetails identifies a payment method without its number, e.g.
// "Visa ending 4242, expires 10/2030".
func paymentMethodDetails(pm usagereport.PaymentMethodSummary) string {
	switch {
	case pm.Card != nil:
		brand := cardBrands[strings.ToLower(pm.Card.Brand)]
		if brand == "" {
			brand = "Card"
		}
		expiry := "expires " + pm.Card.Expiry
		if pm.Card.Expired {
			expiry = "expired " + pm.Card.Expiry
		}
		return fmt.Sprintf("%s ending %s, %s", brand, pm.Card.Last4, expiry)
	case pm.BankAccount != nil:
		bank := pm.BankAccount.BankName
		if bank == "" {
			bank = "Bank account"
		}
		if pm.BankAccount.AccountType != "" {
			bank += " " + pm.BankAccount.AccountType
		}
		if pm.BankAccount.Last4 != "" {
			bank += " ending " + pm.BankAccount.Last4
		}
		return bank
	case pm.Type != "":
		return pm.Type
	}
	return "—"
}
