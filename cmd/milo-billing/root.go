// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"io"

	"github.com/spf13/cobra"
	"go.datum.net/datumctl/plugin"
)

// newRootCommand builds `datumctl billing`. plugin.NewRootCmd adds the
// --org, --project and --output flags, pre-filled from the datumctl context,
// for every subcommand.
func newRootCommand(out io.Writer, newAPI func() (api, error)) *cobra.Command {
	root := plugin.NewRootCmd(pluginName, pluginDescription)
	root.Long = `Work with billing on Datum Cloud: metered usage and spend for your
organization or project, and the billing account it is billed to, with its
prices, discounts, contract, credits, invoices and payment methods.

Everything is read with your datumctl session and changes nothing. With a
project selected (in your context or with --project), commands are about that
project's usage and the billing account it is billed to. Otherwise they are
about the organization's; pass --account when it has more than one billing
account.`
	root.Example = `  # Usage and spend for the current billing cycle
  datumctl billing usage

  # The billing account: status, payment terms, discounts and contract
  datumctl billing account

  # What the account is charged, and its credits and balance
  datumctl billing prices
  datumctl billing credits

  # Datum's public price list, with no account needed
  datumctl billing prices --public

  # What a month of expected usage would cost
  datumctl billing estimate --usage 'egress=800GB' --usage 'vcpu=4380h'

  # Invoices and payment methods
  datumctl billing invoices
  datumctl billing payment-methods

  # The meters usage is reported for
  datumctl billing meters`
	root.Args = cobra.NoArgs
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.SetOut(out)

	root.AddCommand(
		newUsageCommand(out, newAPI),
		newMetersCommand(out, newAPI),
		newAccountCommand(out, newAPI),
		newPricesCommand(out, newAPI),
		newEstimateCommand(out, newAPI),
		newCreditsCommand(out, newAPI),
		newInvoicesCommand(out, newAPI),
		newPaymentMethodsCommand(out, newAPI),
	)
	return root
}
