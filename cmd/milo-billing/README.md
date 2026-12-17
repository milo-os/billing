# milo-billing

The [datumctl](https://github.com/datum-cloud/datumctl) billing plugin. It
shows metered usage and spend for an organization or project, and the billing
account it is billed to: prices, discounts, services, credits, invoices and
payment methods. It reads with your datumctl session, the same APIs the cloud
portal's Usage and Billing pages use, and changes nothing.

```sh
datumctl plugin install billing
```

| Command | Shows |
| --- | --- |
| `datumctl billing usage` | Usage and spend per meter, for a billing cycle or date range |
| `datumctl billing meters` | The meters usage is reported for, with units and dimensions |
| `datumctl billing account` | The billing account: status, payment terms, discounts and services |
| `datumctl billing prices` | What the account is charged: usage rates, fees and discounts; `--public` for Datum's public price list |
| `datumctl billing estimate` | What a month of expected usage costs, tier by tier, at the account's prices or the public ones |
| `datumctl billing credits` | Credits and balance, and the current billing period so far |
| `datumctl billing invoices` | Invoices, with what is due and a link to each |
| `datumctl billing payment-methods` | Payment methods and which is the default |

## Usage

```sh
# Usage and spend for the current billing cycle
datumctl billing usage

# The previous billing cycle, for one project
datumctl billing usage --cycle previous --project my-project

# Break each meter down by project, or by any dimension the meter declares
datumctl billing usage --by project_name
datumctl billing usage --by region

# Usage per day over a custom range, as JSON
datumctl billing usage --daily --from 2026-10-01 --to 2026-10-15 -o json

# The meters usage is reported for, with their units and dimensions
datumctl billing meters
```

```text
Usage for organization acme, current billing cycle (1 Oct - 1 Nov 2026)

SERVICE      METER                                USAGE        SPEND
Compute      Compute Instance Memory Seconds      272 GB·h     $4.48
Compute      Compute Instance Milli-CPU Seconds   136 vCPU·h   $6.85
Networking   ALB Egress                           42.8 MB      $0
Networking   ALB Requests                         15,210       $0.02

Spend this period: $11.35
9 meters with no usage hidden; use --all to show them.
```

- **Scope.** With a project selected (in your context or with `--project`),
  the query is made in the project's context and only sees that project's
  usage. Otherwise it reads the organization's.
- **Billing cycles** come from the billing account's payment terms, or from
  its contract once that has started, like the portal's cycle picker;
  `--from`/`--to` read any range instead.
- **Spend** is priced the way the invoice prices it: after your plan's
  discounts, and before taxes, credits and minimum commitments. It is per
  meter, so `--by` and `--daily` show usage only.
- **Discounts.** When a discount took something off, the table adds what the
  usage costs before it and what it takes off, so a spend of `$0` reads as
  discounted, not free:

  ```text
  SERVICE      METER          USAGE      BEFORE DISCOUNT   DISCOUNT            SPEND
  Compute      Memory         272 GB·h   $4.48             −$4.48 (100% off)   $0
  Networking   ALB Requests   15,210     $0.02             −$0.02 (100% off)   $0

  Spend this period: $0 after a $4.50 discount (100% off $4.50)
  ```
- **`-o json|yaml`** prints the API's `UsageQuery`, spec and status.

## The billing account

`account`, `prices`, `credits`, `invoices` and `payment-methods` are about one
billing account:

- With a project selected (in your context or with `--project`), the account
  that project is billed to.
- Otherwise the organization's account. An organization with more than one
  needs `--account <name>`; the error lists them.
- `--account` always wins, so you can look at another of the organization's
  accounts from inside a project.

Billing accounts belong to the organization, so these need an organization
role (Viewer, Editor or Owner), even for a project you can see usage in.

```sh
# Status, payment terms, default payment method, discounts and services
datumctl billing account

# What the account is charged; narrow a long list
datumctl billing prices
datumctl billing prices --search egress
datumctl billing prices --type usage   # or: fees

# Datum's public price list; needs no organization or account
datumctl billing prices --public

# Credit left, what is owed, and the current period so far
datumctl billing credits
datumctl billing credits --all         # include expired and voided credits

# Invoices, newest first
datumctl billing invoices
datumctl billing invoices --status PastDue
datumctl billing invoices --limit 0    # all of them

# Payment methods
datumctl billing payment-methods

# One of an organization's several accounts
datumctl billing invoices --org my-org --account my-account
```

```text
$ datumctl billing account
Billing account acme-main (Acme), organization acme

Status:          Ready: Billing account is active.
Currency:        USD
Billing cycle:   18 Oct - 18 Nov 2026
Payment terms:   Invoiced monthly on the 1st, due in 30 days
Payment method:  Visa ending 4242, expires 10/2030 (Active)
Projects:        2
Discounts:       Discounts on 2 of the account's 3 prices
  20% off ALB Egress
  10% off Dedicated server

Services
SERVICE               LOCATION   PRICE                                DISCOUNT                  RENEWS         LAST DAY
Colocation Rack       Chicago    $1,000 / month (1 × $1,000 / rack)   —                         —              2026-12-31
Colocation Rack       Dallas     $2,000 / month (2 × $1,000 / rack)   10% off: $1,800 / month   2027-01-01     —
Rack Setup            Dallas     $500 (1 × $500)                      —                         charged once   —
```

```text
$ datumctl billing prices
Prices for billing account acme-main (Acme), before discounts and taxes

SERVICE      NAME               PRICE                                            STANDARD                DISCOUNT
Colocation   Colocation Rack · Dallas   $2,000 / month (2 × $1,000 / rack), billed in advance   —                10% off: $1,800 / month
Compute      Compute vCPU       $0.036 per vCPU per hour                         —                       —
Networking   ALB Egress         0 – 100 GB: Free                                 0 – 100 GB: Free        20% off
                                100 GB+: $0.08 per GB                            100 GB+: $0.10 per GB

Discounts on 2 of the account's 3 prices.

STANDARD is the public price for the same item, shown where it differs from yours.
```

```text
$ datumctl billing prices --public
Public prices in USD, before discounts and taxes

SECTION           ITEM              PRICE
Networking        Data transfer     0 – 100 GB: Free
                                    100 GB+: $0.10 per GB
                  Private links     $0.20 per GB (announced, not billed yet)
Compute           CPU               $0.036 per vCPU per hour
                  Requests          $2.00 per million requests
Not on the page   Legacy transfer   $0.08 per GB

Above 100 TB a month: contact us for volume pricing.
```

```text
$ datumctl billing estimate --usage 'transfer=800GB' --usage 'cpu=4380h'
Estimate for one month at the prices of billing account acme-main (Acme), in USD

ITEM            USAGE                                        RATE                                                         STANDARD            AMOUNT
Data transfer   100 GB                                       Free                                                         From $0.10 per GB   $0.00
                700 GB                                       $0.08 per GB                                                                     $56.00
                800 GB                                       line total                                                                       $56.00
                                                             less 20% discount                                                                -$11.20
                                                             at the standard price                                                            $70.00
CPU             15,768,000 vCPU-seconds (4,380 vCPU-hours)   $0.00001000 per vCPU per second ($0.036 per vCPU per hour)   —                   $157.68

Total before discounts:  $213.68
Discounts:               -$11.20
Total after discounts:   $202.48
```

Name usage by its price list item (`transfer`), its meter, or its price's name,
in the price's unit. Data units work as the price tables count them: a TB is
1,000 GB and a TiB 1,024 GiB. For a price over time, a time unit means the thing times hours:
`4380h` of a per-second vCPU price is 4,380 vCPU-hours, six vCPUs for a
730-hour month. K, M, B and T, in capitals, work for counts (`50M`); a
lower-case `m` is refused, since it could be minutes or months, and so are
bits (`10Gb`). Usage the public price list calls free counts as nothing, and
an announced item as not billed, only with `--public`. Where a rate depends on
a dimension, name it in brackets: `--usage 'memory[region=eu]=730h'`. Usage of
the same rate is added together, so it shares one free allowance.

Each tier is rounded to the cent and discounted the way an invoice line is, so
for the same usage an invoice comes to the same amounts. The estimate says
where an invoice can still differ, and leaves out fixed fees unless
`--include-fees` is given. When some usage has no price, it gives a subtotal,
never a total, and lists what it couldn't price. `--public` estimates at
Datum's public prices:

```text
$ datumctl billing estimate --usage 'transfer=5TB' --usage 'cpu=4380h' --public
Estimate for one month at public prices, in USD

ITEM            USAGE                                        RATE                                                         AMOUNT
Data transfer   100 GB                                       Free                                                         $0.00
                4,900 GB                                     $0.10 per GB                                                 $490.00
                5 TB                                         line total                                                   $490.00
CPU             15,768,000 vCPU-seconds (4,380 vCPU-hours)   $0.00001000 per vCPU per second ($0.036 per vCPU per hour)   $157.68

Total before discounts:  $647.68
```

```text
$ datumctl billing credits
Credits and balance for billing account acme-main (Acme), as of 2026-10-21 12:00:00 UTC

Credit remaining:         $80.00
Owed on issued invoices:  $2,400.00

Current billing period (18 Oct - 18 Nov 2026), estimated
  Usage so far:         $60.00
  Covered by credit:    $60.00
  Due if invoiced now:  $0
  Credit left after:    $20.00

CREDIT    REASON        AMOUNT    USED      REMAINING   EXPIRES      STATUS   DESCRIPTION
welcome   Promotional   $500.00   $420.00   $80.00      2027-01-01   Active   Welcome credit

1 expired, voided or failed credit hidden; use --all to show it.
```

- **Prices** are the account's own, which can differ from the public price
  list, and are before discounts and taxes. A fee at a location is
  listed once for each. An account whose plan isn't published has no prices
  to list.
- **STANDARD** appears beside any of the account's usage rates or plan fees
  that differ from the public price for the same meter or fee, whether the
  public price is higher or lower. Only the rates that differ are shown, and
  never for a discount alone or a contract's fees. When every price that has
  a public price matches it, the table ends with "Your prices are the standard
  prices." If the public price list can't be read, the account's prices are
  still listed, with a note.
- **`--public`** lists Datum's public price list in place of the account's:
  what a new customer pays, in the pricing page's sections and order, with
  every tier and the pricing page's "contact us" thresholds as notes. Prices
  left off the pricing page but still billed are listed under `Not on the
  page`; announced items aren't billed yet. It works with no organization,
  project or billing account, `--search` and `--type` narrow it, and
  `-o json|yaml` gives every rate as an exact decimal string with its
  currency. Before staff publish the list, it says so.
- **The contract** shows when the account has one: its fees, the day it bills
  on, its term and what happens when the term ends. From 90 days before the
  end it adds a reminder to talk to your account manager; contracts aren't
  renewed or changed here or in the portal.
- **Credits** are used automatically, the one expiring first first, before
  anything is charged to the payment method. The current period's figures are
  estimates until its invoice is issued. If the live balance can't be read,
  the credits are still listed, without what is left of them.
- **Invoices** appear once issued; the current cycle's charges are in `usage`
  and `credits` until then. `LINK` opens the invoice's hosted page, to view,
  download or pay it.
- **Payment methods** show only what identifies them: brand or bank, last
  four digits and a card's expiry. They are added and changed in the portal.
- **`-o json|yaml`** prints the summary the table is built from, with
  display-ready amounts, not the API objects. Contact details, postal
  addresses, tax IDs and card or bank numbers are left out.

## Development

The plugin is its own Go module, so the datumctl SDK's dependencies don't
move the operator's; it builds against this repo's API types through a
`replace`.

```sh
cd cmd/milo-billing
go test ./...
go build -o milo-billing .

# Run it outside datumctl with the context datumctl would inject
DATUM_API_HOST=api.staging.env.datum.net \
DATUM_CREDENTIALS_HELPER="$(which datumctl)" \
DATUM_ORG=my-org \
  ./milo-billing
```

Publishing a GitHub release runs `.github/workflows/release-plugin.yaml`:
goreleaser attaches the per-platform archives, and a PR bumps
`plugins/billing.yaml` in the [milo-os/cli-plugins](https://github.com/milo-os/cli-plugins)
catalog. That action only updates an existing entry, so the first catalog
entry is added by hand.
