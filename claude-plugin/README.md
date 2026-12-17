# milo-billing

A Claude Code plugin for billing on Datum Cloud. It teaches Claude to explain
what you're spending and what drives it, and to answer questions about your
invoices, payment problems, services, prices and credits.

| Skill | Use it to |
| --- | --- |
| `explain-spend` | See what you're spending this billing cycle and which meters, projects or regions it goes to. |
| `usage-spike` | Find the meter, the day and the project, region or load balancer behind a jump in usage. |
| `billing-problems` | Work out why billing isn't working (a failed or expired card, an overdue invoice, a suspended account) and what fixes it. |
| `invoices` | List invoices with their status, amount due and due date, and get the link to view or pay one. |
| `contract` | See what services you have, where they are, what they cost, and when each renews or ends. |
| `prices-and-credits` | See what your account pays per unit, your discounts, and how much credit is left. |

Claude picks the skill from what you ask, for example "what am I spending
this month?", "why did my egress jump last week?", "is my last invoice
paid?" or "when do our racks renew?".

Claude reads billing; it doesn't change it. You add payment methods, change
the default one and pay invoices on your organization's **Billing** page in
the [Datum Cloud portal](https://cloud.datum.net).

## Install

```bash
claude plugin marketplace add datum-cloud/claude-code-plugins
claude plugin install milo-billing@datum-claude-code-plugins
```

## Prerequisites

- [`datumctl`](https://www.datum.net/docs/datumctl/install), signed in with
  `datumctl login` and pointed at an organization or project with
  `datumctl ctx use`. The `datum-cloud` plugin's `sign-in` skill walks through
  it.
- The billing plugin for datumctl: `datumctl plugin install billing`. Keep it
  current with `datumctl plugin upgrade billing`; the account, invoice,
  payment method, price, credit and estimate commands need a recent
  version.
- An organization role for anything beyond usage. A project's usage is
  readable with the billing viewer role that an organization's Viewer, Editor
  and Owner roles include; the billing account, its invoices and its payment
  methods belong to the organization.

## Develop

The plugin lives next to the code it describes: the `datumctl billing` plugin
in [`cmd/milo-billing`](../cmd/milo-billing) and the API in [`api/`](../api).
When a command, a flag or what a figure means changes, update the matching
skill in the same pull request.

Three things the skills must keep to:

- Spend is after the plan's discounts, and before taxes, credits and minimum
  commitments (`UsageSpend` in `api/usage/v1alpha1`).
- Product codes (SKUs) are internal. A skill never tells Claude to show one.
- A skill only names `datumctl billing` commands that exist.
  `test/claudeplugin` fails on one it doesn't know.

To try a local change, load the plugin from this folder:

```bash
claude --plugin-dir ./claude-plugin
claude plugin validate ./claude-plugin
```

Bump `version` in `.claude-plugin/plugin.json` for every change you want users
to receive. The marketplace lists this folder from the default branch, so a
change ships when it merges with a new version, and users get an update only
when that version changes.
