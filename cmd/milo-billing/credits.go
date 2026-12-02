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

// creditBalance is `billing credits` as JSON or YAML.
type creditBalance struct {
	BillingAccount string `json:"billingAccount"`
	usagereport.BalanceSummary
}

func newCreditsCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	all := false
	cmd := &cobra.Command{
		Use:   "credits",
		Short: "Show the billing account's credits and balance",
		Long: `Show the billing account's credits and balance: the credit left, what is
owed on invoices already issued, an estimate of the current billing period
(usage so far, how much of it credit covers and what would be due), and each
credit with what is left of it and when it expires.

Credit is used automatically, the credit that expires first first, before
anything is charged to the payment method. The current period's figures are
estimates until its invoice is issued.`,
		Example: `  datumctl billing credits

  # Include credits that expired or were voided
  datumctl billing credits --all`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.Flags().BoolVar(&all, "all", false, "Include expired, voided and failed credits")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runCredits(ctx, out, client, target, format, all)
		})
	}
	return cmd
}

func runCredits(ctx context.Context, out io.Writer, client api, target billingAccount, format string, all bool) error {
	// Either read says something without the other: the balance has what
	// is left, the grants why they were given and the ones that ended.
	balance, balanceErr := client.balance(ctx, target.org, target.account.Name)
	grants, grantsErr := client.creditGrants(ctx, target.org, target.account.Name)
	if balanceErr != nil && grantsErr != nil {
		return balanceErr
	}
	result := creditBalance{
		BillingAccount: target.account.Name,
		BalanceSummary: usagereport.SummarizeBalance(balance, grants, all),
	}

	return emit(out, format, result, func() error {
		heading := "Credits and balance for billing account " + target.title()
		if result.AsOf != "" {
			heading += ", as of " + strings.Replace(strings.TrimSuffix(result.AsOf, "Z"), "T", " ", 1) + " UTC"
		}
		_, _ = fmt.Fprintf(out, "%s\n\n", heading)

		if balanceErr != nil {
			_, _ = fmt.Fprintf(out, "The live balance couldn't be read (%v), so only the credits are listed.\n", balanceErr)
		} else {
			if err := printFields(out, "", [][2]string{
				{"Credit remaining", result.CreditRemaining},
				{"Owed on issued invoices", result.AmountOwed},
			}); err != nil {
				return err
			}
			p := result.CurrentPeriod
			_, _ = fmt.Fprintf(out, "\nCurrent billing period (%s), estimated\n", p.Period)
			if err := printFields(out, "  ", [][2]string{
				{"Usage so far", p.Spend},
				{"Covered by credit", p.CreditUsed},
				{"Due if invoiced now", p.AmountDue},
				{"Credit left after", p.CreditRemaining},
			}); err != nil {
				return err
			}
		}

		_, _ = fmt.Fprintln(out)
		if len(result.Credits) == 0 {
			_, _ = fmt.Fprintln(out, "No credits.")
		} else {
			rows := make([][]string, 0, len(result.Credits))
			for _, c := range result.Credits {
				expires := c.ExpiresAt
				if expires == "" && c.Status == "Active" {
					expires = "never"
				}
				rows = append(rows, []string{
					c.Name, dash(c.Reason), c.Amount, dash(c.Used), dash(c.Remaining), dash(expires), dash(c.Status), dash(c.Description),
				})
			}
			if err := printTable(out, []string{"CREDIT", "REASON", "AMOUNT", "USED", "REMAINING", "EXPIRES", "STATUS", "DESCRIPTION"}, rows); err != nil {
				return err
			}
		}
		if grantsErr != nil {
			_, _ = fmt.Fprintf(out, "\nThe credit grants couldn't be read (%v), so reasons and ended credits are missing.\n", grantsErr)
		}
		if n := result.EndedCredits; n > 0 {
			_, _ = fmt.Fprintf(out, "\n%d expired, voided or failed %s hidden; use --all to show %s.\n",
				n, plural(n, "credit", "credits"), plural(n, "it", "them"))
		}
		return nil
	})
}
