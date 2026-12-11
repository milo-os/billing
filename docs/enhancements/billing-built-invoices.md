---
status: provisional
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
  - [One-Time Fees and Staff Charges](#one-time-fees-and-staff-charges)
  - [Review Holds](#review-holds)
  - [Credits](#credits)
  - [Locations and Tax](#locations-and-tax)
  - [Upcoming Invoices and Previews](#upcoming-invoices-and-previews)
  - [Rev Share Partners](#rev-share-partners)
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
  invoice, and waiting one-time charges. It records what each invoice
  covered, so no period is billed twice or skipped.
- **Usage** is priced by the usage provider for whatever period billing asks
  for, from the Offer's prices, with OpenMeter's pricing library.
- **Checks** hold invoices that look wrong for staff, before they reach
  Stripe.
- **Stripe** issues the invoice and calculates tax, as now.

Nobody is billed in production yet, so this is the cheapest time to change.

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
  back until a day before the invoice date.
- Testing needs a patched OpenMeter whose clock can be moved.

None of these are rules we want. They come from the subscription model, and
some of the rules we do want can't be built on it at all: a renewal date per
service, invoicing one service early and skipping it next time, or a service
that started any time in the past.

### What the Spike Showed

[#358](https://github.com/milo-os/billing/issues/358) tested the two risky
parts on staging:

- **Pricing usage outside OpenMeter's invoices.** Every staging invoice with
  metered usage was priced again from the meter and the plan's prices, with
  OpenMeter's rating library. All 711 lines on 68 invoices matched to the
  cent, including tiered prices and 100% discounts.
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
- The upcoming invoice in the portals is the invoice that will be sent.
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

On each account's invoice date, billing builds one invoice:

1. **Services billed in advance:** every period that starts before the next
   invoice date and hasn't been billed.
2. **Services billed in arrears:** every period that has ended and hasn't
   been billed.
3. **Usage, in arrears:** from the last invoice date to this one, including
   [child services](#child-services).
4. **One-time fees and staff charges** waiting for the next invoice.
5. **Credits** for periods already invoiced that a cancellation gave back,
   and [credit grants](#credits).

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

**Invoicing one service now.** Staff can invoice a service, or a waiting
charge, straight away: for a credit concern or a very large order. That
builds a separate invoice for just those lines, and the next account invoice
skips them, because they're already billed.

**Never twice, never skipped.** Each invoice is named after its account and
date, and records every period it covers. A run that's repeated, interrupted
or retried finds the invoice it already made and the periods already billed.
A service period is billed on exactly one invoice that hasn't been voided.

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
  prices the previous usage periods inside that window again, and bills any
  increase as a line for the earlier period.

### Child Services

A **child service** is usage that only makes sense against a commitment:
power above a power reservation, or bandwidth above a committed port. It
belongs to a **master** service.

- It takes its master's account, location and renewal dates.
- It's billed in arrears, measured against the master's commitment for the
  master's period.
- On the invoice, its lines sit under the master's.
- Ending the master ends its children.

An example: a customer reserves 10 kW of power in Dallas, billed monthly in
advance. Anything above 10 kW in the period bills as power overage in
Dallas, on the next invoice.

### One-Time Fees and Staff Charges

One-time fees on the Offer and staff `Charge`s become plain lines that the
next run picks up. A one-time fee goes on the first invoice on or after its
activation date. Staff can still invoice one straight away.

A charge can be changed or removed any time before the run that bills it.
Nothing is held back until a day before the invoice date.

### Review Holds

Before an invoice leaves billing, the run checks it. One that fails a check
is held, with the reason, for staff to fix and release. Staff only review
the exceptions.

| Check | Holds when |
|---|---|
| Usage change | Usage for a meter changed by more than a set share from the previous period |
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

The portals, datumctl and Patch read the upcoming invoice from the same run,
as a dry run for the next invoice date, so what people see is what will be
billed. Staff previewing an Offer change get the same: the run on the next
invoice date with the draft Offer, written to Stripe as a preview draft for
tax, as `InvoiceRequest` previews are today.

### Rev Share Partners

Rev share partners are invoiced on the 1st, in arrears, for the prior
calendar month, once their revenue report arrives. A partner account has no
services. Staff enter the month's share as a charge with the month as its
service period and invoice it straight away. The line names the service,
region and month, with the agreed share in its description. Resale
exemption is a setting on the Stripe customer.

This needs little beyond what the run already does, and comes after the
rest.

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
  next renewal date, and the upcoming invoice matches the one that arrives.

## Design Details

### API Changes

| Resource | Change |
|---|---|
| Offer line (`ServicePricingRef`) | `key`: the line's identity across Offer versions, defaulting to the price and location. `startsAt` (activation), `billingStartsAt`, `endsAt`, `alignToInvoiceDate` and `parentKey` (for a child service). `location` and `note` come from [Pricing by Location][location-pricing]. `periods` stays, as another way to set `endsAt`. |
| `BillingEntitlement` | `spec.invoiceDay` (1 to 28), set by billing at first use and changeable by staff. It replaces `contract.billingDay` and `billingDayOfMonth`. `status.services`: each line's last billed period and next renewal date. `contract.term` stays: at its end, `Stop` ends the lines and moves the account to `offerAfterRef`, as today. |
| `Invoice` | Billing creates it. `spec.date`, `spec.lines` (description, service key, location, period, quantity, unit amount, amount, discount, SKU, tax code) and `spec.release`. New phases `Draft` and `Held`, before the provider's. Named `<account>-<date>`, or `<account>-<date>-<n>` for an invoice made straight away. |
| `Charge` | Picked up by the run. `status.removableUntil` becomes the run that bills it. |
| `UsageQuery` | A priced mode: an account, a period split by Offer, and the start of the usage period for tiers. It returns one line per usage price, with metered quantity, amount before discounts and discount. |
| `InvoiceRequest` | Previews call the run as a dry run instead of the provider. |
| Configuration | Hold checks and thresholds, the usage completeness wait, and which accounts billing invoices (for the rollout). |

### Billing's Controllers

An **invoice run controller** reconciles each `BillingEntitlement`:

1. Work out the current invoice date from `spec.invoiceDay`, and requeue for
   the next one.
2. List the account's invoices that aren't voided, and the periods they
   cover.
3. Build the lines due on this date from the Offer, the waiting charges and
   priced usage. Every rule is a pure function of the services, the billed
   periods and the date.
4. Create the `Invoice` if it doesn't exist. An existing one with lines is
   never rebuilt.
5. Run the checks. Pass: hand it to the invoicing provider. Fail: `Held`.
6. Update `status.services`.

The same code serves dry runs for the upcoming invoice and `InvoiceRequest`
previews.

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
- Only billing's controller can write `Invoice.spec.lines`. Staff can set
  `spec.release` on a held invoice.

### RBAC

- `Invoice` stays readable by the account's members. Hold reasons are staff
  activity, not invoice fields, so customers see `Held` as "being prepared".
- Changing `invoiceDay`, releasing a held invoice and invoicing a service
  straight away are staff permissions, in the existing billing staff roles.

### Activity

Events, following the [billing activity](billing-activity.md) contract:

- an invoice built, held (staff only, with the reason), released and handed
  to Stripe;
- a service starting to bill, ending, and a period credited back;
- the invoice date set or moved.

## What Goes Away

- Copying Offers into OpenMeter plans, and entitlements into subscriptions.
- OpenMeter billing profiles and the custom invoicing app.
- Bridge plans for Offer changes mid-period.
- Contract start, backdating, catch-up, amendment, fee end and stop handling
  in openmeter-provider.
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
2. **The run in shadow mode on staging.** It builds `Draft` invoices that
   are never sent, next to OpenMeter's, and reports every difference.
3. **Staging switches**, a few accounts at a time, by configuration. For a
   switched account, openmeter-provider stops writing its OpenMeter invoices
   to Stripe and removes its subscription. Billing marks every period
   OpenMeter already invoiced as billed.
4. **Two or three staging cycles** checked against invoices worked out by
   hand.
5. **Production,** carrying over any accounts already billed there, with no
   period billed twice or missed.
6. **Removal** of [what goes away](#what-goes-away).

Credits, holds that need inventory data, child services and rev share can
follow step 5.

## Testing

- **Table tests** for every rule, as plain dates, including each example in
  this document: a start on the 30th, a mid-cycle add, quarterly and annual
  fees, in advance and in arrears, a backdated service, invoicing one
  service now, an Offer change mid-period, a cancellation after the next
  period was invoiced, and a repeated run.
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

**Billing writes `StripeInvoice` directly.** Simpler at first, but it ties
billing to one invoicing provider. Rejected.

## Open Questions

- **Late usage that goes down.** An increase bills as a line for the earlier
  period. Does a decrease become a credit line, or wait for staff?
- **Credits and tax.** Does credit come off before tax or after?
- **Server checks.** Where billing reads which servers an account has and
  when they ran, for the physical maximum and zero-usage checks.
- **Keys across amendments.** The staff portal must carry each line's `key`
  into a new Offer version. Contract fees today are per-account prices with
  new names on each amendment, so the key can't default to the price name
  for those.
- **Child service periods.** A bandwidth commitment measured over the
  master's period or the account's invoice period, when they differ.
- **Customers seeing `Held`.** Is "being prepared" enough, or should a held
  invoice not show at all?
- **What production carries over** when we switch, and on which date.

## Implementation History

- 2026-12-11: Epic [#357](https://github.com/milo-os/billing/issues/357)
  opened. Spike [#358](https://github.com/milo-os/billing/issues/358)
  matched OpenMeter's usage pricing on 711 lines and ran a contract account
  through three invoice dates on these rules.
- 2026-12-11: First draft of this document.

[location-pricing]: https://github.com/datum-cloud/enhancements/pull/953
