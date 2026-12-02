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

const defaultInvoiceLimit = 12

// invoiceList is `billing invoices` as JSON or YAML.
type invoiceList struct {
	BillingAccount string                       `json:"billingAccount"`
	Invoices       []usagereport.InvoiceSummary `json:"invoices"`
}

type invoiceOptions struct {
	status string
	limit  int
}

func newInvoicesCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	opts := invoiceOptions{}
	cmd := &cobra.Command{
		Use:   "invoices",
		Short: "List the billing account's invoices, with what is due and a link to each",
		Long: `List the billing account's invoices, newest first: the invoice number, the
period it covers, its status (Open, Paid, PastDue or Void), the total, what is
left to pay and when it is due, and a link to view, download or pay it.

An invoice appears once it has been issued. The current billing cycle's
charges are in "datumctl billing usage" and "datumctl billing credits" until
then.`,
		Example: `  # The latest invoices
  datumctl billing invoices

  # Only what is overdue, or still to pay
  datumctl billing invoices --status PastDue
  datumctl billing invoices --status Open

  # Every invoice, as JSON
  datumctl billing invoices --limit 0 -o json`,
		Args: cobra.NoArgs,
	}
	name := addAccountFlag(cmd)
	cmd.Flags().StringVar(&opts.status, "status", "", "Only invoices in this status: Open, Paid, PastDue or Void")
	cmd.Flags().IntVar(&opts.limit, "limit", defaultInvoiceLimit, "Most invoices to show, newest first; 0 for all")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		switch strings.ToLower(opts.status) {
		case "", "open", "paid", "pastdue", "void":
		default:
			return usageErrorf("unknown --status %q; use Open, Paid, PastDue or Void", opts.status)
		}
		if opts.limit < 0 {
			return usageErrorf("--limit can't be negative; use 0 for every invoice")
		}
		return accountCommand(cmd, newAPI, *name, func(ctx context.Context, client api, target billingAccount, format string) error {
			return runInvoices(ctx, out, client, target, format, opts, time.Now())
		})
	}
	return cmd
}

func runInvoices(ctx context.Context, out io.Writer, client api, target billingAccount, format string, opts invoiceOptions, now time.Time) error {
	invoices, err := client.invoices(ctx, target.org, target.account.Name)
	if err != nil {
		return err
	}
	all := usagereport.SummarizeInvoices(invoices, opts.status, 0, now)
	list := invoiceList{BillingAccount: target.account.Name, Invoices: all}
	if opts.limit > 0 && len(all) > opts.limit {
		list.Invoices = all[:opts.limit]
	}

	return emit(out, format, list, func() error {
		_, _ = fmt.Fprintf(out, "Invoices for billing account %s\n\n", target.title())
		if len(list.Invoices) == 0 {
			if opts.status != "" {
				_, _ = fmt.Fprintf(out, "No %s invoices.\n", opts.status)
			} else {
				_, _ = fmt.Fprintln(out, "No invoices yet. An invoice appears once a billing cycle has closed.")
			}
			return nil
		}
		rows := make([][]string, 0, len(list.Invoices))
		var problems []string
		for _, inv := range list.Invoices {
			status := inv.Status
			if inv.Overdue && inv.Status == "Open" {
				status = "Open, overdue"
			}
			due := inv.DueDate
			if inv.PaidAt != "" {
				due = "paid " + inv.PaidAt
			}
			rows = append(rows, []string{
				dash(inv.Number), inv.PeriodStart + " to " + inv.PeriodEnd, dash(status),
				dash(inv.Total), dash(inv.AmountDue), dash(due), dash(inv.Link),
			})
			if inv.Problem != "" {
				problems = append(problems, fmt.Sprintf("%s: %s", invoiceLabel(inv), inv.Problem))
			}
		}
		if err := printTable(out, []string{"NUMBER", "PERIOD", "STATUS", "TOTAL", "AMOUNT DUE", "DUE", "LINK"}, rows); err != nil {
			return err
		}
		if hidden := len(all) - len(list.Invoices); hidden > 0 {
			_, _ = fmt.Fprintf(out, "\n%d older %s hidden; use --limit 0 to show %s.\n",
				hidden, plural(hidden, "invoice", "invoices"), plural(hidden, "it", "them"))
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

// invoiceLabel names an invoice by its number, or its period before it has one.
func invoiceLabel(inv usagereport.InvoiceSummary) string {
	if inv.Number != "" {
		return "Invoice " + inv.Number
	}
	return "Invoice for " + inv.PeriodStart + " to " + inv.PeriodEnd
}
