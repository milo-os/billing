---
status: implemented
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Contract Billing

> The contract was removed in #424: a customer's own Offer replaces it, with
> each service on it carrying its own dates.

- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Contract Start Date](#contract-start-date)
  - [Moving an Account onto a Contract](#moving-an-account-onto-a-contract)
  - [Amending a Contract](#amending-a-contract)
  - [Contract Fees](#contract-fees)
  - [Contract Usage Pricing](#contract-usage-pricing)
  - [Invoice Requests](#invoice-requests)
  - [Setting Up a Contract](#setting-up-a-contract)
  - [What Customers See](#what-customers-see)
- [Design Details](#design-details)
  - [Validation](#validation)
  - [Provider Requirements](#provider-requirements)
  - [RBAC](#rbac)
  - [Activity](#activity)
- [Next Steps](#next-steps)
  - [Amendments That Apply When Made](#amendments-that-apply-when-made)
  - [End of Term](#end-of-term)
  - [Contract Rates for Customers](#contract-rates-for-customers)
  - [Minimum Spend Commitments](#minimum-spend-commitments)
- [Alternatives](#alternatives)
- [Implementation History](#implementation-history)

Tracked in [#137](https://github.com/milo-os/billing/issues/137), part of
[#134](https://github.com/milo-os/billing/issues/134).

## Summary

Bare metal customers sign contracts: a one-time setup fee, then a fixed monthly
charge over a term such as 36 months, usually paid by invoice. Staff already
build these as a customer's own `Offer` (a `OneTime` and a `Recurring`
`ServicePricing`), assign it with a `BillingEntitlement`, and grant invoice
terms with a `BillingArrangement`.

Two things are missing, and this enhancement adds them:

- **A contract start date.** `BillingEntitlement.spec.contract.startsAt` says
  when the contract starts. The Offer's charges start then and bill on that day
  of each month, instead of from the day the entitlement was created and on the
  1st.
- **A preview of the first invoice.** An `InvoiceRequest` with mode `Preview`
  asks the invoicing provider what the account will be invoiced next. Before a
  contract starts, that's its first invoice: the setup fee, and the first
  month of any fee billed in advance, worked out without creating anything, so
  staff can check them before anything reaches the customer. The first invoice
  itself is sent automatically when the contract starts.

A contract's charges also need to fit what was negotiated, and this enhancement
covers that too:

- **Fees without a service.** A `OneTime` or `Recurring` pricing no longer has
  to name a catalog service, since a setup or support fee often isn't for any
  one service.
- **Fee quantities.** An Offer can charge a fee more than once, such as three
  servers at $1,000 a month, with `quantity` on its pricing reference.
- **Pricing chosen per contract.** Staff pick the platform's usage pricings
  and fees for a contract directly, rather than copying another Offer's, and
  can give the customer their own price with a pricing based on the list one.
- **Fees billed in advance or in arrears.** One-time fees are invoiced when
  they're charged and usage at the end of each month. Each recurring fee is
  billed in advance or in arrears, as the contract says, and the staff portal
  bills new contract fees in arrears, with the month's usage, unless staff
  choose in advance.
- **Changes at any time.** A change to a contract applies when it's made, not
  from the next billing date, so a fee added mid-month is charged from that
  day.

## Motivation

Without a start date, a contract starting on 18 April but entered on 20 March
starts charging on 20 March, and since
[openmeter-provider#65](https://github.com/milo-os/openmeter-provider/pull/65)
every new subscription bills on the 1st: the first invoice carries the setup fee
and a part month, and each later invoice falls on the 1st rather than the
contract's anniversary.

Staff also have no way to see what a new contract will invoice before the first
invoice reaches the customer. Doing so today means using the billing provider
directly, which the epic rules out.

A contract's fees and rates are also harder to set up than they should be:

- Every fee must name a service, so a contract for something without a catalog
  service, such as bare metal or support, needs a Service registered just to
  give its fees a name.
- A fee can be charged only once per contract. Three identical servers need
  three pricings, and three identical invoice lines.
- A contract that bills usage copies the usage pricings of a published Offer.
  A customer who negotiated one rate, such as a lower vCPU price, needs an
  Offer made for them first, and the
  [pricing enhancement](https://github.com/datum-cloud/enhancements/pull/932)
  sends prices negotiated for one customer through a PR to infra.

### Goals

- Let a contract set the day its charges start and bill on.
- Move an existing account onto a contract without a gap in its billing.
- Amend a contract at any time, with the change applying when it's made.
- Bill each recurring fee in advance or in arrears, as the contract says.
- Let staff preview a contract's first invoice, and an account's next one, from
  the staff portal, without access to the billing provider.
- Keep `Invoice` provider-written: a request leads to an invoice, but only the
  provider creates `Invoice` resources.
- Let a contract charge fees that aren't for a catalog service, and charge a
  fee more than once.
- Let staff choose a contract's usage pricings and fees from the platform's,
  and set a customer's own price for either, from the staff portal, keeping
  the list price alongside.

### Non-Goals

- Ending or renewing a contract at the end of its term. See
  [Contract Renewals](contract-renewals.md).
- Minimum spend commitments, where a customer commits to spending an amount
  over the term. See [Minimum Spend Commitments](#minimum-spend-commitments).
- Changing how a customer's usage is measured. A customer's own rates price the
  same meter in the same units as the list pricing.
- Letting customers request invoices.
- Invoicing usage on request. Usage stays on the normal cycle.
- Billing usage, or a whole Offer, on a period other than monthly. Only fees
  can have their own period.

## Proposal

### Contract Start Date

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: BillingEntitlement
metadata:
  name: acme
  namespace: organization-acme
spec:
  billingAccountRef:
    name: acme
  offerRef:
    name: acme-bare-metal-2026
  contract:
    startsAt: "2026-03-18T00:00:00Z"
```

`contract.startsAt` is when the contract starts, at midnight UTC:

- The Offer's charges start then. A one-time setup fee is charged for that date.
- Monthly charges bill on that day of each month, unless `billingDay` says
  otherwise (below). A contract starting on the 18th bills on the 18th; one
  starting on the 29th, 30th or 31st bills on the last day of shorter months.
- It can be up to a year ahead, or up to 31 days in the past (see
  [Starting in the Past](#starting-in-the-past)).

A contract is set when the entitlement is created, or added to an existing one
(see [Moving an Account onto a Contract](#moving-an-account-onto-a-contract)).
Once set, it can't be moved or removed: the provider fixes the billing day when
the contract starts, so a later change wouldn't take effect. Entitlements
without a contract are unchanged: charges start when the entitlement is created
and bill on the 1st.

The Offer can be any mix of pricings. A contract that's only a set fee has a
`OneTime` and a `Recurring` pricing; one that also bills usage adds `Usage`
pricings to the same Offer, the platform's or the customer's own (see
[Contract Usage Pricing](#contract-usage-pricing)).

**Billing on another day.** `contract.billingDay` chooses the day the contract
bills on. `StartDate`, the default, is the day it starts, as above, so every
period is whole. `InvoiceDay` bills on the account's invoice day (its payment
terms' `invoiceDayOfMonth`, the 1st under the standard terms), as an account
without a contract does. `DayOfMonth` bills on `contract.billingDayOfMonth`,
any day from the 1st to the 28th, whatever the account's invoice day:

```yaml
  contract:
    startsAt: "2026-12-03T00:00:00Z"
    billingDay: DayOfMonth
    billingDayOfMonth: 15
```

`InvoiceDay` and `DayOfMonth` work the same way, on their own day:

- The first period runs from the start to the next invoice day, and the
  provider prorates its recurring fees. A monthly fee on a contract starting
  on 15 November is charged for 15 November to 1 December, then monthly from
  1 December.
- Quarterly and annual fees bill on the invoice day of January, April, July
  and October, and of January, since providers count periods from January
  2025. Their first period runs to the next of those.
- A fee with `periods` runs for that many whole periods after the prorated
  one, so it ends on a billing date and nothing is charged after its end.
- `status.contract.billingDayOfMonth` is the day it bills on, and
  `status.contract.billingDay` is `InvoiceDay` or `DayOfMonth`, so the portal
  can show the prorated first period and when quarterly and annual fees bill.

Like `startsAt`, `billingDay` and `billingDayOfMonth` can't be changed once
set. `billingDayOfMonth` stops at the 28th so every month has it; a contract
that should bill on the 29th, 30th or 31st starts on that day and bills on its
start date.

### Starting in the Past

A contract is often signed, or its service handed over, a few days before staff
enter it. `contract.startsAt` can be up to 31 days before the day it's set, and
the contract is charged from then, as if it had been entered on time:

- The provider moves the account onto the contract's Offer as soon as the
  contract is set. OpenMeter can't start a subscription in the past, so the
  subscription starts then.
- Each recurring fee is charged from `startsAt`. The provider adds the days
  between `startsAt` and the subscription's start to the fee's first period,
  so the first invoice has one line per fee, for the whole first period. A
  monthly fee of $3,100 on a contract billed on the 1st and starting on 3
  December is charged $2,900 for 3 December to 1 January, 29 of December's 31
  days, whenever in December it's entered.
- One-time fees are charged on the first invoice, as for any contract.
- Usage before the account is moved stays on the account's previous Offer.
  Providers can't re-rate usage they've already rated.
- The contract's periods, term and renewals count from `startsAt`.

The same applies to a contract that starts today: it's charged from midnight,
not from when it's entered.

The webhook refuses a start before today when the account's current Offer has
recurring fees of its own, since the days before the contract would be charged
twice, and while it can't read that Offer. A new entitlement has no previous
Offer here, so the provider checks too: it doesn't catch up days that another of
the account's subscriptions already charged fixed fees for.

It also refuses a start before today when a fee with `periods` would already
be over by the time the contract is set: a one-month fee on a contract starting
31 January ends on 28 February, before the contract can be set on 3 March.

`contract` is a struct so the term and what happens at its end can join it (see
[End of Term](#end-of-term)).

### Moving an Account onto a Contract

Every account has an entitlement from the moment it's created, on the default
Offer, and an account has only one. So an existing customer moves onto a
contract by updating its entitlement: `offerRef` names the contract's Offer and
`contract.startsAt` is added in the same update.

```yaml
spec:
  billingAccountRef:
    name: acme
  offerRef:
    name: acme-bare-metal-2026   # was: default
  contract:
    startsAt: "2026-12-01T00:00:00Z"
```

Until the contract starts, the account is billed as before, so usage before the
start date is billed on the old Offer. On the start date the provider moves the
account onto the contract's Offer and its billing day. The old Offer's charges
stop then, and the contract's first invoice follows as for a new contract.

Deleting the entitlement and creating one with the contract would do the same in
two steps, but the old subscription would end when the entitlement is deleted,
not when the contract starts, so anything used in between wouldn't be billed.

Until the start, `offerRef` already names the contract's Offer, so what reads it,
such as the account's discounts in its status, shows the contract's Offer early.

### Amending a Contract

Changing a contract's charges, such as adding a fee, changing a fee's quantity
or a usage rate, means a new Offer and pointing `offerRef` at it. A contract can
be changed at any time, whatever its billing day or payment terms. Once it has
started, openmeter-provider makes the whole change at the next billing date:

- **The billing period under way stays on the old Offer.** Its usage is rated
  at the old rates and its fees are charged as before. From the billing date,
  usage is rated at the new rates and fees are charged as the new Offer says.
  So each invoice carries one price for each charge. A fourth cross connect
  added on 2 May to a contract billed on the 18th is charged from 18 May.
- **A quarterly or annual fee billed in advance holds back the whole
  amendment.** When the Offer the account is on has one, the change waits for
  the end of that fee's period instead: a billing date every three or twelve
  months from the contract's billing day, whichever is the longest such fee.
  OpenMeter doesn't credit an issued invoice, so a change in the middle of the
  fee's period would charge the rest of it again. The wait covers every part
  of the amendment, usage rates and monthly fees included, and can last up to
  a year. Until then, anything that can't wait is a [staff
  line](billing-built-invoices.md#one-time-fees-and-staff-lines).
- **A missed billing date** (the provider was down, say) doesn't push a
  monthly change back by a month: it's made as soon as the provider can make
  it. A missed quarterly or annual boundary is never made late. The change
  waits for the next one, since the fee's next period is already invoiced at
  the old price.
- **One-time fees** can't be part of an amendment once the contract has
  started: billing's webhook refuses an Offer that charges one, because
  providers charge an Offer's one-time fees whenever an account moves onto it,
  so the setup fee would be charged again. An amendment that leaves the setup
  fee out doesn't refund it. A one-off charge mid-contract is a [staff
  line](billing-built-invoices.md#one-time-fees-and-staff-lines).
- **Changing `offerRef` again** while an amendment waits replaces it. The
  change at the boundary is onto whichever Offer `offerRef` names then, and the
  wait is worked out from the Offer the account is on, not the new one.

While an amendment waits, the entitlement's `OpenMeterSubscriptionSynced`
condition has reason `OfferChangeScheduled` and says when it takes effect, and
the `openmeter.miloapis.com/offerChangeAt` annotation holds the date. The staff
portal shows it on the account's contract.

Making amendments apply when they're made, with only a quarterly or annual
fee's own change held to its period, is the planned next step: see
[Amendments That Apply When Made](#amendments-that-apply-when-made).

Before a contract starts, its Offer can change freely, and the contract starts
on whichever Offer it names then. Entitlements without a contract change
immediately, as an account switching Offers in the portal expects.

### Contract Fees

A contract's fees are `OneTime` and `Recurring` `ServicePricing`s, which staff
create for the contract or reuse across contracts.

**Fees don't need a service.** `serviceRef` is optional on `OneTime` and
`Recurring` pricings. A setup fee, a support fee or a rack fee often isn't for
any one catalog service, and a contract shouldn't need a Service registered
just to give its fees one to name. When a fee sets `serviceRef`, it must still
name a Service. `Usage` pricings still require it, since it must name the
service that owns the meter.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ServicePricing
metadata:
  name: dedicated-server-1000
  namespace: milo-system
spec:
  chargeType: Recurring
  currency: USD
  displayName: Dedicated server
  amount: "1000.00"
  interval: monthly
```

**Fees have a quantity.** An Offer's `servicePricingRefs[].quantity` says how
many of a fee the contract charges. It's a whole number from 1 to 10,000,
defaulting to 1, and it's copied into the Offer's snapshot on publish, like the
reference's discount.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: Offer
metadata:
  name: contract-ba-acme-20261105120000
spec:
  launchStage: GA
  chargeTypes: [OneTime, Recurring]
  servicePricingRefs:
    - name: contract-ba-acme-20261105120000-fee-1   # Setup fee, $1,500
    - name: dedicated-server-1000
      quantity: 3
```

- A pricing is a unit price, and how many the customer takes belongs to the
  contract. So three servers at $1,000 a month are one pricing with quantity 3,
  and one "Dedicated server" pricing can serve any number of contracts.
- An Offer can't list the same pricing twice (its references are keyed by
  name), so quantity is how a fee is charged more than once.
- The fee charged is its amount times its quantity. The invoice line is named
  with the quantity, such as "Dedicated server × 3", for $3,000.00, and the
  reference's discount applies to that total.
- `quantity` is for fees only. The Offer controller refuses to publish an Offer
  that sets it on a `Usage` pricing, whose quantity is what was used.

**Fees have their own billing period.** A `Recurring` fee's `interval` is
`monthly`, `quarterly` or `annual`, and its amount is per interval. Offers are
billed monthly, so a contract can charge a monthly server fee and an annual
support fee side by side, each on its own period.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ServicePricing
metadata:
  name: premium-support-annual-v1
  namespace: milo-system
spec:
  chargeType: Recurring
  currency: USD
  displayName: Premium support
  amount: "12000.00"
  interval: annual
```

- A fee's periods are counted from the account's billing day. On a contract
  starting on 18 April, an annual fee is charged every 18 April and a quarterly
  one every 18 January, April, July and October. On an account without a
  contract they're counted from its billing anchor in the same way.
- Each charge goes on the account's invoice for that month, with its monthly
  fees and usage.
- The interval belongs to the pricing, since it changes what the amount means:
  $12,000 a year is a different price from $1,000 a month. A customer's own fee
  `basedOn` a list fee must have the same interval.
- Usage is still billed monthly. Billing usage quarterly would also change the
  usage cycles the portals, Patch and `datumctl billing` show, which all assume
  a month.

**Fees can have a unit.** A fee may set `pricingUnit`, the unit its amount is
per, as a `Usage` pricing does. It's a label only: it doesn't change what's
charged. When set, invoices and portals show the quantity in that unit, so a
fee charged per port reads "Cross connect: 4 port × $300.00" rather than
"Cross connect × 4". Without it, the quantity is a count of the fee.

**Prices can have a SKU.** Any pricing may set `sku`, the product code finance
knows it by (e.g. `DC-CAB-01`). It's internal, for tracking and reporting:
it's never printed on an invoice. `status.contract` lists it with each fee,
and stripe-provider keeps a Stripe Product per SKU, with the SKU in its
metadata, so Stripe's reports can group by it. A SKU names the product, not
the price: a pricing with `basedOn` must have its list pricing's SKU, and a
new price for the same product keeps it.

**Prices can say how they're taxed.** A pricing's `tax.code` is the tax
engine's code for what it sells, chosen by finance: with Stripe Tax, one of
Stripe's tax codes, such as `txcd_10103001`. `tax.taxable: false` marks a
charge that's never taxed, and can't have a code. Without `tax`, charges are
taxed by the billing profile's default, as every charge was before. Like the
SKU, tax describes the product: a pricing with `basedOn` must have its list
pricing's tax.

```yaml
spec:
  sku: DC-CAB-01
  tax:
    code: txcd_20030000
```

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ServicePricing
metadata:
  name: cross-connect-300
  namespace: milo-system
spec:
  chargeType: Recurring
  currency: USD
  displayName: Cross connect
  amount: "300.00"
  interval: monthly
  pricingUnit: port
```

- The unit belongs to the pricing, since it's what the amount is per, and
  like the rest of the spec it can't be changed once created.

**Prices can carry a description and notes.** `description` says what the
price is for, in a sentence or two: the portals show it with the item, and
it's the description of the price's Product in Stripe, not printed on
invoice lines. `notes` are for staff and finance only, such as how the price
was agreed. Both are part of the immutable spec, so new wording is a new
pricing. An Offer's snapshot copies a pricing's spec without its notes,
because customers can read their Offer, and `status.contract` lists each
fee's description.

```yaml
spec:
  displayName: Cage setup
  description: Building and cabling a private cage
  notes: Price agreed with the customer's facilities team, ticket OPS-412
```
- It's a short label such as `port`, `kW` or `rack`, shown as written, so
  staff choose the form that reads well after a number.

**Fees are billed in advance or in arrears.** When each charge is invoiced
depends on its type:

- A `OneTime` fee is always billed in advance: it's invoiced when it's
  charged, so a setup fee is payable when the contract starts.
- Usage is always billed in arrears: a month's usage is invoiced at the end of
  that month.
- A `Recurring` fee is billed as the Offer's `servicePricingRefs[].billingTiming`
  says. `InArrears` invoices each month's fee at the end of the month, on the
  same invoice as that month's usage; `InAdvance` bills it at the start of
  each month, as is usual for rent-like charges such as rack space. The staff
  portal sets `InArrears` on new contract fees unless staff choose in advance.
  A reference without it is billed in advance, as every fee was before the
  field existed.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: Offer
metadata:
  name: contract-ba-acme-20261110120000
spec:
  launchStage: GA
  chargeTypes: [OneTime, Recurring, Usage]
  servicePricingRefs:
    - name: contract-ba-acme-20261110120000-fee-1   # Setup fee
    - name: rack-space-v1
      billingTiming: InAdvance
    - name: cross-connect-v1
      quantity: 4
      billingTiming: InArrears
    - name: compute-vcpu-v1
```

A contract starting on 18 April with that Offer gets its first invoice on 18
April, with the setup fee and the first month's rack space. On 18 May it gets
the next: April's cross connects and usage, and May's rack space.

- How a fee is billed is a term of the contract, not of the price, so like
  `quantity` it's on the Offer's reference, and one list fee can be billed in
  advance for one customer and in arrears for another.
- `billingTiming` is for `Recurring` fees only. The Offer controller refuses to
  publish an Offer that sets it on a `OneTime` or `Usage` pricing, whose timing
  is fixed.
- It's copied into the fee's snapshot on publish, only when the reference sets
  it. Providers bill a `Recurring` snapshot without it in advance, as they did
  before it existed, so contracts already running keep their timing until
  they're amended.
- Billing never fills in `InArrears` itself. A provider that doesn't read
  `billingTiming` yet bills every fee in advance; if billing recorded
  `InArrears` for such a fee, the provider would invoice the period it had
  already billed in advance again at its end once it started reading the
  field. So the staff portal only offers the choice once openmeter-provider
  reads it.

**Fees can run for a set number of periods.** An Offer's
`servicePricingRefs[].periods` says how many of its intervals a `Recurring` fee
is charged for, so one contract can charge a server for three years and its
support for one. Quotes are written this way: each recurring line has a period
and a count of them, so 36 monthly is a three-year term and 3 annual is the
same term paid yearly.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: Offer
metadata:
  name: acme-contract
spec:
  servicePricingRefs:
    - name: dedicated-server-1000
      quantity: 3
      periods: 36
    - name: premium-support-annual-v1
      periods: 1
```

- Periods are counted from the contract's start, on its billing day. The fee
  stops after its last one: 36 monthly periods from 18 April 2026 end on
  18 April 2029, and the fee isn't charged from then.
- Without `periods` a fee is charged for as long as the account is on the
  Offer, as it is today.
- On an account without a contract, periods count from when the account was
  first billed on the Offer, its subscription's start. There's no
  `status.contract` to show the end on, so it's meant for contracts.
- It's only for `Recurring` fees. A `OneTime` fee is charged once, and a
  `Usage` pricing for what was used.
- It belongs on the Offer's reference, like `quantity`, because it's part of
  the deal rather than the price: the same list fee can run for one customer
  for a year and for another for three.
- A fee added by an amendment still counts from the contract's start, so its
  end stays on a billing date the rest of the contract shares. Staff set
  `periods` for the end they want: a fee added in the seventh month of a
  three-year contract that should run to its end has 36 monthly periods, not
  30.
- The staff portal labels it "Renewals", as quotes do, with the same help
  text: how many periods the fee runs for.
- A contract's own term, and what happens when it ends, is
  [End of Term](#end-of-term). A fee's periods are separate from it: a fee can
  end before the contract does.

### Contract Usage Pricing

A contract that bills usage lists `Usage` pricings in its Offer, next to its
fees. Today the staff portal copies them from a published Offer. Instead, staff
choose them directly, and can set the customer's own rates.

**Choosing pricings.** The staff portal lists the platform's usage pricings by
service, newest first for each meter, with the default Offer's selection ticked
to start from. Customer pricings, those with a `basedOn`, aren't listed. Staff
tick the ones the contract bills, and can give each a discount, as references
already allow. Nothing ties the contract's Offer to another Offer: like any
Offer, it lists any usage pricings, one per meter.

**Customer rates.** When a customer negotiates a rate rather than a percentage
off, staff create a `Usage` pricing for them: a copy of the list pricing with
its rates changed, and `basedOn` naming the list pricing. The contract's Offer
lists it in place of the list pricing.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ServicePricing
metadata:
  name: contract-ba-acme-20261105120000-compute-vcpu
  namespace: milo-system
spec:
  chargeType: Usage
  basedOn: compute-vcpu-v1
  serviceRef: compute.datumapis.com
  currency: USD
  displayName: Compute vCPU
  metric: compute.datumapis.com/instance/milli-cpu-seconds
  pricingUnit: vcpu-second
  unitConversion:
    meterUnitsPerPricingUnit: "1000"
    description: >-
      CPU is metered in millicore-seconds and priced per vCPU-second;
      1 vCPU = 1000 millicores.
  rates:
    - match:
        dimension: runtime_class
        value: general-purpose
      flat: "0.000011"   # list: 0.000014
    - flat: "0.000011"
```

- A customer pricing is the list pricing with different amounts. `basedOn`
  names a `Usage` pricing in the same namespace, and everything but the
  amounts must match it: the meter, the pricing unit and its conversion, the
  dimension matches in the same order, and the tier bounds. Only `flat` and
  tier `rate` values change, so the customer's usage is measured and grouped
  exactly as the list price's is.
- `basedOn` can't name a pricing that has a `basedOn` of its own, so it always
  names a list price.
- The Offer's one-price-per-meter rule already keeps a contract from listing a
  customer pricing and its list pricing together.
- The staff portal uses `basedOn` to show each rate beside the list rate.
  Providers rate the snapshot as they would any other: `basedOn` changes
  nothing about billing.
- Invoices show the contract rate as the price. A discount instead shows the
  list price, the discount and the net amount, so it remains the better choice
  when the customer expects to see list prices.
- Like any pricing, a customer pricing can't be changed once created. A new
  rate is a new pricing in a new Offer, applied when the Offer is.

Customer pricings are made in the staff portal, as contract fees already are.
This replaces the [pricing enhancement](https://github.com/datum-cloud/enhancements/pull/932)'s
rule that prices negotiated for one customer go in a private directory in
infra: they reach Milo without a PR, stay out of the public service repos, and
are still checked against their meter on save. The pricing enhancement will be
updated to match.

### Contract Fees from the Price List

The platform may list fees too, such as a monthly price for a server type or a
cross connect. The staff portal lists them beside the usage pricings, by
service, and staff tick the ones a contract charges, each with a quantity and
an optional discount. The contract's Offer refers to the list fee itself.

When a customer negotiates a different amount, staff create a fee for them
`basedOn` the list fee, as with usage rates. It matches the list fee in
everything but its `amount` and `displayName`: the same `chargeType`,
`serviceRef`, `pricingUnit`, `trigger` and `interval`.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: ServicePricing
metadata:
  name: contract-ba-acme-20261106120000-fee-2
  namespace: milo-system
spec:
  chargeType: Recurring
  basedOn: cross-connect-v1
  currency: USD
  displayName: Cross connect
  amount: "250.00"   # list: 300.00
  interval: monthly
  pricingUnit: port
```

- The staff portal shows the list amount beside the customer's wherever it
  shows the fee: in the contract form and on the account's contract.
- An amendment that keeps the customer's amount reuses their fee, as it does
  for usage rates.
- Fees that aren't on the price list, such as a setup fee, are still created
  for the contract without a `basedOn`.

### Invoice Requests

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: InvoiceRequest
metadata:
  name: acme-first-invoice
  namespace: organization-acme
spec:
  billingAccountRef:
    name: acme
  mode: Preview
status:
  phase: Succeeded
  currencyCode: USD
  lines:
    - description: Server installation
      amount: "1500.00"
    - description: Rack space
      period:
        start: "2026-04-18T00:00:00Z"
        end: "2026-05-17T23:59:59Z"
      amount: "1000.00"
  total: "2500.00"
  completedAt: "2026-03-20T10:02:11Z"
  conditions:
    - type: Completed
      status: "True"
      reason: Succeeded
      message: The first invoice, sent when the contract starts on 2026-04-18
```

An `InvoiceRequest` covers the account's **fixed charges**: the `OneTime` and
`Recurring` pricings of its Offer, such as a contract's setup fee and monthly
fee. Usage isn't covered.

- **Preview** reports what the account will be invoiced next, with lines and a
  total before tax, without creating anything. Before a contract starts that's
  its first invoice, worked out from the Offer and the start date: its one-time
  fees and the first month of fees billed in advance. Fees billed in arrears
  aren't on it; they're invoiced at the end of the month. After it starts, it's
  the next invoice: one waiting to be issued, or the charges for later
  periods.
- **Tax and a draft.** A provider may also work out tax. Each line then has
  its `quantity`, `unitAmount`, `discount` and `tax`, and the status has the
  invoice's `tax` and `totalWithTax`. Without tax, those stay unset and
  `total` is still before tax. A Preview with `spec.draft: true` also leaves
  the invoice as a draft in the provider's own system, for staff to open
  there, and `status.draft` links to it. With Stripe, that's a draft invoice
  in the Stripe dashboard, never finalized or sent, and deleted after a day.
  The provider may also report the account's `startingBalance`, which it
  carries onto the invoice (what the customer already owes, such as an
  earlier invoice too small to charge, or a credit as a negative), and the
  `amountDue` with it applied.
- **A contract that isn't published yet.** A Preview with `spec.contractDraft`
  previews the first invoice of a contract still being written: its Offer
  (usually at launch stage Draft, so it has no `servicePricings` snapshot
  yet and the provider reads its `servicePricingRefs`), and the `startsAt`
  and `billingDay` its entitlement would get. The Offer must carry the
  `contract-billing-account` and `contract-organization` labels for the
  request's account, so a request can't preview another account's contract.
  Nothing is published or billed.
- **Issue** asks the provider to invoice the fixed charges now and send them,
  with `status.invoiceRef` naming the resulting `Invoice`. It's only useful
  with a provider that holds fixed charges until the end of the billing cycle.
  OpenMeter doesn't: it invoices in-advance charges as soon as they're due, so a
  contract's setup fee and first month in advance are invoiced the moment it
  starts, and
  openmeter-provider fails Issue requests as `Unsupported`.

A request is done once its phase is `Succeeded` or `Failed`; to ask again,
create a new one. The spec is immutable, so a preview can't be turned into an
issue. The `Completed` condition gives the outcome: `Succeeded`,
`NothingToInvoice` (an Issue with no fixed charges waiting, for example because
they were already invoiced), `Unsupported` (the provider can't invoice on
request) or `Failed`.

Requests are owned by their billing account and are removed with it.

### Setting Up a Contract

In the staff portal, on the customer's billing account:

1. **Payment terms.** Grant invoice terms with a `BillingArrangement`, with the
   contract's PO number and agreement reference, which print on every invoice.
2. **Offer.** List the contract's fees, each with its amount, how it's charged
   and how many, and a service only if it's for one. Recurring fees are billed
   in arrears unless staff choose in advance. Tick the usage pricings
   the contract bills, if any, with a discount or the customer's own rates for
   each. The portal creates the pricings the contract needs, an Offer with them
   and the usage pricings, publishes it and points the account's
   `BillingEntitlement` at it, adding the contract's start date.
3. **Check.** Before the start date, create a `Preview` request and compare the
   first invoice's lines with the contract.

When the contract starts, the first invoice (setup fee and the first month of
any fee billed in advance) is sent automatically, and later months follow each
cycle, with fees billed in arrears and usage for the month just ended.

### What Customers See

Customers can't read the entitlement or its Offer, so the BillingAccount
controller copies the contract onto `BillingAccount.status.contract`, as it
copies the Offer's discounts onto `status.discounts`. The portal shows it
beside the account's payment terms:

```yaml
status:
  contract:
    startsAt: "2026-04-18T00:00:00Z"
    billingDayOfMonth: 18
    billingDay: StartDate
    fees:
      - name: acme-setup
        displayName: Setup fee
        serviceRef: compute.datumapis.com
        chargeType: OneTime
        amount: "5000.00"
        currency: USD
      - name: dedicated-server-1000
        displayName: Dedicated server
        chargeType: Recurring
        amount: "1000.00"
        quantity: 3
        currency: USD
        interval: monthly
        billingTiming: InArrears
        periods: 36
        endsAt: "2029-04-18T00:00:00Z"
    usageBilled: true
```

- It's set as soon as the contract is added, so a customer moving onto one sees
  it before it starts. Fees are before discounts, which stay in
  `status.discounts`.
- Each fee's `amount` is its unit amount, and `quantity` how many the contract
  charges, so the portal shows "3 × $1,000.00", or "4 port × $300.00" for a fee
  with a `pricingUnit`. A fee without a service has no `serviceRef`.
- A recurring fee's `billingTiming` says whether it's billed in advance or in
  arrears, so the portal can say when each fee is invoiced. One-time fees
  leave it out.
- A fee with `periods` shows them and `endsAt`, when it stops, worked out from
  the contract's start, billing day and the fee's interval. The portal can show
  "36 months, until 18 April 2029" without doing the date arithmetic itself.
- An amended contract shows the new Offer's fees as soon as `offerRef`
  changes, although they're billed from the next billing date, or later when
  the contract has a quarterly or annual fee billed in advance.
- Once the contract has started, billing cycles follow `billingDayOfMonth`
  instead of the payment terms' `invoiceDayOfMonth`: in the portal's usage
  cycles, and in the usage tools of Patch and `datumctl billing`.
- The contract's length isn't shown until [Contract
  Renewals](contract-renewals.md#what-customers-see) adds it.

The rates the contract bills usage at aren't in `status.contract`. They're in
`status.prices`, which lists every pricing in the account's published Offer,
contract or not, as its snapshot bills it, each before its discount:

```yaml
status:
  prices:
    - name: networking-alb-egress-acme
      serviceRef: networking.datumapis.com
      displayName: ALB Egress
      chargeType: Usage
      currency: USD
      metric: networking.datumapis.com/alb/egress-bytes
      pricingUnit: gib
      rates:
        - match: {dimension: region, value: us}
          tiered:
            - upTo: "100"
              rate: "0"
            - rate: "0.05"
        - flat: "0.08"
      discountPercentage: 10
    - name: dedicated-server-1000
      displayName: Dedicated server
      chargeType: Recurring
      currency: USD
      amount: "1000.00"
      quantity: 3
      interval: monthly
```

- A `Usage` pricing has its `metric` and `rates`, in the snapshot's order; a
  fee has its `amount`, `quantity` and, if it recurs, `interval`.
  `discountPercentage` is left out when the pricing has no discount.
- It doesn't say how usage is converted into `pricingUnit`, how a pricing is
  taxed, or which list pricing it's `basedOn`.

## Design Details

### Validation

The `BillingEntitlement` webhook checks, when a contract is set (on create, or
added to an existing entitlement), that `contract.startsAt` is midnight UTC, no
more than 31 days ago and no more than a year ahead, and, when it's before
today, that the account's current Offer has no recurring fees (see
[Starting in the Past](#starting-in-the-past)). It checks
`contract.billingDayOfMonth` is set, from 1 to 28, exactly when `billingDay` is
`DayOfMonth`.
CEL rules on the CRD keep the contract from being removed and `startsAt` from
changing, and the webhook repeats them.

The `InvoiceRequest` webhook adds an owner reference to the billing account and
checks it exists in the same namespace and isn't being deleted. A CEL rule makes
the spec immutable; `mode` is an enum of `Preview` and `Issue`.

For `ServicePricing`:

- A CEL rule requires `serviceRef` on `Usage` pricings only. The webhook checks
  that a fee's `serviceRef` names a Service when it's set, as before.
- `pricingUnit` stays required on `Usage` pricings and optional on fees. The
  schema already accepts it on fees, so nothing changes but its meaning.
- The webhook checks that `basedOn` names a pricing of the same `chargeType`
  in the same namespace that has no `basedOn` of its own, with the same
  `serviceRef`, `pricingUnit` and `currency`. For a `Usage` pricing it also
  checks the same `metric` and `unitConversion`, the same number of rates with
  the same `match` in the same order, and, rate by rate, flat where it's flat
  and the same tier `upTo` bounds where it's tiered; the usual meter checks
  apply too. For a fee it checks the same `trigger` and `interval`, leaving
  `amount` and `displayName` free.

For `Offer`:

- `servicePricingRefs[].quantity` is a whole number from 1 to 10,000.
- `servicePricingRefs[].billingTiming` is an enum of `InAdvance` and
  `InArrears`.
- `servicePricingRefs[].periods` is a whole number from 1 to 1,200, and the
  webhook rejects it on a pricing that isn't a `Recurring` fee.
- The Offer controller refuses to publish an Offer with `quantity` on a `Usage`
  pricing, as it refuses one that prices a meter twice, and copies `quantity`
  into each fee's snapshot, defaulting to 1.
- It also refuses one with `billingTiming` on anything but a `Recurring`
  pricing, and copies `billingTiming` into each recurring fee's snapshot when
  the reference sets it.
- It refuses, with reason `PeriodsNotRecurring`, to publish an Offer that sets
  `periods` on a pricing that isn't a `Recurring` fee, and copies `periods`
  into the snapshot unchanged.

### Provider Requirements

An invoicing provider:

- Starts charging an entitlement's Offer on `contract.startsAt`, and bills it
  on that day of each month, when set.
- When a contract is added to an entitlement it already bills, keeps billing
  the account as before until `contract.startsAt`, then moves it onto
  `offerRef` and the contract's billing day.
- Once a contract has started, applies a change of `offerRef` from the next
  billing date, so the period under way is billed entirely on the old Offer.
  It never charges a one-time fee twice.
- Bills each `Recurring` fee by its snapshot's `billingTiming`, and one
  without it in advance.
- Fulfils `InvoiceRequest`s for accounts it invoices, writing status only:
  - Lines and total cover the account's fixed charges, after discounts and
    before tax.
  - A Preview creates nothing. Before a contract starts it reports the first
    invoice the contract will get, worked out by Stripe with tax when the
    account has a Stripe customer (a stripe-provider `StripeInvoice`), and
    by the provider's own arithmetic, without tax, otherwise. With
    `spec.draft` it also leaves a Stripe draft to open in the dashboard.
  - An Issue creates the invoice from the fixed charges waiting, and records
    the projected `Invoice` in `status.invoiceRef`; with nothing waiting it
    fails with `NothingToInvoice` rather than creating an empty invoice.
- Marks requests it can't fulfil `Failed` with reason `Unsupported`, rather than
  leaving them `Pending`.
- Charges a fee's amount times its snapshot `quantity`, in invoices and
  previews alike. It names the line with the quantity and unit when the fee
  has a `pricingUnit` ("Cross connect: 4 port × $300.00"), and otherwise with
  the quantity when it's more than 1 ("Dedicated server × 3").
- Doesn't need `serviceRef` on a fee.
- Charges a `Recurring` fee once per its `interval`, with periods counted from
  the account's billing day.
- Holds an amendment to a contract whose Offer has a quarterly or annual fee
  billed in advance until the end of that fee's period, and never makes it
  late: a missed boundary waits for the next one.
- Stops charging a fee with `periods` after its last period, so its last charge
  is for the period ending on the fee's `endsAt`.

OpenMeter lets a rate card bill on its own cadence when it lines up with the
plan's, as `P3M` and `P1Y` do with the plans' `P1M`. So openmeter-provider gives
each fee's rate card the cadence of its interval: `P1M`, `P3M` or `P1Y`. A card's
periods follow its cadence from the subscription's billing anchor, and OpenMeter
invoices each charge with whatever else is due then.

A quarterly or annual fee billed in advance is why an amendment can wait so
long. openmeter-provider amends a contract by changing the subscription's plan
(see below), and a plan change in the middle of the fee's period would leave
its invoice standing: OpenMeter doesn't credit an issued invoice, and the new
subscription charges the fee again from the change. An annual fee charged on
18 April and changed on 18 July would be paid twice for July to April. So when
the plan the subscription is on bills such a fee, the provider times the change
at the end of the fee's own period: a billing date every three or twelve months
from the subscription's billing anchor, for the longest such fee. It waits for
that boundary and changes plan then, timed at the boundary itself. A missed
boundary waits for the next one, since by then the fee's next period has been
invoiced at the old price. The rest of the amendment waits with it.

Ending a fee after its `periods` is the one change the provider makes by
editing the subscription rather than changing plan. OpenMeter can end one item
of a subscription early, by removing it, but only when the edit takes effect:
an item can't be given an end date in advance, and an edit can't take a custom
time, only `immediate` or `next_billing_cycle` (the end of the subscription's
monthly billing period). So openmeter-provider holds the removal and sends it
during the last monthly billing period before the fee's `endsAt`, timed
`next_billing_cycle`, so it lands on that date. Sent any later, the fee's next
period would already be charged in advance, and OpenMeter won't credit it. A
missed end can't wait for the next boundary, which would charge more periods:
the provider removes the fee straight away and reports the period that was
charged after the end, for staff to credit. An amendment's plan has every fee
of the contract, ended ones included, so when an amendment brings back a fee
whose last period is already over, the provider removes it as soon as the new
subscription starts.

OpenMeter's flat-price rate cards have no quantity, so openmeter-provider sets
the rate card's amount to the fee's amount times its quantity and adds the
quantity, and the unit if there is one, to its name. Rate card keys stay per
pricing, so a fee keeps its key when only its quantity changes. Fees without a
service leave it out of the rate card's description. A pricing's `sku` stays
off the rate card's name, which OpenMeter prints on invoice lines.
A pricing's `tax` becomes its rate card's tax config, for fees and usage
alike: its code, or the tax engine's nontaxable code when `taxable` is false.
OpenMeter's Stripe app puts that code on the Stripe line, so each line is
taxed as its product.
Customer usage pricings need no change: the provider rates their snapshot like
any other.

Rate cards for `OneTime` fees are in advance, as are `Recurring` fees whose
snapshot says `InAdvance` or leaves `billingTiming` out. Other `Recurring` fees
are in arrears. Plans leave OpenMeter's proration on, its default, so a fee in
arrears is charged by time for a part month.

For openmeter-provider, the start date becomes the subscription's billing
anchor, and the provider subscribes the account on that day (straight away for
today). It waits rather than scheduling a subscription ahead, because OpenMeter
can't delete a scheduled subscription cleanly. OpenMeter then invoices the setup
fee and the first month of fees billed in advance straight away, since
in-advance charges are invoiced as soon as they're due. Before the start, a Preview prices those charges from the Offer
itself; after it, a Preview shows the draft waiting to be issued or the charges
for later periods. Issue requests fail as `Unsupported`.

The provider waits in the same way to move an account onto a contract: the
account's subscription carries on until the start date, then changes plan with
the contract's start date as its new billing anchor. It records on the
entitlement that the contract has started, so a change made after that is
treated as an amendment rather than the move onto the contract.
([openmeter-provider#93](https://github.com/milo-os/openmeter-provider/pull/93))

An amendment is a change of plan, onto the new Offer's plan, timed at the end
of the subscription's billing period and keeping its billing anchor. A plan
change in OpenMeter ends the subscription and starts another. In the middle of
a period, that would invoice the old subscription's usage on an invoice of its
own and charge each in-advance fee again for the rest of the period, since
OpenMeter doesn't credit the part of an issued invoice the old subscription no
longer covers. On a billing date none of that happens: the period's usage is
invoiced as usual and nothing paid in advance is left over. So the provider
waits for the billing date (longer for a quarterly or annual fee, as above),
times the change at it, and records the date in the entitlement's
`openmeter.miloapis.com/offerChangeAt` annotation meanwhile. If it misses a
monthly billing date, it changes plan as soon as it can rather than a month
late. The new subscription would charge any one-time fee in the new plan,
which is why billing refuses an amendment that has one.

Making amendments apply when they're made, by editing the subscription in
place instead, is the planned next step: see [Amendments That Apply When
Made](#amendments-that-apply-when-made).

### RBAC

`InvoiceRequest` is a new protected resource. `Billing Entitlement Admin`, the
staff role that assigns Offers, gains `create` and `delete`, and `Billing
Entitlement Viewer` gains read access. As with the other staff roles, infra
binds them to staff per resource kind, so `InvoiceRequest` needs its own
binding. Customers aren't granted either.

A contract's fees are its own `ServicePricing`s, which staff create.
`Service Pricing Admin` would also let them change or delete the platform's
pricings, so `Service Pricing Creator` grants `create` (and read) only. Once
created, a pricing's spec is immutable, so a change of fee is a new pricing.
Customer usage pricings are created with the same role, so no new one is
needed. The invoicing provider needs read access to requests and write access
to their status.

### Activity

Creating a request is recorded on the billing account's timeline: "Sam issued an
invoice to billing account acme", or "Sam previewed the next invoice for billing
account acme". Deleting one is recorded too. The provider's status writes are
system actions and aren't shown.

## Next Steps

### Amendments That Apply When Made

Today an amendment waits for the next billing date, or for up to a year when
the contract has a quarterly or annual fee billed in advance (see [Amending a
Contract](#amending-a-contract)). The plan is for a started contract's
amendment to apply when it's made:

- **Usage** is rated at the old rates up to the change and the new ones after
  it. Both appear on the invoice at the end of the month, as usual.
- **Fees billed in arrears** that are added, removed or changed are charged
  for the part of the month each applied to, by time. A fourth cross connect
  added on 2 May to a contract billed on the 18th is charged from 2 May, on the
  invoice of 18 May, beside the three charged for the whole month.
- **Monthly fees billed in advance** change from the next billing date, since
  the current month is already invoiced. That covers adding one, removing one,
  changing its quantity or amount, and moving a fee between in advance and in
  arrears.
- **A quarterly or annual fee billed in advance** changes at the end of its own
  period by default, and only that fee's change waits for it. The rest of the
  amendment goes ahead. Staff can choose to change it straight away instead,
  and credit the part of its period already paid for (see [Replacing a
  quarterly or annual fee](#replacing-a-quarterly-or-annual-fee)).
- **One-time fees** stay out of amendments, as billing's webhook refuses them
  today.

openmeter-provider would edit the account's subscription in place, rather than
change plan, comparing its items with the new Offer's rate cards by key:

- One edit, with timing `immediate`, makes the changes that apply at once:
  usage rate cards and fees in arrears that are added, removed or replaced.
  OpenMeter closes a replaced item at the edit and prorates both versions, and
  invoices the usage and fees of both on the usual invoice.
- OpenMeter restarts a usage rate card's graduated tiers at the edit, counting
  only the usage since. So a graduated card is replaced in two steps, as a
  bridge plan does today: the `immediate` edit carries it with its tiers moved
  on by the usage earlier in the period, and the `next_billing_cycle` edit
  carries the card itself.
- A second, with timing `next_billing_cycle`, makes the changes to monthly fees
  in advance.
- A change to a quarterly or annual fee in advance is held, with the end of the
  fee's own period as its boundary, like a fee's end after its `periods`. An
  edit can't take a custom time, so the provider sends it during the last
  monthly billing period before the boundary, with the other changes due then,
  timed `next_billing_cycle`, which lands on the boundary. The rest of the
  amendment doesn't wait for it, and a quarterly or annual fee that isn't
  changing is left alone, keeping the period it's already been charged for.
  If the provider misses that month, the change waits for the fee's next
  period: once the boundary has passed, the next period has been invoiced at
  the old price, and a late change would charge it twice.
- Items whose rate card is unchanged, and one-time fees already on the
  subscription, are left alone, so nothing is charged twice. A one-time fee
  missing from the new Offer stays on the subscription. So does a fee whose
  `periods` have ended: it isn't added back.

The subscription stays on the plan it started with, so the provider records on
the entitlement the Offer it last applied, and compares the subscription's
items, not its plan, with that Offer to decide whether it's up to date.
Entitlements without a contract, and moving an account onto a contract, still
change plan.

What's waiting for the next billing date is always sent whole. An edit to an
item that already has a change waiting for the same date leaves the earlier
version behind as an empty item, and its fee in advance stayed on the pending
invoice at full price beside the new one. So the provider first discards
everything waiting, with an `immediate` edit holding only `unschedule_edit`,
then sends every change due on the next billing date in one
`next_billing_cycle` edit: the amendment's, any held quarterly or annual fee
whose boundary that is, and any fee ending after its `periods` then, since
discarding what's waiting drops those too. `unschedule_edit` has to go on its
own: inside a `next_billing_cycle` edit it doesn't bring back an item an
earlier removal had ended, and removing that item again is refused. OpenMeter
doesn't show an item added for the next billing date when the subscription is
read (the v3 read shows the items active now, and the v1 read refuses a
subscription that has `unit_config`), so the provider records on the
entitlement what it last scheduled, and sends the pair again only when that
changes. An amendment made while changes are waiting replaces them.

**If the second call fails.** Between the two calls nothing is waiting, and the
subscription would carry on as it is. So before the first call the provider
records the set it's about to send, for which billing date, as not yet sent,
and marks it sent only once the second call succeeds. While it's unsent, every
reconcile sends both calls again. That's harmless: in staging the pair gave the
same result when repeated. It's also how a lost "sent" mark recovers. Meanwhile
the entitlement's `OpenMeterSubscriptionSynced` condition is `False`, with
reason `AmendmentNotScheduled`, so it alerts well before the billing date.
Changes are scheduled as soon as they're known (an amendment's when it's made,
a held fee's at the start of its last month), so there's normally most of a
month to recover.

If the billing date passes with the set unsent, the new period starts on the
old terms:

- Monthly fees in advance are invoiced for the new month at their old price and
  quantity. A fee the amendment removed is charged for another month, and one
  it added isn't charged.
- A quarterly or annual fee whose change was due that day is invoiced for its
  next period at the old price.
- A fee whose `periods` ended that day is charged for another period.
- Usage and fees in arrears aren't affected, as their changes were made at the
  amendment.

The provider can't see a scheduled addition before the billing date, but it can
after: the changes due then would be the subscription's current items, which
the read does show. So just after each billing date with a set scheduled, it
compares the items active with the set it meant to apply. That catches a set
never sent, and also one OpenMeter accepted but didn't apply. A missed change
is then made without charging any period twice:

- A monthly fee's change is scheduled for the next billing date, and the month
  billed on the old terms is reported for staff to correct: a credit for a
  removed fee or a lower price, a charge for an added fee or a higher one.
- A quarterly or annual fee's change waits for the end of the period just
  invoiced, as a missed boundary does today. With `amendmentTiming:
  Immediately` it applies at once instead, with that period's paid part
  reported for credit.
- A fee past its `periods` is removed at once and the extra period reported
  for credit, as today.

Each is reported as a warning event on the entitlement, `AmendmentMissed`,
naming the fees and the period billed on the old terms. The condition says so
until the change has been made.

#### Replacing a Quarterly or Annual Fee

A customer's new price for a fee is usually a new pricing, with a new rate
card key, so the provider can't tell that it replaces the old fee rather than
being charged beside it. For a quarterly or annual fee billed in advance that
matters: the old fee's period is already paid for, and a new fee started now
would charge for it again. So two fields on the Offer's reference say how a fee
changes, as `quantity` and `periods` do:

```yaml
servicePricingRefs:
  - name: acme-rack-2027
    replaces: acme-rack-2026       # the fee on the contract this one takes over from
    amendmentTiming: PeriodEnd     # or Immediately
```

- `replaces` names a fee on the Offer the contract is on now. The two are
  treated as one fee changing price, not one removed and another added.
- `amendmentTiming` says when the fee's change applies, whether it replaces
  another or keeps its pricing and changes its quantity:
  - `PeriodEnd`, the default, waits for the end of the period the fee is
    already paid for, then starts the new fee, as above. Nothing is charged
    twice and nothing needs crediting.
  - `Immediately` makes the change when the amendment is made. The old fee
    stops and the new one starts, charged pro rata to the end of its current
    period, counted from the contract's billing day. OpenMeter doesn't credit
    the part of the old fee's period that's already invoiced, so the provider
    works out that amount and reports it on the entitlement, as an event and
    in the `OpenMeterSubscriptionSynced` condition, for staff to credit with a
    Stripe credit note. Once the provider honours `CreditGrant`s
    ([Credits](credits/README.md)), it can grant the credit itself.
- Both are for `Recurring` fees billed in advance quarterly or annually.
  Billing refuses them on other fees, whose changes are already exact: fees in
  arrears are prorated when they change, and monthly fees in advance change on
  the next billing date.
- The Offer webhook can't see the contract, so the check that `replaces` names
  a fee on the contract's current Offer, of the same interval, is made on the
  BillingEntitlement update that changes `offerRef`.
- A quarterly or annual fee removed without a replacement stops at the end of
  its paid period. One added without replacing another starts on the next
  billing date, or at once with `amendmentTiming: Immediately`, and runs on
  the contract's periods.
- The staff portal sets `replaces` itself when staff change the price of a fee
  already on the contract, which is how a new pricing is made, and asks only
  for the timing. Billing warns when an amendment removes a quarterly or
  annual fee and adds another of the same interval without `replaces`, since
  that's probably a replacement staff didn't mark.
- `status.contract` shows both fees while a `PeriodEnd` change waits: the old
  one with the date it ends, the new one with the date it starts.

This needs OpenMeter's v3 subscription edit API, since v1 edits can't carry a
usage rate card's `unit_config`. The version deployed in staging and
production, 1.0.0-beta.236, has it: its `add_item` takes a whole rate card,
`unit_config` and `tax_config` included, and openmeter-provider already uses
its `remove_item` to end fees after their `periods`. So no upgrade is needed
first.

Checked against staging's OpenMeter (1.0.0-beta.236.1) on 2026-12-08, with a
test customer billed through the custom invoicing app:

- An `immediate` edit, or a `next_billing_cycle` edit to another item, leaves
  what's already waiting in place. An `immediate` `unschedule_edit` discards
  all of it, a fee's scheduled end included, and leaves changes already made.
  Sending `unschedule_edit` and then the whole next-cycle edit twice over gave
  the same result both times.
- An immediate edit adds no invoice of its own: the old and new versions of a
  fee in arrears, and of a usage rate card, stay on the pending invoice for the
  usual billing date.
- A fee replaced mid-month is prorated over the whole month in two parts, each
  rounded to the cent, so the two can be a cent off the full price.
- Usage on a rate card replaced mid-month restarts at its first tier, as
  above. Usage converted by `unit_config` is rated correctly on a rate card
  sent by edit.
- A quarterly or annual fee added by an edit is charged for the part of its
  period up to the next boundary counted from the billing anchor, prorated:
  at once when added `immediate`, on the next billing date when added
  `next_billing_cycle`. It then follows the same periods as the contract's
  other fees.
- Removing an item and adding it back in one edit does the same as adding it
  over the old version.
- An edited subscription can still be changed onto another plan, and the
  subscription it changes to canceled.

Still to be checked: what OpenMeter does on the billing date itself. That
needs test subscriptions in staging left running across a billing date, and
checked just after it:

1. **Changes waiting** (a monthly fee replaced, one removed, one added, and a
   fee's end): the new period's invoice carries the new terms, and the read
   shows the new items.
2. **The empty item** left by editing an item that already had a change
   waiting: whether its full-price fee is really invoiced. The design never
   leaves one, but this shows what a mistake would cost.
3. **`unschedule_edit` succeeded but the resend was never sent**: the new
   period is invoiced on the old terms, as listed above, and the read after
   the date shows the old items, so the provider can tell the change was
   missed.

Migrating an edited subscription wasn't tried: the provider wouldn't migrate
one, and compares it with the Offer's plan instead.

### End of Term

A contract will carry its term and what happens when it ends. Billing tools
handle this the same way: Stripe subscription schedules either release the
subscription to carry on or cancel it; Chargebee contract terms renew, roll to
month-to-month or cancel; Zuora and Recurly subscriptions either renew for
another term or become evergreen. Bare metal and colocation contracts usually
roll to month-to-month or renew unless notice is given, rather than stopping.

So a contract will choose what happens at the end of its term, defaulting to
**continuing month-to-month at the same price**, with renewing for another term
and stopping as the other choices. Billing will flag the account for renewal 90
days before the end, using the existing payment terms renewal flow, so staff can
renegotiate in time. Stopping by default would stop charging for hardware that
is still running, without anyone deciding to.

Continuing past the term also needs the account to stay payable: if its invoice
terms end with the contract, the renewal flag covers them too.

A fee's own `periods` stays separate from the contract's term.

[Contract Renewals](contract-renewals.md) designs this: `contract.term` with
its length and `atEnd` choice, the `ContractRenewalDue` condition, payment
terms that end with the contract, and how a fee's `periods` fits with the
term.

### Contract Rates for Customers

`status.contract` says whether a contract bills usage, and `status.prices`
lists the rates it bills at. A customer with their own rates will want to see
them beside the list price, so a later change can add the list rate from
`basedOn` to `status.prices`.

### Minimum Spend Commitments

The [platform enhancement](https://github.com/datum-cloud/enhancements/blob/main/enhancements/platform/README.md)
sketches commitments: a customer commits to spending an amount over a term,
often for a discount, with any shortfall invoiced at the end. That's different
from a contract's fees, which are charged whatever is used, and it isn't built.
OpenMeter rate cards already carry minimum and maximum spend commitments, which
a later design can build on, with the commitment held on the entitlement's
`contract` beside its term.

## Alternatives

**Letting consumers create `Invoice`s.** [Invoicing](./invoicing.md) rejected
modelling `Invoice` as a request, because providers run their own cycles and
own the record. That still holds: `InvoiceRequest` is a separate resource, and
`Invoice` stays provider-written. What has changed is that OpenMeter can invoice
pending lines on demand, so a request can be honoured; providers that can't say
so with `Unsupported`.

**An annotation on `BillingAccount`.** An "invoice now" annotation would avoid
a new resource, but it has nowhere to report the preview's lines or the
outcome, gives no separate permission (anyone who can edit the account could
send an invoice), and records nothing in the activity timeline.

**A start date on the `BillingArrangement`.** The arrangement's `startsAt` is
when payment terms apply, which needn't match when charges start: a contract
customer might pay by card. The start date belongs with the Offer assignment
that the charges come from.

**A catalog Service for contract fees.** Registering a "contract" or "bare
metal" Service would give every fee a `serviceRef` without an API change, but
it's a Service that serves nothing, and customers would see its name on fees
it has nothing to do with.

**Quantity on the `ServicePricing`.** A pricing's spec is its unit price, and
one pricing can be used by several contracts, each with its own quantity. Like
a discount, how many a contract charges belongs on the Offer's reference.

**Listing a fee more than once.** References are keyed by name, and charging
three servers as three lines would repeat the same line on every invoice.

**Counting a fee's periods from when it was added.** A fee added by an
amendment could count from the amendment instead of the contract's start. But
nothing records when a fee joined an Offer: `status.contract` is worked out
from the entitlement and the Offer each time, and an amendment publishes a new
Offer. Counting from the start keeps the end date something billing can
always recompute, and on a billing date the contract shares.

**An end date instead of a count of periods.** `endsAt` on the reference would
say the same thing, but staff could set a date that isn't a billing date, and
the fee's last charge would be a part period. Quotes count periods, so the
count carries over from a quote unchanged.

**Rate overrides on the Offer's reference.** Overriding a usage pricing's rates
on `servicePricingRefs` would save creating a pricing, but prices would then
live in two places, the snapshot would have to merge them, and the webhook's
meter checks wouldn't see the rates that are billed. A customer pricing keeps
"a new price is a new `ServicePricing`", and `basedOn` keeps its link to the
list price.

## Implementation History

- 2026-11-02: Enhancement drafted, with the contract start date and
  `InvoiceRequest`.
- 2026-11-02: OpenMeter turned out to invoice in-advance charges as soon as
  they're due, so a contract's first invoice is sent automatically when it
  starts. Preview now centres on the first invoice before the start, and
  openmeter-provider doesn't support Issue.
- 2026-11-03: Contracts can be added to existing entitlements, moving an account
  onto one on its start date, and amendments to a started contract apply from
  the next billing date. Added the `Service Pricing Creator` role.
- 2026-11-04: Contracts are published on `BillingAccount.status.contract` for
  customers, and billing cycles follow a started contract's billing day.
- 2026-11-05: Fees can leave out the service and carry a quantity on the
  Offer's reference. Staff choose a contract's usage pricings directly, and set
  a customer's own rates with a `Usage` pricing `basedOn` the list one.
- 2026-11-05: Fees can set `pricingUnit`, shown with their quantity on
  invoices and in portals.
- 2026-11-06: Staff pick fees from the price list too, and a customer's own
  fee amount is a fee `basedOn` the list one, so the list price stays visible.
- 2026-11-10: Recurring fees are billed in arrears unless the Offer's
  reference says `InAdvance`. A started contract's amendments apply when
  they're made, except to fees in advance, which change from the next billing
  date, and openmeter-provider edits the subscription in place rather than
  changing plan.
- 2026-11-10: Recurring fees can be quarterly or annual, each on its own
  period within an Offer billed monthly.
- 2026-11-12: Billing no longer defaults `billingTiming` to `InArrears`: a
  reference without it is billed in advance, and the staff portal sets
  `InArrears` on new contract fees instead. A default filled in before
  openmeter-provider read the field would have recorded fees it bills in
  advance as `InArrears`, and charged their period again once it did.
- 2026-11-12: Recurring fees can run for a set number of `periods`, counted
  from the contract's start, with their end shown in `status.contract`.
- 2026-11-18: Pricings can set a `sku`, which starts their invoice lines and
  is listed with each fee in `status.contract`.
- 2026-11-18: Contracts can bill on the account's invoice day with a prorated
  first period (`contract.billingDay: InvoiceDay`).
- 2026-11-18: Pricings can set `tax`, a tax code or not taxable, which their
  rate cards and invoice lines carry.
- 2026-11-23: One-time fees can carry a supply date (`servicePeriod` on the
  Offer's reference, see staff charges' [Service Periods on One-Time
  Contract Fees](staff-charges.md#service-periods-on-one-time-contract-fees)),
  and pricings a `description` and staff-only `notes`.
- 2026-11-19: A pricing's SKU is internal and no longer starts its invoice
  lines. It was only ever on staging's invoices.
- 2026-11-19: An `InvoiceRequest` Preview can report tax, each line's
  quantity, unit price and discount, and leave a draft in the provider's own
  system (`spec.draft`).
- 2026-11-19: An `InvoiceRequest` can report the account's starting balance
  and the amount due.
- 2026-11-20: An `InvoiceRequest` Preview can preview a contract that isn't
  published yet (`spec.contractDraft`).
- 2026-11-20: Every pricing in an account's Offer, with its usage rates or fee
  amount and its discount, is published on `BillingAccount.status.prices` for
  customers.
- 2026-11-21: `status.contract.billingDay` says whether the contract bills on
  its start day or the account's invoice day.
- 2026-12-08: Corrected to what ships. openmeter-provider amends a started
  contract by changing plan at the next billing date, and a quarterly or annual
  fee billed in advance holds the whole amendment to the end of its period.
  The 2026-11-10 design, editing the subscription in place so amendments apply
  when they're made, moved to [Next Steps](#amendments-that-apply-when-made).
