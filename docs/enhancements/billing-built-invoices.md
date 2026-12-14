---
status: implementable
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Billing Builds Its Own Invoices

- [Summary](#summary)
- [Motivation](#motivation)
  - [What Subscriptions Cost Us](#what-subscriptions-cost-us)
  - [What the Spike Showed](#what-the-spike-showed)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Who Does What](#who-does-what)
  - [Services](#services)
  - [The Invoice Date](#the-invoice-date)
  - [The Invoice Run](#the-invoice-run)
  - [Usage](#usage)
  - [Child Services](#child-services)
  - [One-Time Fees and Staff Lines](#one-time-fees-and-staff-lines)
  - [Review Holds](#review-holds)
  - [Credits](#credits)
  - [Locations and Tax](#locations-and-tax)
  - [Upcoming Invoices and Previews](#upcoming-invoices-and-previews)
  - [Amounts Reported After the Month](#amounts-reported-after-the-month)
  - [Dates and Times](#dates-and-times)
  - [User Stories](#user-stories)
- [Design Details](#design-details)
  - [API Changes](#api-changes)
  - [Billing's Controllers](#billings-controllers)
  - [Usage Provider](#usage-provider)
  - [Invoicing Provider](#invoicing-provider)
  - [Validation](#validation)
  - [RBAC](#rbac)
  - [Activity](#activity)
- [What Goes Away](#what-goes-away)
- [Rollout](#rollout)
  - [Carrying Over What OpenMeter Billed](#carrying-over-what-openmeter-billed)
- [Testing](#testing)
- [Alternatives](#alternatives)
- [Open Questions](#open-questions)
- [Implementation History](#implementation-history)

Tracked in [#359](https://github.com/milo-os/billing/issues/359), part of
[#357](https://github.com/milo-os/billing/issues/357). It builds on
[Pricing by Location][location-pricing] and replaces the parts of
[Contract Billing](contract-billing.md) and
[Contract Renewals](contract-renewals.md) that depend on OpenMeter
subscriptions.

## Summary

Today OpenMeter does four jobs for billing: it meters usage, prices it,
schedules fixed fees through subscriptions, and decides what goes on each
invoice. This enhancement keeps OpenMeter for the first two and moves the
other two into billing.

- **Services.** What an account has is the lines of its Offer, each at a
  location, each with its own activation, billing start, renewal and end
  dates.
- **One invoice date per account,** taken from its first service or first
  usage, never on the 29th to 31st, and changeable by staff.
- **The invoice run.** On each account's invoice date, billing bills every
  service period due before the next invoice date, usage since the last
  invoice, and one-time fees. It records what each invoice covered, so no
  period is billed twice or skipped.
- **An upcoming invoice per account** that billing keeps up to date until
  its date, as a draft only staff can see. Staff add one-off lines straight
  to it, or to an invoice they send now. `Charge` and `ChargeDraft` go away.
- **Usage** is priced by the usage provider for whatever period billing asks
  for, from the Offer's prices, with OpenMeter's pricing library.
- **Checks** hold invoices that look wrong for staff, before they reach
  Stripe.
- **Stripe** issues the invoice and calculates tax, as now.

## Motivation

### What Subscriptions Cost Us

An OpenMeter subscription has one plan and one billing day, starts now or
later, and invoices fees billed in advance as soon as it starts. Most of our
contract work has been working around that:

- A contract can't start in the past. Catch-up lines cover up to 31 days.
- Every fee shares the subscription's billing day. A fee added mid-month is
  charged from the next billing date, and annual fees line up with the
  subscription's anchor rather than their own start.
- Changing the plan ends the subscription and starts another, which charges
  one-time fees again and fees billed in advance twice. Amendments wait for
  the next billing date, and per-account bridge plans carry tiers across.
- A contract's billing day can't change, and a contract can't be removed.
- A line can't be taken off a pending invoice, so staff charges are held
  back until a day before the invoice date. Billing keeps its own `Charge`
  and `ChargeDraft` resources, with invoice groups and a removable-until
  time, mostly to work around that.
- Testing needs a patched OpenMeter whose clock can be moved.

None of these are rules we want. They come from the subscription model, and
some of the rules we do want can't be built on it at all: a renewal date per
service, invoicing one service early and skipping it next time, or a service
that started any time in the past.

### What the Spike Showed

[#358](https://github.com/milo-os/billing/issues/358) tested the two risky
parts on staging:

- **Pricing usage outside OpenMeter's invoices.** Invoices with metered
  usage were priced again from the meter and the plan's prices, with
  OpenMeter's rating library. Every repriced line matched OpenMeter's to the
  cent, including tiered prices and discounts.
- **An invoice run.** A contract account was run through three invoice
  dates on the rules below and written to the Stripe sandbox with the same
  Products as today's writer. Where both systems bill the same period, the
  amounts match. Where totals differ, it's the rules: one-time fees on the
  next invoice instead of their own, and an annual fee renewing on its own
  date instead of the subscription's anchor.

### Goals

- Each service bills on its own dates, and can be added, changed or ended
  without touching the rest.
- One invoice per account per invoice date, covering everything not yet
  invoiced.
- No period billed twice or skipped, provably, including when a run is
  repeated.
- A service can start any time in the past.
- Usage priced for any period, split at period boundaries and rounded once
  per line.
- Invoices that look wrong are held before they reach Stripe.
- The upcoming invoice staff see is the invoice that will be sent.
- Locations on services and invoice lines ([Pricing by
  Location][location-pricing]).
- The rules are plain date logic, tested without OpenMeter.

### Non-Goals

- **Replacing OpenMeter's metering.** Events, meters and usage queries stay.
- **Changing Stripe's role.** Stripe issues invoices, calculates and files
  tax, numbers invoices and takes payments, as now.
- **Customer statements, payment application and aging.** The ledger reads
  invoices and payments and doesn't depend on who built the invoice.
- **Revenue recognition reports and the accounting tie-out.** Every line
  already carries its service period.
- **Account addresses and exemption certificates**
  ([#156](https://github.com/milo-os/billing/issues/156)).
- **Non-payment** ([#219](https://github.com/milo-os/billing/issues/219)).

## Proposal

### Who Does What

| Job | Today | After |
|---|---|---|
| Take in usage events and add them up into meters | OpenMeter | OpenMeter |
| Usage for any period | OpenMeter | OpenMeter |
| Price usage (tiers, allowances, unit conversion, discounts) | OpenMeter, on its invoices | The usage provider, with OpenMeter's pricing library, for the period billing asks |
| What each account has | OpenMeter plans and subscriptions | Billing: the account's Offer |
| When each fee is due | OpenMeter subscriptions | Billing |
| When an invoice goes out and what's on it | OpenMeter | Billing |
| Write the invoice to Stripe, tax, numbers, payments | stripe-provider | stripe-provider |

### Services

A **service** is a line of the account's Offer: a catalog price at a
location, with a quantity, an amount when it differs from the list price, a
note for the invoice line, and whether it's billed in advance, in arrears or
once ([Pricing by Location][location-pricing]). This enhancement gives each
line its own dates:

- **Activation:** when the customer gets the service. It can be in the
  past.
- **Billing start:** when billing begins. Unset, it's the activation date,
  or the 1st of the next month when activation is on the 29th to 31st.
- **Renewal:** how often it renews (monthly, quarterly, annually), counted
  from billing start.
- **End:** when it stops, if it does.

Billing keeps, for each service, the last period it billed and the next
renewal date.

A service is the same service across Offer versions. Offers can't change
once published, so changing one service publishes a new version of the
account's Offer. A line keeps its identity, and with it its billing history,
when the new version carries it over. That's what lets staff change one
service without restarting the others.

**Proration** is off by default: services bill whole periods. Two cases
charge a stub at the daily rate:

- **A start on the 29th to 31st.** A service activated on 30 January starts
  billing on 1 February. Its first invoice bills 30 to 31 January at the
  daily rate, plus February. It renews on the 1st after that.
- **Lining a service up with the account.** When staff choose it, the
  service is charged a stub up to the account's invoice date and renews with
  the account from then on.

**Changing a service.** Staff change a service's quantity or amount from a
date, by publishing a new Offer version that keeps the line's key. Moving a
service to another location isn't a change: it ends the line and starts a
new one. For the period the change falls in:

| Change | Period not billed yet (in arrears) | Period already billed (in advance) |
|---|---|---|
| Increase (2 racks to 3, or a higher amount) | Split at the change: each part at its own values, at the daily rate | The difference, from the change to the end of the period at the daily rate, on the next invoice |
| Decrease (3 racks to 2, or a lower amount) | Split at the change: each part at its own values, at the daily rate | Nothing back. The decrease applies from the next renewal, as an ending service gets no partial refund |

So an extra rack added on the 10th of a period billed in advance on the 1st
is billed for the 10th to the end of that period on the next invoice, then
at three racks from the next renewal. It's never free, and it's never billed
twice. A decrease never refunds part of a period already billed. Staff can
add a credit line when that's been agreed.

**Ending a service.** Notice before the next renewal date ends the service at
the end of its paid period, with no partial refund. Usage up to the end
bills on the next invoice. When the period after the end has already been
invoiced (because it renews before the next invoice date), the next invoice
credits it.

### The Invoice Date

Each account has one invoice date. It's the first day the account uses
anything, committed or usage, with the 29th to 31st moved to the 1st.

- An account whose first service starts on 15 December is invoiced every
  15th. One starting on the 1st is on a calendar month.
- A usage-only account follows the same rule. Usage starting on 15 December
  is invoiced on 15 January, for 15 December to 14 January.
- The invoice date doesn't change when the first service ends.
- Staff can move it as an exception. The next invoice covers the gap.

This replaces a contract's `billingDay`, and the 1st for every account
without a contract.

### The Invoice Run

Every account has an **upcoming invoice**: an `InvoiceDraft` for its next
invoice date, which only staff can see. Customers see an invoice once it's
sent. Billing keeps it up to date as services, usage and the Offer
change, and staff add lines to it. On the invoice date, billing builds it a
last time, freezes it and sends it on: billing creates the customer's
`Invoice` from it, and the invoicing provider writes that to Stripe. The next upcoming invoice starts
straight away.

An invoice holds:

1. **Services billed in advance:** every period that starts before the next
   invoice date and hasn't been billed.
2. **Services billed in arrears:** every period that has ended and hasn't
   been billed.
3. **Usage, in arrears:** from the last invoice date to this one. Usage
   under a [child service](#child-services) is left out: it bills on its
   master's period instead, so the same meter is never billed under both
   rules.
4. **Child service overage:** for every master period that has ended and
   hasn't been billed.
5. **One-time fees** from the Offer, and [staff
   lines](#one-time-fees-and-staff-lines).
6. **Credits** for periods already invoiced that a cancellation gave back,
   and [credit grants](#credits).

Each line records where it came from: a service, usage, a credit, or staff.
Billing rebuilds its own lines whenever it updates a draft. It never changes
or drops a staff line.

Periods of a backdated service that were never billed are picked up by rule
2 or 1 like any other, however far back they go. After the run, each
service's next renewal date moves on past what was billed.

An example, for an account invoiced on the 15th. Service 1 starts on
15 December, and service 2 is delivered on 26 December. Both are monthly, in
advance.

| Invoice date | Service 1 | Service 2 | Usage |
|---|---|---|---|
| 15 Dec | 15 Dec – 14 Jan | | |
| 15 Jan | 15 Jan – 14 Feb | 26 Dec – 25 Jan and 26 Jan – 25 Feb | 15 Dec – 14 Jan |
| 15 Feb | 15 Feb – 14 Mar | 26 Feb – 25 Mar | 15 Jan – 14 Feb |

On 15 January service 2 bills two periods, because the second starts before
the next invoice date. After that it's billed one period ahead.

**Invoicing now.** Staff can invoice a service's next period, or some lines,
straight away: for a credit concern or a very large order. That builds a
separate invoice for just those lines. Lines moved off the upcoming invoice
leave it, and a service period billed this way is skipped by the next
account invoice, because it's already billed.

**Never twice, never skipped.** Every line billing writes names what it bills
for: a service and one of its periods, or a usage price and a usage period.
A period can end up on more than one invoice, when a service changes
mid-period or late usage arrives. So the rule is about amounts, not
invoices:

> For each service period and each usage period, a run bills what's owed
> for it, minus everything already billed for it on invoices that aren't
> voided, earlier corrections included.

What's owed for a service period follows [Changing a
service](#services), and is never less than what was billed in advance,
with one exception: a period that hadn't started when its service
[ended](#services) owes nothing, so everything billed for it comes back as
a credit.
What's owed for a usage period is its usage priced again in full. A
difference of zero bills nothing, so a repeated run bills nothing new.

Each account invoice is also named after its account and date. A run that's
repeated, interrupted or retried finds the invoice it already made. Once an
invoice is frozen, nothing rebuilds it.

### Usage

Billing asks the usage provider for priced usage: for an account, a period,
and the Offer that applied to each part of it. The provider queries the
meters and prices each line with OpenMeter's rating library, from the
Offer's own prices, the way it prices spend for the portals today.

- **Any period.** Usage is billed from one invoice date to the next,
  whatever day that is.
- **Split at the boundary.** A server running from 23:30 on 14 February to
  00:30 on 15 February bills 30 minutes in each period.
- **Rounded once.** Usage is kept in raw units and rounded to the cent once,
  on the invoice line.
- **An Offer change mid-period** prices usage before the change on the old
  Offer and after it on the new one, with tiers and free allowances counted
  across the whole period. No bridge plan.
- **Complete days only.** The run waits until the usage pipeline reports
  every day in the period complete, up to a configured limit, and then holds
  the invoice instead of sending it short.
- **Late usage.** The pipeline accepts late events for 30 days. Each run
  prices every earlier usage period inside that window again, in full, for
  each usage price. A period stays in the window until the first run after
  its 30 days are up, so events that arrive after the run before that are
  still billed: January's usage, open until 3 March, is priced on 1 February,
  1 March and 1 April. It bills the repriced amount minus everything already
  invoiced for that price and period, on every invoice and earlier
  correction, as a line for the earlier period. A period is repriced on
  more than one run, and a correction is never billed twice: the second run
  subtracts the first correction too. An example:

  | Run | Repriced December usage | Already billed for December | Line |
  |---|---|---|---|
  | 1 Jan | $100.00 | $0.00 | $100.00 for December |
  | 1 Feb | $112.00 (late events) | $100.00 | $12.00 for December |
  | 1 Feb, run again | $112.00 | $112.00 | none |
  | 1 Mar | not repriced: December is outside the 30-day window | | |

  When a corrected total comes out lower, the same rule gives a negative
  difference, and the next invoice credits it as a line for the earlier
  period. A credit never takes a period below zero. The usage change check
  in [Review Holds](#review-holds) holds an invoice whose correction is
  large, either way, for staff to look at first.

### Child Services

A **child service** is usage that only makes sense against a commitment:
power above a power reservation, or bandwidth above a committed port. It
belongs to a **master** service.

- It takes its master's account, location and renewal dates.
- It's billed in arrears, measured against the master's commitment over
  the master's own period, not the account's invoice period. Commitment and
  overage always cover the same days. A master that renews on the 1st, on
  an account invoiced on the 15th, measures overage from the 1st to the
  1st, and it goes on the first invoice after that period ends.
- On the invoice, its lines sit under the master's.
- Ending the master ends its children.

An example: a customer reserves 10 kW of power in Dallas, billed monthly in
advance. Anything above 10 kW in the period bills as power overage in
Dallas, on the next invoice.

### One-Time Fees and Staff Lines

**One-time fees agreed with the customer** stay on the Offer, as one-time
service lines: a setup fee in a contract, or a cage build. A one-time fee
goes on the first invoice on or after its activation date.

**Everything staff add after that** is a line on an invoice, the way
Stripe's own invoice editor works: remote hands, a cross connect install, a
correction. Staff either:

- add lines to the account's **upcoming invoice**, where they go out with
  everything else on its date; or
- make a **separate invoice** with the lines, preview it, and send it now.

A staff line is picked from the price list, which fills in its description,
price, unit, SKU and tax code, or typed as a custom item. Staff can set the
quantity, service period, tax code, discount and a note, as they do on a
`Charge` today. Staff can change or remove a line any time before its
invoice is frozen. Nothing is held back until a day before the invoice
date.

That replaces `Charge` and `ChargeDraft`:

| Today | After |
|---|---|
| A `Charge` on the next invoice | A staff line on the upcoming invoice |
| A `Charge` to invoice now | A separate invoice, sent now |
| A `ChargeDraft` to prepare and preview several lines | A separate invoice, kept as a draft and previewed until staff send it |
| An invoice group, so related charges go out together | Lines on the same invoice |
| `removableUntil` | Until the invoice is frozen |

Ad hoc lines don't go on the Offer. Pay-as-you-go accounts share the default
Offer, and a one-off charge isn't something an account has.

### Review Holds

Before an invoice leaves billing, the run checks it. One that fails a check
is held, with the reason, for staff to fix and release. Staff only review
the exceptions.

| Check | Holds when |
|---|---|
| Usage change | Usage for a meter changed by more than a set share from the previous period, or a late usage correction for an earlier period is over a set amount |
| Physical maximum | Usage is above what the account's servers could use in the hours they ran |
| Zero on an active server | A server is active and its usage is zero |
| Missing days | A day in the period isn't complete in the usage pipeline |
| Unpriced service | A service priced on the order form still has no amount |
| Large first invoice | A new account's first invoice is over a set amount |

Checks and their thresholds are configuration. The first two server checks
need inventory data billing doesn't have yet; see [Open
Questions](#open-questions).

### Credits

[Credits](credits/README.md) are built in billing (`CreditGrant`), but the
design has OpenMeter hold the balance and apply it to invoices. With billing
building invoices, the run applies credit itself:

- Available credit comes off the invoice as a credit line, oldest grant
  first, up to what the invoice would otherwise charge.
- **Credit comes off before tax.** Credit grants are given by us (a signup
  credit, a goodwill credit), so they lower the price, and tax is worked
  out on what's left: a $100.00 invoice with $20.00 of credit is taxed on
  $80.00. That's the usual treatment of a discount the seller pays for, and
  the order Stripe applies its own billing credits in: discounts, then
  credits, then tax.
- A grant limited to certain services applies only to their lines.
- Billing serves the balance from its grants and the credit lines on
  invoices.

### Locations and Tax

As [Pricing by Location][location-pricing] describes: every line for a
service at a location says where it is ("Colocation Rack · Dallas"), with
the note in its description and the SKU and location in metadata. A price
taxed where it's delivered is written against the Stripe Product for that
price and Location, which carries the facility's address as a performance
location. Nothing here changes that design. It only means the invoice run
writes those lines instead of OpenMeter.

### Upcoming Invoices and Previews

Staff see the account's upcoming invoice in the staff portal: the
`InvoiceDraft` itself, so what they see is what will be billed, staff lines
and holds included. Customers don't see it. Until an invoice is sent, the
cloud portal, datumctl and Patch show them their usage and spend so far, as
they do today. Staff
previewing an Offer change get a dry run of the same code with the draft
Offer, written to Stripe as a preview draft for tax, as `InvoiceRequest`
previews are today. A separate invoice staff are preparing is previewed the
same way before they send it.

### Amounts Reported After the Month

Some amounts are only known after a month ends, from a figure reported to
us, such as a revenue share. Staff enter the amount as a staff line with
the month as its service period, on an invoice they send straight away.
This needs nothing beyond staff lines, and comes after the rest.

### Dates and Times

- Every date is in UTC. Periods start at 00:00 UTC.
- Periods are stored start-inclusive and end-exclusive, at whole seconds.
  The spike found OpenMeter's subscription boundaries carry fractions of a
  second, which put lines on the wrong side of a boundary.
- Invoice lines show inclusive dates: 15 January to 14 February.
- A stub's daily rate is the period's amount divided by the days in the
  period just before billing starts: 30 days for a monthly fee starting on
  1 December, 365 for an annual fee starting on 1 December.

### User Stories

- **Staff selling colocation.** A customer takes two racks in Dallas and one
  in Chicago, with power at each. Staff add the lines with their locations
  and activation dates. Each bills on its own dates, at its own location.
- **Staff adding a service.** A cross connect is added on the 14th of an
  account invoiced on the 1st. It bills from the 14th, and nothing else on
  the account changes.
- **Staff entering a late contract.** A contract signed last quarter is
  entered today with its real activation dates. The next invoice bills every
  period since then.
- **Finance.** Most days, finance reviews only held invoices. Each line
  carries its service period, so revenue spreads by day without extra data.
- **Customer.** The billing page shows each service with its location and
  next renewal date. An invoice appears once it's sent, never while staff
  are still working on it.

## Design Details

### API Changes

| Resource | Change |
|---|---|
| Offer line (`ServicePricingRef`) | `key`: the line's identity across Offer versions, defaulting to the price and location. `startsAt` (activation), `billingStartsAt`, `endsAt`, `alignToInvoiceDate` and `parentKey` (for a child service). `location` and `note` come from [Pricing by Location][location-pricing]. `periods` stays, as another way to set `endsAt`. |
| `BillingEntitlement` | `spec.invoiceDay` (1 to 28), set by billing at first use and changeable by staff. It replaces `contract.billingDay` and `billingDayOfMonth`. `status.services`: each line's last billed period and next renewal date. `contract.term` stays: at its end, `Stop` ends the lines and moves the account to `offerAfterRef`, as today. |
| `InvoiceDraft` (new) | An invoice before it's sent, which only staff can read. Billing keeps the account's upcoming one, and staff make separate ones. `spec.date`, `spec.send` (now, or on the date) and `spec.release` (for a held draft). `spec.lines`, each with a `source` (`Service`, `Usage`, `Credit` or `Staff`), description, service key, location, period, quantity, unit amount, unit, amount, discount, `servicePricingRef`, SKU, tax code, and a staff note. Phases `Draft`, `Frozen`, `Held` and `Sent`, with the hold reasons. Account drafts are named `<account>-<date>`. |
| `Invoice` | Billing creates it from a draft when the draft is sent, with the same name and lines, without staff notes. `CarriedOver` lines are written by openmeter-provider. Customers read it as today. |
| `Charge`, `ChargeDraft` | Removed. See [One-Time Fees and Staff Lines](#one-time-fees-and-staff-lines). |
| `UsageQuery` | A priced mode: an account, a period split by Offer, and the start of the usage period for tiers. It returns one line per usage price, with metered quantity, amount before discounts and discount. |
| `InvoiceRequest` | Previews of an Offer change call the run as a dry run instead of the provider. Charge-draft previews go: a draft invoice previews itself. |
| Configuration | Hold checks and thresholds, the usage completeness wait, and which accounts billing invoices (for the rollout). |

### Billing's Controllers

An **invoice run controller** reconciles each `BillingEntitlement`:

1. Work out the next invoice date from `spec.invoiceDay`, and requeue for
   it.
2. List the account's invoices that aren't voided, and the periods they
   cover.
3. Build billing's lines for the next invoice date from the Offer, priced
   usage so far and credits. Every rule is a pure function of the services,
   the billed periods and the date.
4. Create or update the upcoming `InvoiceDraft`: replace billing's lines,
   keep staff lines.
5. On the invoice date: build it a last time with the period's complete
   usage and set it `Frozen`. A frozen invoice is never rebuilt.
6. Run the checks. Pass: create the `Invoice` from it, which the invoicing
   provider writes to Stripe, and mark the draft `Sent`. Fail: `Held`.
7. Update `status.services`, and start the next upcoming invoice.

A separate invoice staff made follows steps 6 and 7 when they send it. The
same code serves dry runs for `InvoiceRequest` previews of Offer changes.

### Usage Provider

openmeter-provider serves the priced `UsageQuery` mode. It already prices
spend this way (`PriceUsage`, `spendCalculator`). What changes is where the
prices come from: the Offer's `ServicePricing` snapshots, converted as its
Offer mapping already does, instead of OpenMeter plans. It also reports how
far the usage pipeline is complete.

It stops writing plans, subscriptions, billing profiles, charge lines and
catch-up lines, and stops reading invoices out of OpenMeter.

### Invoicing Provider

stripe-provider writes an `Invoice`'s lines to Stripe once billing hands it
over, as it writes a `StripeInvoice` today: the same Products, Product per
price and Location for tax at the location, coupons, metadata and invoice
numbers. It reports totals, tax, number, payment and the hosted invoice back
to `Invoice.status`, as today. Whether `StripeInvoice` stays as its internal
record or `Invoice` replaces it is an implementation choice for
stripe-provider.

### Validation

- An Offer line's `endsAt` is after its `billingStartsAt`, which is on or
  after `startsAt`.
- `billingStartsAt` is the 1st to the 28th unless the line is aligned to the
  invoice date.
- A child service's parent is a recurring line on the same Offer, and the
  child has the parent's location.
- Two lines on one Offer can't share a `key`. A new Offer version for the
  same account that drops a key while its service has unbilled periods is
  refused, unless the line has ended.
- `spec.invoiceDay` is 1 to 28. Only staff can change it once set.
- Only billing's controller can write lines whose source is `Service`,
  `Usage` or `Credit`, and only openmeter-provider can write `CarriedOver`
  lines, once, while it carries an account over.
- Staff can add, change and remove `Staff` lines while the draft is in
  `Draft`, and set `spec.release` on a held draft.
- A staff line has the same limits as a `Charge` today: quantity, unit
  amount precision, USD only, a service period of whole days, and a tax
  code from the allowed list.
- A frozen draft's lines can't change.

### RBAC

- `InvoiceDraft` is readable only through the billing staff roles. No
  customer role includes it, so the upcoming invoice, its staff lines,
  notes and hold reasons are never visible to customers.
- `Invoice` stays readable by the account's members. It's only created when
  a draft is sent.
- A staff line's note is for staff only, as on a `Charge` today. It lives
  on the draft's line and isn't copied to the `Invoice`.
- Adding staff lines, making a separate invoice and releasing a held draft
  are in a staff-only Invoice Admin role. Charge Admin inherits it until
  charges are removed. Changing `invoiceDay` stays with the staff who
  manage entitlements.

### Activity

Events, following the [billing activity](billing-activity.md) contract:

- an invoice built, frozen, held (staff only, with the reason), released
  and handed to Stripe;
- a staff line added, changed or removed, with who did it and the note
  (staff only);
- a service starting to bill, ending, and a period credited back;
- the invoice date set or moved.

## What Goes Away

- Copying Offers into OpenMeter plans, and entitlements into subscriptions.
- OpenMeter billing profiles and the custom invoicing app.
- Bridge plans for Offer changes mid-period.
- Contract start, backdating, catch-up, amendment, fee end and stop handling
  in openmeter-provider.
- `Charge` and `ChargeDraft`, with invoice groups, `removableUntil` and
  charge-draft previews. Staff lines on invoices replace them.
- Staff charges as OpenMeter pending lines, and holding them until a day
  before the invoice date.
- Reading invoices out of OpenMeter.
- The planned in-place amendment edits
  ([#330](https://github.com/milo-os/billing/pull/330)).
- The patched OpenMeter with a movable clock in tests.

## Rollout

1. **Services and invoice dates in the API,** with nothing reading them yet.
   Existing lines get their dates from the contract, and accounts their
   invoice day from today's rules.
2. **The run in shadow mode on staging.** It builds `InvoiceDraft`s that
   are never sent, next to OpenMeter's, and reports every difference.
3. **Staging switches**, a few accounts at a time, by configuration. For a
   switched account, openmeter-provider stops writing its OpenMeter invoices
   to Stripe and removes its subscription. Charges still waiting become
   staff lines on the account's upcoming invoice. Before the switch, the
   account's history is [carried over](#carrying-over-what-openmeter-billed).
   The staff portal adds lines to invoices instead of making charges.
4. **Two or three staging cycles** checked against invoices worked out by
   hand.
5. **Production,** carrying over any accounts already billed there, with no
   period billed twice or missed.
6. **Removal** of [what goes away](#what-goes-away), including the `Charge`
   and `ChargeDraft` APIs once no account uses them.

Credits, holds that need inventory data and child services can follow
step 5.

### Carrying Over What OpenMeter Billed

The never-twice rule subtracts what's already been billed, so billing needs
OpenMeter's invoices as lines before it bills anything for an account.
Today an `Invoice` only has its account and period, with no lines.

When an account switches, openmeter-provider copies the lines of every
invoice OpenMeter issued for it into the matching `Invoice`, as lines with
the source `CarriedOver`: what each line billed (a service and period, or a
usage price and period), its quantity and its amount. It copies every
invoice that has a service period still running or not yet started, and
every usage period still inside the 30-day late usage window. Older
invoices can't affect a run, so they're left as they are.

- `CarriedOver` lines are written once, by the provider, and never sent:
  the invoice already went out.
- Billing doesn't switch an account until the provider reports the copy is
  complete, as a condition on the `BillingEntitlement`.
- The first usage period billing invoices starts where OpenMeter's last
  invoiced usage period ended, so no usage falls between the two.
- A charge OpenMeter already put on an issued invoice is copied the same
  way. One still waiting becomes a staff line.

So the first run on a switched account finds OpenMeter's last periods
already billed, and bills only what's changed since: late usage, or
nothing.

## Testing

- **Table tests** for every rule, as plain dates, including each example in
  this document: a start on the 30th, a mid-cycle add, quarterly and annual
  fees, in advance and in arrears, a backdated service, invoicing one
  service now, an Offer change mid-period, a cancellation after the next
  period was invoiced, a repeated run, and staff lines kept while billing
  rebuilds a draft.
- **Changes mid-period**, each run twice: an increase and a decrease in
  quantity and in amount, on a period billed in advance and on one billed in
  arrears. The increase bills its difference once. The decrease refunds
  nothing on a period billed in advance.
- **Carrying over:** an account switched mid-period, with OpenMeter's last
  invoice copied in. The first run bills nothing OpenMeter already billed,
  and a late event for OpenMeter's last usage period bills only itself.
- **Child services:** overage bills once, on the master's period, and the
  same meter never appears in the account's usage lines.
- **Ending before an invoiced period starts:** the whole period comes back
  as a credit.
- **Late usage over repeated runs:** the example in [Usage](#usage), with a
  second batch of late events, run on each invoice date and run again. Each
  correction is billed once, and nothing is repriced outside the window.
- **The spike's comparison** kept as a staging check: usage priced by the
  priced `UsageQuery` against OpenMeter's invoices, until OpenMeter stops
  invoicing.
- **End to end** on a local stack with a real usage provider and a Stripe
  sandbox, without moving any clock: the run takes its date as an input.

## Alternatives

**Keep OpenMeter subscriptions and keep working around them.** Each rule
above has needed a workaround so far, and some (a renewal date per service,
invoicing one service early, any start in the past) can't be done on one
subscription. Rejected.

**One OpenMeter subscription per service.** Gives each service its own dates,
but the account still needs one invoice, tiered usage would be split across
subscriptions, and a subscription still can't start in the past. Rejected.

**A separate resource per service**
([#344](https://github.com/milo-os/billing/pull/344)). It would split what
a customer has across the Offer and a new resource. Offer lines by location
already hold it, so they carry the dates instead. Rejected.

**Stripe subscriptions.** The same one-billing-day model as OpenMeter's.
Rejected.

**Billing prices usage itself, with OpenMeter's library.** It would work, as
the spike showed, but it puts an OpenMeter dependency into billing and a
second copy of the meter-to-price mapping. The usage provider already does
both. Kept as a fallback if the priced `UsageQuery` proves awkward.

**Keep `Charge` for staff lines.** It would still work, with the run picking
up waiting charges. But most of what makes `Charge` complicated (invoice
groups, `removableUntil`, `ChargeDraft` and its previews) exists because
OpenMeter owned the invoice. With billing owning it, a line on the invoice
is the simpler record. Rejected.

**Ad hoc charges as one-time Offer lines.** One place for everything an
account pays, but pay-as-you-go accounts share the default Offer, so each
one-off charge would need an Offer of its own and a new published version.
Rejected.

**Billing writes `StripeInvoice` directly.** Simpler at first, but it ties
billing to one invoicing provider. Rejected.

## Open Questions

- **Server checks.** Where billing reads which servers an account has and
  when they ran, for the physical maximum and zero-usage checks.
- **Keys across amendments.** The staff portal must carry each line's `key`
  into a new Offer version. Contract fees today are per-account prices with
  new names on each amendment, so the key can't default to the price name
  for those.
- **What production carries over** when we switch, and on which date.

## Implementation History

- 2026-12-11: Epic [#357](https://github.com/milo-os/billing/issues/357)
  opened. Spike [#358](https://github.com/milo-os/billing/issues/358)
  matched OpenMeter's usage pricing and ran a contract account through
  three invoice dates on these rules.
- 2026-12-11: First draft of this document.
- 2026-12-11: Staff lines on invoices replace `Charge` and `ChargeDraft`.
- 2026-12-11: What a period owes, minus what's already billed for it, for
  changes mid-period and late usage.
- 2026-12-12: Lower late usage credited, credit before tax, overage over
  the master's period. Implementable.
- 2026-12-12: Carrying over OpenMeter's invoices, child overage kept out
  of account usage, and the cancellation credit as an exception.
- 2026-12-14: Drafts only staff can see. The upcoming invoice is an
  `InvoiceDraft`, and the customer's `Invoice` is created when it's sent,
  which settles staff notes, early staff lines and held invoices.

[location-pricing]: https://github.com/datum-cloud/enhancements/pull/953
