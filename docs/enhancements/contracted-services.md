---
status: provisional
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Contracted Services

- [Summary](#summary)
- [What we have today](#what-we-have-today)
- [Goals](#goals)
- [Non-goals](#non-goals)
- [How it behaves](#how-it-behaves)
  - [A service and its dates](#a-service-and-its-dates)
  - [What goes on each invoice](#what-goes-on-each-invoice)
  - [Starting at the end of a month](#starting-at-the-end-of-a-month)
  - [Lining a service up with the account](#lining-a-service-up-with-the-account)
  - [Invoicing a new service now](#invoicing-a-new-service-now)
  - [Changing a service](#changing-a-service)
  - [Ending a service](#ending-a-service)
  - [What stays as it is](#what-stays-as-it-is)
- [Design](#design)
  - [The ContractedService resource](#the-contractedservice-resource)
  - [Finance's fields](#finances-fields)
  - [Each period is a Charge](#each-period-is-a-charge)
  - [The schedule](#the-schedule)
  - [Validation](#validation)
  - [What customers see](#what-customers-see)
  - [What staff see](#what-staff-see)
  - [Who writes what](#who-writes-what)
- [Moving existing contracts](#moving-existing-contracts)
- [What this replaces](#what-this-replaces)
- [Alternatives considered](#alternatives-considered)
- [Rollout](#rollout)
- [Testing](#testing)
- [Open questions](#open-questions)
- [Implementation History](#implementation-history)

This builds on [Contract Billing](contract-billing.md) and
[Charges Staff Add](staff-charges.md). It answers the service model in
finance's "Datum Billing Overview" (internal, December 2026).

## Summary

A contract's recurring fees all bill on one day: the contract's billing day.
A fee added part-way through a month is charged from the next billing date,
and the days before that are a charge staff add by hand.

Finance's model is different. Each service a customer takes has its own
start date and renews a month from it, whatever day the account is invoiced
on. Each account invoice bills every service period that renews before the
next invoice date. A service delivered on the 26th renews on the 26th, is
billed in full months, and still lands on the account's one invoice a month.

This enhancement adds a `ContractedService` resource to billing: one record
per service, with a quantity, a price, an activation date, a billing start
date and an end date. Billing works out each service's periods and puts each
one on the right invoice as a [`Charge`](staff-charges.md), which the
providers already invoice with its own service period. Recurring fees move
out of the account's OpenMeter subscription. Usage stays where it is.

## What we have today

Checked on 2026-12-10, against `main`.

| Piece | State |
|---|---|
| Recurring fees | `Recurring` pricings on the contract's Offer. openmeter-provider puts them on the account's subscription, which has one billing day. |
| A fee's renewal date | Not stored. The staff portal works out "Next renewal" from the contract's billing day and the fee's interval. |
| Adding a fee mid-term | A new Offer. The whole change applies at the next billing date, or waits up to a year behind a quarterly or annual fee billed in advance (see [Amending a Contract](contract-billing.md#amending-a-contract)). |
| Whole periods from a start date | Only for a contract billed on its start date. Other billing days prorate the first period. |
| Starting in the past | Up to 31 days, with catch-up lines the provider works out (see [Starting in the Past](contract-billing.md#starting-in-the-past)). |
| One-off charges | `Charge`: a line with its own service period, on the next invoice or invoiced now. Recurring charges are a stated non-goal of that design. |
| Service periods on Stripe lines | Every line carries one, so revenue can be spread by day. |

The planned [Amendments That Apply When Made](contract-billing.md#amendments-that-apply-when-made)
would charge an added in-arrears fee from the day it's added. It leaves
fees billed in advance starting at the next billing date, and every fee on
the contract's billing day. Finance's committed services are all billed in
advance.

## Goals

- A service has its own activation date, billing start date, renewal dates
  and end date.
- A service is billed in whole periods from its billing start date, with no
  proration unless staff ask for it.
- An account still gets one invoice a month. Each invoice carries every
  service period that renews before the next invoice date.
- Adding, changing or ending one service doesn't touch the others, and
  never waits for another fee's period.
- Finance's examples come out as finance wrote them (see
  [What goes on each invoice](#what-goes-on-each-invoice)).
- Each line reaches Stripe with its service period, as charges do today.

## Non-goals

- **Usage.** Usage pricings, metering and rating stay on the Offer and in
  OpenMeter.
- **One-time fees.** A setup fee stays a one-time contract fee or a
  `Charge`.
- **How an account's invoice day is chosen.** Services follow whatever
  invoice day the account has. Whether new accounts should take their first
  service's start date is a separate question for finance.
- **Parent and child services.** Linking an overage to the commitment it's
  measured against, and grouping its lines under the parent on the invoice,
  comes later (see [Open questions](#open-questions)).
- **Tax by facility.** A service can record its location. Tax is still
  worked out from the customer's address and the line's tax code.
- **Automatic credits.** When a period that's already invoiced has to be
  credited, staff issue a credit note in Stripe, as today.
- **Suspending or cancelling for non-payment.** See
  [What Happens When a Customer Doesn't Pay](nonpayment-suspension.md).

## How it behaves

### A service and its dates

A service is something a customer has taken at a fixed price for each
period: four dedicated servers, a rack, a cross connect. It has:

- an **activation date**, the day the customer receives it;
- a **billing start date**, the day its first whole period starts. It's the
  activation date unless staff choose otherwise;
- a **renewal day**, the day of the month of its billing start date. A
  monthly service renews on that day every month, a quarterly one every
  three months, an annual one every year;
- an **end date**, the last day it's charged for, once staff set one.

All dates are UTC days. A period is shown with both ends included: a
service that renews on the 26th has the period 26 December to 25 January.

### What goes on each invoice

On each of the account's invoice dates, the invoice carries, for every
service billed in advance, **each period that starts before the next
invoice date and isn't on an invoice yet**.

Halcyon Robotics is invoiced on the 15th. Its servers start on 15 December
2026 and a cross connect is delivered on 26 December.

| Invoice | Servers (from 15 Dec) | Cross connect (from 26 Dec) | Usage |
|---|---|---|---|
| 15 Dec 2026 | 15 Dec – 14 Jan | | |
| 15 Jan 2027 | 15 Jan – 14 Feb | 26 Dec – 25 Jan and 26 Jan – 25 Feb | 15 Dec – 14 Jan |
| 15 Feb 2027 | 15 Feb – 14 Mar | 26 Feb – 25 Mar | 15 Jan – 14 Feb |
| 15 Mar 2027 | 15 Mar – 14 Apr | 26 Mar – 25 Apr | 15 Feb – 14 Mar |

The cross connect's first two periods are both on the 15 January invoice:
the first has already started, and the second starts before the next
invoice date of 15 February. From then on it's billed one period ahead. So
a new service is never unbilled for longer than a month, and nothing needs
an invoice of its own.

A service billed in arrears works the other way round: each period goes on
the first invoice dated on or after the day the period ends.

A service that starts in the past needs no special handling. Its earlier
periods are simply periods that aren't on an invoice yet, so the next
invoice carries them.

### Starting at the end of a month

A service activated on the 29th, 30th or 31st gets a billing start date of
the 1st of the next month, so it always has a renewal day every month has.
The days before the 1st are charged as a part period at the daily rate.

A service delivered on 30 January 2027 at $3,100 a month has a billing
start date of 1 February. Its first lines are 30 – 31 January ($200.00, two
days of January's 31) and 1 – 28 February ($3,100.00). It renews on the 1st
from then on.

The daily rate is the monthly price divided by the number of days in the
calendar month the day falls in. Finance is still to confirm that (see
[Open questions](#open-questions)).

### Lining a service up with the account

Staff can give any service a billing start date later than its activation
date, up to one period later. The days between are charged as a part
period, in the same way as above. That's how a customer who wants
everything to renew together gets it: a service delivered on 26 December
to an account invoiced on the 15th takes a billing start date of
15 January, is charged for 26 December to 14 January at the daily rate,
and renews on the 15th.

This is the only proration there is. A service whose billing start date is
its activation date is never prorated.

### Invoicing a new service now

A new service goes on the account's next invoice unless staff choose to
invoice it now. Then the periods the next invoice would have carried go on
an invoice of their own straight away, and the next account invoice skips
them. That's for a large order, a credit concern, or an account's first
service, whose first invoice then goes out the day it starts.

### Changing a service

A service's price and quantity don't change once it's created. To change
either, staff end the service at its next renewal date and add a new one
from that date. The portal does both in one step. So every period is
charged at one price, and the earlier price stays on record.

A fifth server added to four isn't a change to the first service. It's a
second service with its own dates.

### Ending a service

Staff end a service by setting its end date, which has to be the last day
of one of its periods. Nothing is charged after it, and nothing is
refunded for a period that's under way.

A period that starts after the end date may already be heading for an
invoice, because an account invoice carries periods that start before the
next one.

- **Not on an invoice yet:** billing withdraws it, and it's never billed. A
  charge is held in billing until a day before its invoice date, so this
  covers most cases.
- **Already on an invoice:** the service says so, with the invoice and the
  amount, and staff credit it with a Stripe credit note. The credit note
  shows on the account's ledger.

A service delivered on 30 January 2027 and renewing on the 1st, on an
account invoiced on the 15th: the 15 April invoice carries 1 – 31 May.
Notice arrives on 20 April, so staff set the end date to 30 April. May is
already invoiced, so the service reports a credit due for May.

### What stays as it is

- Usage: priced by the Offer, rated in OpenMeter, billed in arrears on the
  same invoice.
- One-time fees and the charges staff add.
- The account's invoice day, payment terms, tax codes and Stripe invoices.
- A contract's start date, term and invoice memo. How a contract's term
  applies to services is an [open question](#open-questions).

## Design

### The ContractedService resource

`ContractedService` (`billing.miloapis.com/v1alpha1`) lives in the billing
account's namespace. Like `Charge`, it's a staff resource: it holds a staff
note.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ContractedService
metadata:
  name: cross-connect-iad1-0412
  namespace: organization-halcyon-robotics
spec:
  billingAccountRef:
    name: ba-halcyon-robotics-x7k2m
  servicePricingRef:
    name: cross-connect-v1
    namespace: milo-system
  description: Cross connect
  quantity: "1"
  unitAmount: "300.00"
  billingTiming: InAdvance
  activationDate: "2026-12-26"
  billingStartDate: "2026-12-26"
  invoice: NextInvoice
  location: IAD1
  note: Order form 0412
status:
  phase: Active
  interval: monthly
  renewalDay: 26
  lastRenewalDate: "2027-01-26"
  nextRenewalDate: "2027-02-26"
  billedThrough: "2027-02-25"
  conditions:
    - type: Ready
      status: "True"
      reason: Scheduled
```

- `servicePricingRef` names a `Recurring` `ServicePricing`. It gives the
  product, SKU, interval and the defaults for `description`, `unitAmount`,
  `pricingUnit` and `tax`. As on a charge, those are defaults staff can
  change, and the line still counts as that product. A customer's price
  needs no pricing of its own.
- `quantity`, `unitAmount`, `discountPercent` and `tax` mean what they mean
  on a `Charge`.
- `billingTiming` is `InAdvance` (the default) or `InArrears`.
- `activationDate` and `billingStartDate` are UTC days. `billingStartDate`
  defaults to the activation date, or to the 1st of the next month when the
  activation date is the 29th, 30th or 31st.
- `endDate` is the last day charged for. It's the only date that can be set
  or changed after the service is created.
- `invoice` is `NextInvoice` (the default) or `Now`, and applies to the
  periods due when the service is created.
- `location` is a site code. It's copied to the invoice line's metadata for
  reporting. It doesn't change tax.
- `status.nextRenewalDate` is the start of the next period that isn't on an
  invoice or heading for one. `status.lastRenewalDate` is the start of the
  latest one that is. `status.billedThrough` is the last day those periods
  cover.
- `status.phase` is `Pending` before the activation date, `Active`,
  `Ending` once an end date is set, and `Ended` after it.
- A `CreditDue` condition is True when a period after the end date is on an
  invoice, with the invoice and amount in its message.

### Finance's fields

| Finance's service record | Here |
|---|---|
| Service ID and description | `metadata.name`, `spec.description` |
| Master service | Not yet (see [Open questions](#open-questions)) |
| SKU | From `servicePricingRef` |
| Location | `spec.location` |
| Quantity and price | `spec.quantity`, `spec.unitAmount` |
| Billing model | Committed is a `ContractedService`. Usage is a usage pricing on the Offer. One-time is a `Charge` or a one-time contract fee. |
| Activation date | `spec.activationDate` |
| Billing start date | `spec.billingStartDate` |
| Last renewal date | `status.lastRenewalDate` |
| Next renewal date | `status.nextRenewalDate` |
| End date | `spec.endDate` |
| Prorate | A billing start date later than the activation date |
| Tax status | `spec.tax`, from the pricing. An exemption certificate marks the customer exempt in Stripe, which covers every line. |

### Each period is a Charge

Billing writes each period of a service as a `Charge`, and the providers
invoice it as they invoice any other charge. Nothing new is needed in
OpenMeter or Stripe.

A `Charge` already has what a period needs: a pricing, a description, a
quantity and unit amount, tax, a discount, a service period of whole days,
and a choice of next invoice or now. openmeter-provider already holds a
charge until a day before its invoice date, puts it on the account's
invoice beside the period's usage, reports the invoice it landed on, and
lets it be removed while it's held. The invoice writer already sends its
period to Stripe.

Two additions to `Charge`:

- `spec.contractedServiceRef` names the service a charge is a period of.
  Only billing's controller may set it.
- A charge with it set isn't staff's to remove. Billing withdraws it when
  the service ends before the period starts.

A charge for a period is named after the service and the period's first
day (`cross-connect-iad1-0412-20270126`), so the controller can't write a
period twice.

A part period is one charge whose amount is the prorated total, rounded to
the cent, with the part period's dates.

Periods due together with `invoice: Now` go out as one invoice, as an
[invoice group](staff-charges.md#when-its-invoiced) does.

### The schedule

The rules are a package in billing with no dependencies, so the controller,
the portals' previews and the tests share them. Given a service, the
account's invoice day and today's date, it returns the periods due.

At any time the account is in a billing period that ends on its next
invoice date. For each service, the controller writes a charge for every
period that isn't written yet and:

- billed in advance, starts before the invoice date after the next one;
- billed in arrears, ends on or before the next invoice date.

Each charge is a next-invoice charge, so it lands on the next invoice. On
26 December, Halcyon's next invoice date is 15 January and the one after is
15 February, so the cross connect's periods starting 26 December and
26 January are written, and both land on the 15 January invoice. Once
15 January has passed, the period starting 26 February is written for the
15 February invoice.

The account's invoice dates come from its invoice day: the contract's
billing day when it has a contract, otherwise its payment terms' invoice
day. `usagereport.CycleTerms` already works that out.

A charge that misses its invoice, because a provider was down at the cut,
goes on the following one, as charges do today. Its service period doesn't
change.

To confirm against staging before relying on it:

- that billing's invoice dates and the end of OpenMeter's billing period
  agree at the boundary, so a charge written just after an invoice date
  never lands on the invoice being cut;
- that an account with services and no usage pricings still gets its
  monthly invoice;
- how many charges one invoice carries comfortably, for an account with
  hundreds of services.

### Validation

The webhook refuses a service when:

- its pricing isn't `Recurring`, or its account isn't ready to be billed;
- the activation date is more than 31 days ago or more than a year ahead;
- the billing start date is before the activation date, a whole period or
  more after it, or on the 29th, 30th or 31st;
- the end date isn't the last day of one of its periods, or is before the
  end of its first whole period;
- anything but `endDate`, `note` and `location` changes after creation.

A service can't be deleted once any of its periods is on an invoice. It
stays as the record of what was billed.

### What customers see

`ContractedService` is staff-only, so billing publishes a summary on the
account, as it does for a contract's fees: `BillingAccount.status.services`,
with each service's description, quantity, amount, interval, timing, next
renewal date and end date. The cloud portal's contract card reads it beside
`status.contract.fees`.

Customers see each period on their invoice with its dates, as they see
charges today.

### What staff see

The staff portal gets a Services page on the billing account: one row per
service with its price, dates, next renewal and what it's been billed
through, and Add service, End service and Change price actions. Each row
opens the periods billed and the invoice each is on. This is the Services
page sketched in December, with real rows behind it.

Add service shows the periods the next invoice will carry before staff
save, from the schedule package, and tax through the existing charge
preview.

### Who writes what

| Who | What |
|---|---|
| Staff, in the portal | `ContractedService`: create, set `endDate` |
| billing webhook | Defaults and validation |
| billing controller | A `Charge` per period, the service's status, `status.services` on the account |
| openmeter-provider | The charge's pending line and its status, as today |
| stripe-provider | The Stripe invoice line with its period, as today |

## Moving existing contracts

A contract's recurring fees move to services at one of its billing dates,
one account at a time.

1. Staff publish a new Offer for the contract without its recurring fees.
   The provider applies it at the next billing date, as it applies any
   amendment today.
2. For each fee, a `ContractedService` is created with a billing start date
   of that billing date, at the fee's quantity and amount.
3. On that date OpenMeter stops charging the fees and the services' first
   periods are on the invoice in their place. A fee billed in arrears has
   its last period on the same invoice, from OpenMeter.

A contract with a quarterly or annual fee billed in advance moves at the
end of that fee's period, since an amendment waits for it.

Every moved service renews on the contract's old billing day, so nothing
changes for the customer. Services added afterwards get their own dates.

How many contracts are live in production, and whether any should stay as
they are, is to be checked before this is planned.

## What this replaces

Once every contract has moved:

- `Recurring` pricings on a contract's Offer, with their `quantity`,
  `billingTiming` and `periods`.
- In openmeter-provider: fees on the subscription, ending a fee after its
  periods, holding an amendment behind a quarterly or annual fee, and
  catch-up lines for a contract that starts in the past.
- The fee half of [Amendments That Apply When Made](contract-billing.md#amendments-that-apply-when-made).
  Usage rates changing mid-month still need it.

None of it is removed until the move is done.

## Alternatives considered

- **Keep fees on the subscription and charge a part period when one is
  added.** With the planned amendment work, a fee added mid-month would be
  charged from that day and renew on the contract's billing day. It's less
  work and keeps one model. It doesn't give a service its own renewal date,
  which finance allows only when a customer asks for it, and it keeps the
  amendment rules that exist because every fee shares one subscription.
- **A subscription per service.** Each would have its own billing day. But
  OpenMeter invoices a fee billed in advance when its period starts, so an
  account would get an invoice on every renewal day, not one a month. Not
  tested.
- **Have the provider work out the periods.** openmeter-provider would read
  services and write pending lines itself. The rules would then live in a
  provider, a second provider would have to repeat them, and they'd be
  tested only against a running OpenMeter.
- **A new line resource instead of `Charge`.** It would repeat what a
  charge already does: the hold, the pending line, the status and the
  Stripe line.
- **Stripe subscriptions.** Finance's model rules them out, and they'd move
  invoice assembly out of the platform.

## Rollout

Behind a `ContractedServices` feature gate, off by default, like
`InvoiceMemos`.

1. billing: the resource, webhook, schedule package and controller, and
   `contractedServiceRef` on `Charge`.
2. Staging: turn the gate on and run finance's examples on test accounts.
3. Staff portal: the Services page and its actions.
4. Cloud portal: services on the contract card.
5. Production: the gate, then new accounts' services, then existing
   contracts one at a time.
6. Remove what this replaces.

openmeter-provider and stripe-provider need no release for steps 1 to 5
unless staging shows otherwise.

## Testing

- Table tests for the schedule package: finance's four examples (a service
  added mid-cycle, a month-end start, a cancellation after the next period
  is invoiced, an account whose first service sets its invoice day), an
  aligned start, a start in the past, quarterly and annual services, a
  service billed in arrears, an end date, and invoice days from the 1st to
  the 28th across February and a leap year.
- Controller tests: a period is written once, a withdrawn period when a
  service ends, `CreditDue` when it can't be withdrawn, and status dates
  after each renewal.
- Webhook tests for each refusal above.
- openmeter-provider's time-travel suite: two services with different
  renewal days and a usage pricing on one account, checked for three
  invoice dates.
- Staging: the same account for one invoice date, compared with the Stripe
  invoice.

## Open questions

For finance:

- Is the daily rate the monthly price divided by the days in that calendar
  month?
- A service delivered just after an invoice date is first charged up to a
  month later, for two periods at once. Is that what customers should see?
- Should a service entered ahead of its activation date be invoiced before
  it's delivered, when its first period starts before the next invoice
  date?
- When a period that's already invoiced has to be credited, is a credit
  note raised by hand enough to start with?
- Do parent and child services need to be linked for launch, or is it
  enough that the commitment and its overage are both lines on the invoice?
- Do 12 and 24 month commitments need a date before which a service can't
  be ended?
- Is an existing service ever invoiced early, after it's been added?

For engineering:

- The name. `ContractedService` follows finance's "contracted services".
  "Service" already means a catalog service elsewhere in the platform.
- A contract's term and stop date were designed around fees on one billing
  day. Does a contract's stop end its services, and on which date, when
  their periods don't end on it?
- Whether charges are the right carrier for periods at the volume a large
  account would have.

## Implementation History

- 2026-12-10: First draft.
