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
  - [Switching an Account](#switching-an-account)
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
  to it, or to an invoice they send now. They replace `Charge` and
  `ChargeDraft`, which are gone.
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
  back until a day before the invoice date. Billing kept its own `Charge`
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

**Changing the Offer.** Every account is on an Offer. A custom one is the same
thing as the default, with other services or prices: its services have their
own dates and the account has its invoice day, so it needs no contract
around it. Staff move an account onto another Offer straight away by
changing `offerRef`, or from a date with `nextOffer`:

- Usage has no start date of its own, so the date is when usage starts being
  priced on the new Offer. Its services start then too, unless they have
  dates of their own.
- Billing sets `offerRef` to it on the date and clears `nextOffer`, so
  `offerRef` is always the Offer the account is billed on now. Until then it
  can be changed or removed.
- The upcoming invoice shows the change as soon as it's set: services the
  next Offer drops aren't charged in advance for after the date.
- The date can be up to a year ahead, or back to the start of the billing
  period, since usage before that has been invoiced.
- If the Offer can't be used when it's due, say because it's been retired,
  the account stays on the one it has, and the entitlement says why.

**Proration** is off by default: services bill whole periods. Two cases
charge a stub at the daily rate:

- **A start on the 29th to 31st.** A service activated on 30 January starts
  billing on 1 February. Its first invoice bills 30 to 31 January at the
  daily rate, plus February. It renews on the 1st after that.
- **Lining a service up with the account.** When staff choose it, the
  service is charged a stub up to the account's invoice date and renews with
  the account from then on.

**Adding to an account.** More of something is a new service with its own
start date, not a change to an existing one. A customer with two racks who
takes a third on the 10th gets a third rack service starting on the 10th,
billed and renewed on its own dates. Nothing is prorated, and the first two
racks are untouched. Taking something away is ending a service, below.

**Changing a service.** A change to a service's quantity or amount takes
effect from its next renewal, never part way through a period, by
publishing a new Offer version that keeps the line's key: from the first
period that starts on or after both the day the change is for and the day
it's made. When that period was already invoiced in advance, because it
renews before the next invoice date, the next invoice bills or credits the
difference for the whole period, increases and decreases alike. A period
that has started keeps its terms, so there are no partial refunds and no
catch-up charges. Moving a service to another location isn't a change: it
ends the line and starts a new one.

How often a service is charged, and whether in advance or in arrears, change
the same way: from its next renewal. A new interval's periods are counted
from there. The period it's in, and what that cost, stay as they were, so one
paid for the year renews monthly once the year is up. For a monthly service
on an account invoiced on the 1st, changed on 10 June:

| Change | 1 June | 1 July | 1 August |
|---|---|---|---|
| To annual, in advance | June | July to next June | |
| In arrears to in advance | May | June and July | August |
| In advance to in arrears | June | | July |

A renewal already invoiced under the old interval is given back on the next
invoice, which bills the new period in its place.

**How long it runs.** A service's end, or the number of periods it's charged
for, is the latest Offer's. The number is always counted from when the
service first started billing, at its latest interval. Making it less than
the service has had already ends it from the change, and what it's had stays
billed. A service that reached its end stays ended on the Offers that carry
it over. Given a later end, it starts again from the change, and the time it
was off isn't billed.

**Ending a service.** Notice before the next renewal date ends the service at
the end of its paid period, with no partial refund. Usage up to the end
bills on the next invoice. When the period after the end has already been
invoiced (because it renews before the next invoice date), the next invoice
credits it. Put back before its paid period is over, it carries on as if it
had never ended. Put back later, it's a new service from then.

A contract set to stop ends its services on a date known ahead, so nothing
after the stop is invoiced in the first place. If the account can't move onto
the Offer the contract stops to, it stays on the contract's prices until it
does.

### The Invoice Date

Each account has one invoice date. It's the first day the account uses
anything, committed or usage, with the 29th to 31st moved to the 1st.

- An account whose first service starts on 15 December is invoiced every
  15th. One starting on the 1st is on a calendar month.
- A usage-only account follows the same rule. Usage starting on 15 December
  is invoiced on 15 January, for 15 December to 14 January.
- The invoice date doesn't change when the first service ends.
- Staff can move it as an exception. The next invoice goes out the first
  time the new day comes round, so nothing is billed late:

  | Invoiced on 1 January, then | Next invoices |
  |---|---|
  | moved to the 15th on 5 January | 15 January, for usage from 1 to 14 January, then 15 February |
  | moved to the 15th on 20 January, after it's gone by | 1 February as planned, then 15 February |

  The upcoming invoice moves to its new date with the lines staff have put
  on it. Services keep their own renewal dates, including ones lined up with
  the old invoice date: those renew on the day they were made under. Usage
  is priced for each period as it is, so a short one gets a whole month's
  free allowance and starts again at the first tier.
- An account moved before billing's first invoice for it still gets that
  one on its [switch date](#switching-an-account).

This replaces a contract's `billingDay`, and the 1st for every account
without a contract.

**A new account is billing's from the start.** Where openmeter-provider
leaves new accounts to billing (`openMeter.newAccounts: Billing`), it never
subscribes them in OpenMeter, and reports them `NeverSubscribed`. That's only
said of an account OpenMeter has never had a subscription for. One whose
subscription ended, as when a contract stops, was invoiced by OpenMeter, so
it goes through the [switch](#switching-an-account) like any other. Billing
then works out the first day the account used anything, and records it on the
entitlement with the invoice day and the first invoice date:

| First use | Invoice day | First invoice |
|---|---|---|
| A contract from 15 December | 15th | 15 December, for what's charged in advance |
| A contract from 30 December | 1st | 1 January, for 30 and 31 December and January |
| A contract from 10 September, entered on 16 December | 10th | straight away, dated 10 December, for everything since September |
| Usage from 20 December | 20th | 20 January, for usage since 20 December |

- Until it has used something, an account has no invoice day and no upcoming
  invoice. Billing looks every hour.
- A contract starting later has its upcoming invoice before it starts, for
  staff to look at. On an account already on another Offer it waits for the
  contract to start, since usage before then would set the day.
- A contract set to bill on the account's invoice day or a day of its own
  (`billingDay`) bills on that day, with the days before it charged in part.
- Nothing was OpenMeter's, so there's no [switch](#switching-an-account), and
  its Offer and contract can change at any time.

An invoice that bills no usage, as a first one often does, is for the month
from its date. Every other is for the period since the one before it.

Customers can't read the entitlement, so the day, the start of the current
billing period and the next invoice date are on the account, in
`status.invoiceSchedule`. The portals, `datumctl` and the assistant take
billing periods from it. Until billing builds an account's invoices it's
unset, and they follow the contract and payment terms as before.

### The Invoice Run

Every account has an **upcoming invoice**: an `InvoiceDraft` for its next
invoice date, which only staff can see. Customers see an invoice once it's
sent. Billing keeps it up to date as services, usage and the Offer
change, and staff add lines to it. On the invoice date, billing builds it a
last time, freezes it and sends it on: billing creates the customer's
`Invoice` from it, and the invoicing provider writes that to Stripe. A
draft with nothing on it is skipped: no invoice goes out. The next
upcoming invoice starts straight away.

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
6. **Credits** for periods already invoiced that a cancellation gave back.
   [Credit grants](#credits) aren't lines: they're applied to the total,
   tax included, like a payment.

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

**Invoicing now.** Staff can invoice a service, or some lines of their own,
straight away: for a credit concern or a very large order. That makes a
[separate invoice](#one-time-fees-and-staff-lines) for just those. Staff
name the services on it (`spec.services`), and billing writes their lines:

- **What it bills:** every period of the service the account's next invoice
  would bill for the first time. When that's none, because they're billed
  already or not due yet, its next period that hasn't been billed. An annual
  order can be invoiced months before it starts. The days before a service's
  first whole period go with that period.
- **In arrears too:** a fee billed in arrears can be invoiced before its
  period ends, since its amount is known.
- **Not usage, or corrections** to periods already billed. Those stay on the
  account's own invoice.
- **The next invoice skips it.** Until it's sent, the period is on both the
  separate invoice and the upcoming one. Once it's sent, it's already billed.
  One run builds both, so whichever goes first has the period and the other
  moves on.
- **What's sent is what staff saw.** Billing keeps the lines up to date, so
  sending names the generation of the draft they looked at
  (`spec.sendGeneration`), and is refused if it's changed. If what's owed
  changes at the moment it's sent, or OpenMeter may still invoice the
  account, billing makes it `Manual` again and says why.

| Monthly rack on an account invoiced on the 1st | Lines |
|---|---|
| 1 January, account invoice | January |
| 20 January, staff invoice the rack now | February |
| 1 February, account invoice | none for the rack |
| 1 March, account invoice | March |

**Never twice, never skipped.** Every line billing writes names what it bills
for: a service and one of its periods, or a usage price and a usage period.
A period can be billed on one invoice and looked at again by the next run,
when staff invoiced it straight away, when a service ended after it was
billed, or when a run is repeated. So the rule is about amounts, not
invoices:

> For each service period and each usage period, a run bills what's owed
> for it, minus everything already billed for it on invoices that aren't
> voided, earlier corrections included.

What's owed for a service period is its amount at the terms in force when
it starts (see [Changing a service](#services)). A period that hadn't
started when its service [ended](#services) owes nothing, so everything
billed for it comes back as a credit.
What's owed for a usage period is its usage priced in full. A difference of
zero bills nothing, so a repeated run bills nothing new.

**Voided invoices.** An invoice that's voided billed nothing, so what was on
it is owed again and goes on the account's next invoice: its service
periods, and its usage, priced again however long ago it was. Nobody has to
do anything.

- **To let the customer off, don't void it.** Write it off as uncollectible,
  or give a credit or a credit note. A written-off invoice was owed, so its
  periods stay billed.
- **One that was part paid stays billed.** Billing its periods again would
  charge for them twice.
- **Staff lines don't come back.** Staff add them again if they're still
  wanted.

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
- **Late usage goes on the next invoice.** Usage is billed in arrears on
  the invoice for its period. If some of it arrives after that invoice, say
  the usage pipeline stalls on the 14th, the account is invoiced on the
  15th, and the pipeline catches up on the 16th, it goes on the next
  invoice, as a line for the period it was used in. The pipeline accepts
  events up to 30 days late, so each run prices every earlier usage period
  still open to them again, until the first run after its 30 days are up,
  and bills only the usage not billed yet. An example:

  | Run | December usage priced | Already billed for December | Line |
  |---|---|---|---|
  | 1 Jan | $100.00 | $0.00 | $100.00 for December |
  | 1 Feb | $112.00 (late events) | $100.00 | $12.00 for December |
  | 1 Feb, run again | $112.00 | $112.00 | none |
  | 1 Mar | not priced: December's 30 days are up | | |

- **No automatic credits.** Late events only add usage. If usage ever has
  to be lowered, because of a system issue, staff apply a service credit as
  a manual adjustment.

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

How it's measured:

- The child is priced in its master's unit, and the master's quantity is
  what's included. The child's meter reports the master's unit for the
  whole period, such as peak kW, so 12 kW at peak on a 10 kW reservation
  bills 2 kW. Billing measures each master period with one query, so the
  meter's aggregation covers the whole period.
- The child's pricing has one flat rate for all its usage. Billing works
  out the overage and its amount itself, with the child line's discount.
- A master period is measured once it has ended, if it started on or after
  the day billing's usage starts, and only when the child was on the
  account for all of it: every Offer in effect during the period has it.
  A child added part way through a period is measured from the next one,
  and one dropped part way through bills nothing for that period. Offers
  count from the day the account moved onto them, as services do. Moved
  during the period's first day from an Offer without the child, it's
  measured from the moment it moved: usage before that was priced on the
  Offer before. From an Offer with the child, it's measured over the whole
  period. Its rate is the
  one on the Offer in effect when the period starts. Usage that
  arrives late tops it up on a later invoice, for 30 days after the period
  ends, like any late usage.
- The overage line's `parentKey` is the master's key. It follows the
  master's lines on the invoice, and is at the master's location.
- Overage that rises on the master period before, by the usage change
  limits, holds the invoice as `UsageChange`, like a change in usage. A
  fall doesn't, since overage is often nothing. Late overage counts towards
  the late usage limit.
- The child's meter is left out of the account's usage lines on the
  Offers that have it as a child, so its usage is never billed both ways.
  An Offer that has the same key as a plain usage line bills it as usage.
- An Offer whose child has more than one rate, a tiered or matched rate,
  or a unit that isn't its master's isn't published. A child published
  before that check bills as plain usage, as it did before.
- A master period isn't measured when the child's usage over any of it was
  already billed as plain usage, when the child's meter changes during it,
  or when another line bills that meter as plain usage during it. Its usage
  is billed once, the way it already was.
- A master period the child was on for but billing couldn't measure, for
  any of these reasons, holds the first invoice after it ends
  (`ChildNotMeasured`), naming the child and the period. Billing bills no
  overage for it, so staff add a line for any that's owed and release the
  invoice. Later invoices aren't held for it again.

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
quantity, service period, tax code, discount and a note. Staff can change
or remove a line any time before its invoice is frozen, or while it's held.
Nothing is held back until a day before the invoice date.

Billing fills a line in, works out its amount and discount and records who
added it when it's added or changed. After that it's left alone: a price
that changes in the price list later doesn't change a line already on a
draft. A line never takes money off an invoice. Giving money back is a
[credit](#credits).

A separate invoice is an `InvoiceDraft` with `spec.send: Manual` while staff
prepare it. Changing that to `Now` sends it, and from then on it can't be
changed or taken back. It can also be made with `Now` and sent straight
away. It doesn't move the account's invoice date. Its period runs from the
first to the last day its lines are for. Staff can discard it until they
send it.

A separate invoice for an account on payment terms can have its own due
date, `spec.daysUntilDue`, which the `Invoice` carries to the invoicing
provider.

That replaces `Charge` and `ChargeDraft`:

| Before | Now |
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

Until staff release it, billing keeps a held invoice up to date, and staff
can change their lines on it. Usage put right at the source is put right on
the invoice and the reasons are worked out again. It still waits for staff
when nothing is wrong with it any more, since they may be part way through
it. One held only because usage wasn't in goes out by itself once it is and
the invoice passes the checks.

- **A release is of what staff saw.** It names the generation of the draft
  they looked at (`spec.releaseGeneration`) and is refused if the draft has
  changed since.
- **Usage isn't billed twice.** Usage that arrives for a held invoice's
  periods goes on that invoice, and only on a later one once it's been
  released. While a held invoice can't be brought up to date, the invoices
  after it don't go out.

| Check | Holds when |
|---|---|
| Usage change | Usage for a meter went up or down by more than 30% from the previous period, by the day, and that changes its cost by $100 or more |
| Late usage | Usage for periods already invoiced comes to more than $100 |
| Large first invoice | A new account's first invoice, or an account's first usage, is over $5,000. There's nothing before to compare it with |
| Missing days | A day in the period isn't complete in the usage pipeline |
| Too many lines | It has more than 250 lines, more than a Stripe invoice takes |
| Physical maximum | Usage is above what the account's servers could use in the hours they ran |
| Zero on an active server | A server is active and its usage is zero |

Support gets one email for each held invoice, with the account, the amount,
why it's held and a link to it in the staff portal. It can be turned off
(`invoiceHeldEmails`).

The limits are configuration (`invoiceChecks`), and each of the first three
can be turned off. Amounts are after discounts and before tax. Separate
invoices staff make aren't checked: someone has just looked at them. A
service can't be on an Offer without an amount, so there's no check for one.

The two server checks need inventory data billing doesn't have yet; see
[Open Questions](#open-questions).

### Credits

[Credits](credits/README.md) pay for the invoices billing builds:

- **Credit is applied after tax, like any payment.** Account credit, a card
  payment, a cheque received or an overpayment are all applied to an
  invoice and its lines, and tax is just another line. Credit applies to
  each line as far as it can, in order: an invoice with $125.00 to pay and
  $100.00 of credit has $100.00 applied and $25.00 left outstanding.
- The credit expiring first is used first, up to what the invoice leaves to
  pay.
- A grant limited to certain services applies only to their lines.
- Billing names the credits an invoice may use when it sends it. The
  provider, which has the tax, works out how much with billing's rule, and
  each invoice's record of what it used is the ledger.

### Locations and Tax

A fee's price lists the Milo `Location`s it's sold at (`spec.locations`), at
one amount for all of them. Billing accepts a Location declared on the
platform control plane whose class it sells from
(`sellFromLocationClasses`), so never a customer's own. A customer's own
price is sold where its list price is. Each entry is an object, so a place
can have its own amount when a price needs one.

A price can be sold at more places without a new one: Locations can be added
to a price that lists some, at the same amount. They're the only part of a
price that can change, and they can't be removed, as an Offer may have the
fee there. Offers that are already published don't change. When a list price
gets another Location, a customer's own price based on it can too, but
doesn't have to. For a price taxed at its facility, the provider needs the
new facility's address before it can invoice a line there.

An Offer line names its `location`, so one price can be on an Offer once for
each place, with its own quantity, discount and dates. It has to when the
price lists where it's sold. The line's key is the price's name and the
location unless it's given one, so each place is its own service: changing
or ending one leaves the others. The account's contract, prices and
discounts list a fee once for each place.

Every line for a service at a location says where it is, by its city
("Colocation Rack · Dallas"), and carries the Location (`location`) with its
SKU for the provider's metadata and reports. A Location without a city goes
by its name. A line never says which facility. A [staff
line](#one-time-fees-and-staff-lines) for a catalog item sold at certain
places has to say which of them it's at.

A price says whose address it's taxed at (`spec.tax.location`):

| `tax.location` | Taxed at | For |
|---|---|---|
| `Customer`, the default | the customer's address | what's used from anywhere, such as compute |
| `Facility` | the facility behind the line's Location | what's delivered at a place, such as rack space, power and installs |

A price taxed at the facility has to list where it's sold, so every line for
it has a Location. A customer's own price is taxed where its list price is.
Usage can't be taxed there until its meter says where it was. The facility's
address is the invoicing provider's: billing only names the Location.

As [Pricing by Location][location-pricing] describes, the provider writes
such a line against the Stripe Product for that price and Location, which
carries the facility's address as a performance location. It refuses one it
has no address for, rather than tax it somewhere else.

### Upcoming Invoices and Previews

Staff see the account's upcoming invoice in the staff portal: the
`InvoiceDraft` itself, so what they see is what will be billed, staff lines
and holds included. Customers don't see it. Until an invoice is sent, the
cloud portal, datumctl and Patch show them their usage and spend so far, as
they do today. Staff
previewing an Offer change get a dry run of the same code with the draft
Offer: an `InvoiceRequest` with `spec.offerChange`, naming the Offer and the
day it would apply from. Billing writes the invoice's lines to the request,
staff lines and usage so far included, and changes nothing else. The
invoicing provider works out the tax on them, as for a separate invoice, and
completes the request. Without `offerChange`, it's the upcoming invoice as it
stands. Usage so far is shown at the prices it has now.

A separate invoice previews itself while staff prepare it. The invoicing
provider works out its tax, total and amount due, as Stripe would charge
them, and writes them to the draft's `status.preview`, with the generation
it previewed. It does that again whenever the draft changes. Nothing is
created in Stripe.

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
| `BillingEntitlement` | `spec.nextOffer`: the Offer the account moves onto, and when. `spec.invoiceDay` (1 to 28), set by billing at first use and changeable by staff. It replaces `contract.billingDay` and `billingDayOfMonth`. `status.services`: when each recurring service started, its last billed period, its next renewal date and, once it has an end, when the last period it's billed for ends. `status.offers`: every Offer the account has been on, from when it applied and when it was made, which gives each service its terms over time. `status.invoiceDays`: every invoice day it's had, and since when. `status.invoiceSchedule`: its day, current period and next invoice date, copied to the `BillingAccount`. `BillingAccount` `status.services` lists what the account has for customers: each fee on its Offer, with its location's city, price, quantity and the dates above, and any taken off the Offer until the last period it's billed for ends. `contract.term` stays: at its end, `Stop` ends the lines and moves the account to `offerAfterRef`, as today. |
| `InvoiceDraft` (new) | An invoice before it's sent, which only staff can read. Billing keeps the account's upcoming one, and staff make separate ones. `spec.date`, `spec.send` (`OnDate` for the upcoming one; `Manual`, then `Now`, for a separate one), `spec.services` (the services a separate one bills) with `spec.sendGeneration`, and `spec.release` (for a held draft). `spec.lines`, each with a `source` (`Service`, `Usage`, `Credit` or `Staff`), description, service key, location, period, quantity, unit amount, unit, amount, discount, `servicePricing`, SKU, tax code, and on a staff line its discount percentage, a note and who added it. Phases `Draft`, `Frozen`, `Held`, `Sent` and `Skipped` (frozen with no lines, so nothing was sent), with the hold reasons. `status.preview`: a separate invoice's tax and total, from the invoicing provider. Account drafts are named `<account>-<date>`. |
| `Invoice` | `spec.lines`. Billing creates it from a draft when the draft is sent, with the same name and lines, without staff notes or who added them, and its lines never change. Its period is from the invoice before it up to the draft's date, the usage it bills, or the month from its date when it bills none, or the days its lines are for on a separate invoice. Customers read it as today. |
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
   provider writes to Stripe, and mark the draft `Sent`. Fail: `Held`, and
   sent once staff release it. A draft with no lines is `Skipped`.
7. Update `status.services`, and start the next upcoming invoice.

It builds the service lines of the account's separate invoices in the same
pass, before step 3, and freezes the ones staff have sent.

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

An `Invoice`'s lines differ from the lines OpenMeter's invoices give
stripe-provider today, so the writer has to take:

- negative lines: a credit for a period already billed is a line with a
  negative amount;
- a discount as an amount, not a percentage: usage discounts come from
  pricing, already worked out;
- lines with no price, such as most staff lines, under the custom charge
  price.

A Stripe invoice takes at most 250 lines, so a draft with more is held (see
[Review Holds](#review-holds)) and an `Invoice` has at most 250.

Once it writes an `Invoice` to Stripe, nothing else may project that Stripe
invoice into Milo as an invoice made in Stripe, or the customer would see
it twice.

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
  `Usage` or `Credit`.
- Staff can add, change and remove `Staff` lines while the draft is in
  `Draft`, and set `spec.release` on a held draft.
- Only billing makes an account's upcoming invoice. Staff make separate
  ones, for an account in USD whose invoices are written to Stripe, under a
  name no upcoming invoice or `Invoice` has, with at most 250 lines.
- A separate invoice's services are recurring or one-time fees on an Offer
  the account is or has been on, for an account whose invoices billing
  builds. They can't change once it's sent, and one with nothing left to
  invoice has to come off first.
- A staff line has limits on what staff type: quantity, unit
  amount precision, USD only, a service period of whole days, and a tax
  code from the allowed list.
- Only billing changes a draft's date: the upcoming one's, while it's still
  building it, when the invoice day moves.
- A frozen draft's lines can't change, and it can't be deleted while its
  account exists: later invoices are worked out from what it billed.

### RBAC

- `InvoiceDraft` is readable only through the billing staff roles. No
  customer role includes it, so the upcoming invoice, its staff lines,
  notes and hold reasons are never visible to customers.
- `Invoice` stays readable by the account's members. It's only created when
  a draft is sent.
- A staff line's note is for staff only. It lives
  on the draft's line and isn't copied to the `Invoice`.
- Adding staff lines, making a separate invoice and releasing a held draft
  are in a staff-only Invoice Admin role. Changing `invoiceDay` stays with the staff who
  manage entitlements.

### Activity

Events, following the [billing activity](billing-activity.md) contract:

- an invoice built, frozen, held (staff only, with the reason), released
  and handed to Stripe;
- a staff line added, changed or removed, with who did it (staff only);
- a service starting to bill, ending, and a period credited back;
- the invoice date set or moved.

Once an invoice is sent, stripe-provider records what happens to it on the
customer's timeline: issued, paid, declined, past due, voided and the rest of
the `Invoice` events, as openmeter-provider does for its own.

Staff line events are on the `BillingAccount` and carry no organization
scope, so only staff see them. An audit rule would put them
on the customer's timeline before the invoice is sent. The webhook notes each
change on the draft, since only it sees who made it and what was there
before, and billing's controller records it and takes the note off. The
line's own note isn't included.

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
2. **The run, and sending what it builds,** behind `invoiceRun` in billing's
   configuration, off by default.
3. **Staging switches**, by configuration. For a switched account,
   openmeter-provider ends its subscription on the account's [switch
   date](#switching-an-account), and billing takes over from it. The staff
   portal adds lines to its invoices.
4. **Two or three staging cycles** checked against invoices worked out by
   hand.
5. **Production** switches the same way, each account from its switch
   date.
6. **Removal** of [what goes away](#what-goes-away). `Charge` and
   `ChargeDraft` go first, since nothing uses them. openmeter-provider has
   to let go of every charge before their CRDs are deleted: its finalizer is
   on each one, and would keep the CRD, and any organization with a charge,
   from ever going.

Credits, holds that need inventory data and child services can follow
step 5.

### Switching an Account

The never-twice rule subtracts what's already been billed. Rather than copy
OpenMeter's past invoices in as lines, billing takes over from a **switch
date**, recorded on the `BillingEntitlement`. On the billing day itself,
OpenMeter may already have invoiced, so it's a later billing day.

openmeter-provider ends the account's OpenMeter subscription on the switch
date, and leaves it as it is until then. Ending a subscription always
leaves OpenMeter one last invoice, for what was used up to the end, and
nothing OpenMeter billed in advance is credited. So the account is split at
the switch date: **before it is OpenMeter's, from it is billing's.**

- The account's invoice day is the day OpenMeter bills it on: its
  contract's billing day once the contract has started, or its invoice day.
  So billing's periods start where OpenMeter's end. An account whose
  invoice day differs, whose billing day is the 29th to the 31st, or whose
  contract hasn't started yet, isn't switched until that's fixed; the
  entitlement's `InvoiceRun` condition says why.
- The switch date is the first billing day after today on which a new
  period starts for every service, so no period runs across it: a
  quarterly fee waits for its next quarter. The account switches on the
  billing day before it, so it's locked for a month at most. An account
  with a service that never renews on its billing day (one on its own
  anniversary, say) isn't switched.
- The account switches only once openmeter-provider reports its
  subscription in step with its current Offer, and not while its contract
  stops before the switch date.
- A recurring fee OpenMeter was billing, with no dates on its Offer line,
  keeps the periods OpenMeter counted for it. On a contract that bills on
  the day it starts, they count from that day. On one billed on its
  account's invoice day or a day of its own, they count from January 2025:
  a monthly fee renews on the billing day, a quarterly one on that day in
  January, April, July and October, and an annual one in January. The date
  they count from is recorded with the switch date, so a later contract or
  change of invoice day doesn't move them. A line with its own dates, or
  made on or after the switch date, counts from its own start.
- Between switching and the switch date, its Offer and contract can't
  change, so OpenMeter's subscription bills exactly what billing expects.
- A service period that starts before the switch date was billed by
  OpenMeter: in advance, or in arrears on its last invoice. Billing doesn't
  bill it again. One that starts on the switch date or after is billing's,
  and so is all of a service made on or after it, such as one on a
  contract backdated to before the switch date.
- Usage is billing's from the switch date. OpenMeter's last invoice bills
  the usage before it.
- No draft is frozen until openmeter-provider reports that the
  subscription ends on the switch date, or has. If it hasn't by the usage
  wait, the draft is held (`OpenMeterNotStopped`), since OpenMeter would
  bill the same months.
- If the subscription ran past the switch date anyway (its cancel was
  missed while openmeter-provider was down, say), openmeter-provider
  cancels it at the end of its current period and keeps reporting the
  switch missed. Billing's drafts stay held until staff credit what
  OpenMeter billed after the switch date and annotate the entitlement
  `openmeter.miloapis.com/invoice-run-overlap-credited`. Staff release
  drafts already held with `spec.release`.

On the switch date the customer gets two invoices, once: OpenMeter's last,
for the month before in arrears, and billing's first, for what's billed in
advance from the switch date. Usage from the switch date is on billing's
second invoice.

## Testing

- **Table tests** for every rule, as plain dates, including each example in
  this document: a start on the 30th, a mid-cycle add, quarterly and annual
  fees, in advance and in arrears, a backdated service, invoicing one
  service now, an Offer change mid-period, a cancellation after the next
  period was invoiced, a repeated run, and staff lines kept while billing
  rebuilds a draft.
- **Changes:** a third rack added mid-period as its own service, billed on
  its own dates; a change of quantity or amount taking effect from the next
  renewal, in advance and in arrears; each run twice.
- **Switching:** an account switched mid-period. The first invoice bills
  no period that starts before the switch date and no usage. A quarterly
  fee moves the switch date to its next quarter.
- **Child services:** overage bills once, on the master's period, and the
  same meter never appears in the account's usage lines.
- **Ending before an invoiced period starts:** the whole period comes back
  as a credit.
- **Late usage over repeated runs:** the example in [Usage](#usage), with a
  second batch of late events, run on each invoice date and run again. Late
  usage is billed once, never credited, and nothing is priced after its 30
  days are up.
- **Voided invoices:** their periods and usage are billed again once, however
  old, and not when one was written off or part paid.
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
- **A durable record of each account's Offers over time.** Today it's `status.offers` on the `BillingEntitlement`, which isn't kept when an
  object is restored or recreated. Before any account switches, it needs a
  record that survives that, or earlier terms could bill periods already
  billed differently. Accounts that existed before it start their history at
  their current Offer, from their creation, so one that changed Offer
  before then shows its current terms back to the start. Only periods from
  its switch date are billed, which limits it to accounts that change Offer
  around their switch.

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
- 2026-12-14: Finance's answers. More of something is a new service, and a
  change applies from the next renewal, with no proration. Late usage goes
  on the next invoice, and lowering usage is a manual credit. Credit is
  applied after tax, like a payment.
- 2026-12-14: No shadow mode: staging switches straight to invoices billing
  builds, from a switch date per account, on OpenMeter's billing day,
  instead of carrying OpenMeter's invoices over.
- 2026-12-15: Sending a draft. A frozen draft, or a held one staff release,
  becomes the customer's `Invoice`, with `spec.lines`. A draft with no
  lines is `Skipped`.
- 2026-12-15: Staff lines are filled in and worked out by billing, and
  separate invoices are prepared as `Manual` and sent as `Now`.
- 2026-12-15: `Charge` and `ChargeDraft` removed.
- 2026-12-15: A Stripe invoice takes 250 lines: a draft with more is held.
- 2026-12-15: Split at the switch date. OpenMeter's subscription ends on
  it and its last invoice bills what came before; billing bills from it.
  The switch date is a billing day no period runs across, and the Offer
  can't change between switching and then.
- 2026-12-15: A fee OpenMeter was billing keeps OpenMeter's periods, so a
  contract billed on a day other than its start can switch.
- 2026-12-16: Invoicing a service now: staff name services on a separate
  invoice, and billing writes their lines.
- 2026-12-17: What a voided invoice billed is billed again on the next one.
- 2026-12-17: A service's interval, timing and length can change on a later
  Offer, from its next renewal.
- 2026-12-17: An account can move onto another Offer from a date, without a
  contract. The contract, its term and its stop go next.
- 2026-12-17: Invoice lines say which Location they're at, and a price can be
  taxed at its facility.

[location-pricing]: https://github.com/datum-cloud/enhancements/pull/953
