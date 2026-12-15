---
status: provisional
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Pricing API

- [Summary](#summary)
- [What we have today](#what-we-have-today)
- [Goals](#goals)
- [Non-goals](#non-goals)
- [Who it's for](#who-its-for)
- [How it works](#how-it-works)
  - [One price list](#one-price-list)
  - [Public prices and your prices](#public-prices-and-your-prices)
  - [When prices change](#when-prices-change)
  - [Editing the price list](#editing-the-price-list)
  - [The API](#the-api)
  - [datumctl](#datumctl)
  - [The assistant](#the-assistant)
  - [Estimates](#estimates)
  - [What's shown and what's billed](#whats-shown-and-whats-billed)
- [Rollout](#rollout)
- [Open questions](#open-questions)
- [Implementation History](#implementation-history)
- [References](#references)

## Summary

The pricing page on datum.net is written by hand, and nothing connects a
price on it to the price we bill. A customer can read their own prices, but
the public ones are only on the page, and nothing prices a design before
it's built.

This enhancement adds a **price list**: one list of what we sell and what
each thing costs, taken from the prices we bill. It's read three ways:

- **The API.** The pricing page is built from it, and the cloud portal shows
  a customer the same page with their own rates.
- **datumctl.** `datumctl billing prices` already lists an account's own
  prices. It gains the public price list, and a new
  `datumctl billing estimate` prices a month of usage.
- **The assistant.** Patch already answers "what does this cost me?" from
  the account's prices. It gains the public prices and "what would this
  design cost a month?".

The people who own the pricing page edit its wording and layout in the staff
portal, without touching a price.

Tracked in [#173](https://github.com/milo-os/billing/issues/173).

## What we have today

- Prices are in the billing catalog. Every new customer is put on the
  **default Offer**, the standard set of prices, and some customers have
  their own.
- The pricing page is a file in the marketing site, with each price typed in.
- A customer can see their own prices three ways: on the cloud portal's
  billing page, with `datumctl billing prices`, and by asking Patch. None of
  the three shows the public price list, or how the account's prices differ
  from it.
- Patch can work out what an amount of usage would cost, by doing the sums
  itself from the account's prices. datumctl has no estimate, and nothing
  prices a design at public prices before it's built.

The page and what we bill have already drifted. Checked on staging on
2026-12-01:

| On the pricing page | Billed today |
|---|---|
| Egress, ALB requests, compute | Yes. Egress is load balancer traffic only. Above 500 TB the page says "Contact us", and billing has a rate. |
| DNS | Priced, but not in the default Offer |
| Tunnels, internal data | Not measured yet |
| GSLB, Object Storage ("Soon") | Not launched |
| Public IPv4 (not on the page) | Yes |
| The assistant (on the page as always free) | On staging only. It won't be billed in production. |

## Goals

- A price is written once. The pricing page, the portal, datumctl and the
  assistant all show the same one.
- Everything a new customer is billed is in the public price list, where
  anyone can read it. A customer sees what they are billed.
- The pricing page's owners can change its wording, order, tooltips and
  badges themselves, in minutes, without changing a price.
- A price change reaches the pricing page without anyone editing the site.
- Prices can be read by programs, not only by people.
- A customer can find out what a design would cost before building it, with
  the working shown.

## Non-goals

- Changing how anything is billed, or what it costs.
- Taxes, credits and invoice totals. The price list shows rates and
  discounts.
- Contract terms and fees, which stay on the customer's billing page.
- Fees for colocation, power and bare metal. They're usually priced per
  contract and stay off the price list for now.
- Telling customers about a price change ahead of time. We do that by hand
  for now.

## Who it's for

**Someone comparing Datum before signing up** opens the pricing page. Every
price on it is what their first invoice would use.

**The pricing page's owners** want to reword the egress tooltip, move
Tunnels above Compute and mark Object Storage as "Soon". They do it in the
staff portal, check the preview and publish. The page shows it a few minutes
later.

**Finance** raises a price, the way they do today. The pricing page, the
portal, datumctl and the assistant all pick it up.

**A customer with negotiated prices** opens the portal's pricing page and
sees the public page's layout with their own rates, and the standard rate
beside any that differ.

**A developer in a terminal** checks what egress costs with
`datumctl billing prices`, then prices the usage they expect with
`datumctl billing estimate`.

**A customer asks Patch** what it would cost to run three instances behind a
load balancer taking 50 million requests a month. Patch lists what that's
billed for, including the parts they didn't mention, asks only for what
moves the bill, and gives a monthly figure with its assumptions.

**A customer asks Patch why a charge is what it is.** Patch can already show
the usage, the spend and the rate. Now it can show the working: how much
usage fell in each tier, and what each came to.

**A coding agent** designing something to deploy on Datum reads the price
list, sees what each kind of resource is billed for, and estimates the cost
before creating anything.

**A FinOps tool** pulls our public prices on a schedule, as it does from
other clouds.

## How it works

### One price list

The price list is organised the way the pricing page is: sections (Galactic
VPC, Hosted Resources), and items in each. An item is one of four kinds:

| Kind | Example | Its price |
|---|---|---|
| **Priced** | Egress, ALB requests, vCPU, public IPv4 | What we bill for it |
| **Announced** | Cross-region data, GSLB ("Soon") | Written in the list, because we don't bill it yet |
| **Free** | Ingress, datumctl, audit logs | "Free" or "Always free" |
| **Hidden** | A price we're trialling | What we bill for it. Left off the pricing page, and nowhere else. |

- A priced item always shows the current price. When the price changes, the
  item follows without an edit.
- An announced item is marked as not yet billed, so nobody, and no agent
  making an estimate, mistakes it for a charge.
- An item can say "Contact us" above an amount, as egress does above 500 TB.
  That's wording for the page. It doesn't change a price, a bill or an
  estimate (see
  [What's shown and what's billed](#whats-shown-and-whats-billed)).
- Hiding an item takes it off the pricing page and does nothing else. It
  stays in the public price list that datumctl, the API and the assistant
  read, marked as not on the page, and estimates price it. Nothing a new
  customer is billed is secret.
- A new price that the list neither shows nor hides is flagged to staff, so
  nothing is billed without being on the page by accident.
- Prices are written for people ("$1.00 per million requests", "$0.0504 per
  hour", "200 GB – 10 TB") and also given as exact amounts with their
  currency and unit, so every reader shows a price the same way and programs
  can do sums with it (see [The API](#the-api)).

Decided so far:

- **Public IPv4** is shown.
- **Egress above 500 TB** says "Contact us" on the page. It's still billed
  and estimated at the Offer's rate.
- **Egress** is load balancer traffic today. Galactic VPC traffic joins the
  same item when we start measuring it, and until then the item's tooltip
  says what's billed.
- **The assistant** won't be billed in production, so it stays on the page
  as always free. Staging prices its tokens for testing, and leaves them
  off the page.

### Public prices and your prices

The **public** price list shows the default Offer: what a new customer is
billed. Staff already choose it deliberately, and changing it is how prices
change for everyone, so the pricing page follows the same decision.

Discounts are given separately from prices. Each item has its standard
price and, beside it, any discount on it. "Free during the public beta" is a
discount on the default Offer, so a reader can show the standard price, the
discount, or the price after it. The pricing page shows standard prices with
a banner, as it does today.

A **signed-in customer** sees the same list with their own prices. Where
their rate differs from the standard one, they see both. Hiding applies to
the pricing page only: a customer always sees everything they're billed
for.

Prices belong to a billing account, and most organizations have one. With
one, its prices are simply the organization's prices: nothing names the
account or asks about it. With more than one, the portal, datumctl and the
assistant show each account's prices under its name, and let the customer
pick one. A reader sees only the accounts they have access to (see
[The API](#the-api)).

If the default Offer is ever unset, the public list keeps showing the last
prices it had, and staff are warned. The pricing page never goes blank.

### When prices change

A published Offer can't be edited, so a price change is always a new Offer,
and the public price list changes when that Offer becomes the default.

| What staff do | What the pricing page does |
|---|---|
| Edit a draft Offer | Nothing |
| Publish a new Offer | Nothing |
| Set the new Offer as the default | Shows the new prices within a few minutes |

That's the moment new customers start being billed the new prices, so the
page and the bill change together. Nobody edits the site.

- **Check first.** Before setting a new default, staff can preview the price
  list against the new Offer and see every item with the price it would
  show.
- **A price the list has never shown** stays off the page. It's flagged to
  staff until they add an item for it or hide it.
- **A price that goes away.** If the new Offer no longer has the price an
  item shows, the item comes off the page and is flagged to staff. The page
  never shows an item without its price, or a price we no longer bill.
- **Customers on the old Offer** keep seeing their own prices, which are the
  old ones until staff move them. The public page and their page can differ,
  and each is right for its reader.

### Editing the price list

The price list is edited in the staff portal, on a page beside Offers and
prices. There's no file to change and nothing to deploy.

| To change | In the editor |
|---|---|
| The order of sections and items | Drag them |
| Titles, descriptions, tooltips | Edit the text. Descriptions can have links. |
| A badge | Type it ("Soon"), or clear it |
| Which price an item shows | Pick it from the default Offer's prices |
| An item with no price | Add it as free, or as an announced price |
| "Contact us" above an amount | Set the amount. It changes what the page says, not what's billed. |
| Hiding a price | Tick it in the list of prices left off the page. It stays in the public price list. |

Nothing in the editor changes a price, a bill or an estimate. Tier ranges
and the way a rate is written come from the price, so they aren't typed.
The editor shows them as they'll appear, and the wording can be overridden
for one item.

Edits go to a **draft**. The editor previews the draft with real prices and
warns about anything missing one. **Publish** makes it live, and the pricing
page shows it within a few minutes.

Each publish is kept as a revision, with who made it and when. Staff can
look back through earlier revisions and restore one, which is how a mistake
is undone. Revisions are kept for a set time, then dropped.

The hero, the banner, the FAQ and the page's design stay in the marketing
site. The price list holds what the portal, datumctl and the assistant also
show.

### The API

The price list is available from the Datum API like any other resource, in
a form programs can read: every price, unit, tier and discount, and which
kinds of resource each price applies to.

- **datum.net** builds the pricing page from the public list.
- **The cloud portal** shows the list with the customer's own prices.
- **Anyone without an account** reads the public prices from a file the
  marketing site publishes beside the pricing page.

Who can read what:

| What | Who can read it |
|---|---|
| The public price list, and estimates at public prices | Anyone signed in. Anyone at all, through the published file. |
| A billing account's prices and discounts, the account's name, and estimates at its prices | People who can already read that billing account, and staff |

- Being signed in isn't enough to read an account's prices. It takes the
  access that already lets someone see the account's billing page.
- Someone without that access learns nothing about the account: not its
  rates, not its name, and not whether it exists.
- The public list holds nothing from any account. It has no negotiated
  rate, account name or organization in it.
- In an organization with several billing accounts, a reader sees only the
  ones they have access to. The rest aren't listed or counted.
- The portal, datumctl and the assistant all read as the person using them,
  so none of them can show more than that person could read directly.

Amounts are given the way usage and spend already are:

- **Currency.** Every price and every estimate names its currency. Prices
  are in US dollars today, and a customer's prices are in their billing
  account's currency. An estimate is in the currency of the prices it used,
  and never adds amounts in two currencies together.
- **Exact amounts.** For programs, a rate or an amount is a decimal written
  as text ("0.000014", "19590.00"), never a floating-point number, with the
  display form ("$19,590.00") beside it.
- **Rounding.** A rate is never rounded. An estimate prices usage the way
  an invoice line does: each tier is worked out exactly and rounded to the
  currency's smallest unit (the cent, for US dollars), half away from zero,
  and a percentage discount is taken off each tier as that percentage of its
  rounded amount, rounded the same way. A line is the sum of its tiers and
  the total the sum of its lines, so everything adds up.

### datumctl

`datumctl billing prices` exists today. It lists a billing account's own
prices, fees and discounts, picks the account with `--account` when an
organization has several, and narrows the list with `--search` and `--type`.
All of that stays. Two things are added:

- **`--public`** shows the public price list in place of the account's, laid
  out in the pricing page's sections and order.
- **The standard price** appears beside any of the account's rates that
  differ from it.

```sh
datumctl billing prices             # your prices, as today
datumctl billing prices --public    # the public price list
datumctl billing prices -o json     # for a script
```

```text
$ datumctl billing prices --public
Public prices in USD, before discounts and taxes

SECTION            ITEM           PRICE
Galactic VPC       Egress data    0 – 200 GB: Free
                                  200 GB – 10 TB: $0.05 per GB
                                  10 – 150 TB: $0.04 per GB
                                  150 TB+: $0.03 per GB
Hosted Resources   ALB requests   $1.00 per million
                   vCPU           $0.0504 per hour
                   Memory         $0.0162 per GiB per hour
                   Public IPv4    $0.005 per IP per hour

Egress above 500 TB a month: contact us for volume pricing.
Free during the public beta: 100% off usage until 1 February 2027.
```

datumctl gives every tier its rate, as the Offer has it. Where the page says
"Contact us", datumctl adds that as a note. A price hidden from the page is
listed too, marked as not on the page.

One command is new:

```sh
datumctl billing estimate --usage 'alb-requests=50M' --usage 'egress=800GB'
```

`estimate` prints a line per item with the quantity, the rate, any free
allowance and the amount, then the monthly total before and after discounts,
and what it assumed. It uses the account's prices, with `--account` as
`prices` has it, or the public ones with `--public`. When the Offer has no
price for part of the usage, it prints a subtotal and says so (see
[Estimates](#estimates)).

### The assistant

Patch already lists an account's prices and discounts, and works out what
an amount of usage would cost by doing the sums itself. What changes:

- **Public prices.** Patch can show the public price list, and how the
  customer's own prices compare with it. It asks which billing account only
  when the organization has more than one, as it does today.
- **Estimate a design.** From a description of what the customer wants to
  run, it works out what's billed, asks only about what moves the bill
  (traffic, hours, size), states every assumption, and gives a low, expected
  and high monthly figure. The sums are done for it, by the calculation
  datumctl uses, so the two always agree.
- **Explain a charge** with the working: the usage in each tier and what
  each came to.

Patch only reads, with the access of the person asking. It can't change a
customer's prices, or show prices that person couldn't read themselves.

Coding agents outside Datum, such as Claude Code, get the same through the
billing plugin, which already reads an account's prices.

### Estimates

An estimate applies an Offer's prices to the usage it's given, the same way
in datumctl and the assistant: the default Offer for public prices, the
account's own for a customer.

- Free allowances and tiers count across a whole billing account each month.
  An estimate for one new workload says so, because the allowance may
  already be used.
- An estimate isn't a quote. It's before tax and credits, and only as good
  as the usage it was given.
- **Usage the Offer has no price for** isn't guessed at. An announced item
  isn't billed yet, and a customer's Offer can leave an item out. The
  estimate prices the rest, lists what it couldn't price, and labels the
  figure "Subtotal", never "Total".
- **For programs**, an estimate says whether it's complete. An incomplete
  one has a subtotal and no total, and lists the usage it couldn't price. A
  program can't read a total that isn't one.

### What's shown and what's billed

Two things decide what a reader gets, and they're kept apart.

- **The Offer decides the price.** Which usage has a rate, and what the rate
  is, comes only from the Offer that applies. Bills and estimates use
  nothing else.
- **The price list decides what's shown**: the order, the wording, tooltips
  and badges, which prices are left off the page, and where the page says
  "Contact us".

So editing the price list can't change a bill or an estimate, for anyone.
The rule is the same for every item. Nothing is special to egress, DNS or
compute.

**"Contact us" on the page.** The page says "Contact us" for egress above
500 TB, because that's where a customer should talk to us about a better
rate. The default Offer still has a rate there, $0.03 per GB, and that's
what is billed and estimated when nothing else is agreed. For 600 TB of
egress in a month, at public prices:

```text
$ datumctl billing estimate --usage 'egress=600TB' --public

Estimate for one month at public prices in USD

ITEM          USAGE         RATE            AMOUNT
Egress data   200 GB        Free            $0.00
              9,800 GB      $0.05 per GB    $490.00
              140 TB        $0.04 per GB    $5,600.00
              450 TB        $0.03 per GB    $13,500.00

Total before discounts:   $19,590.00

Egress above 500 TB a month: contact us for volume pricing.
```

The total is complete, because the Offer prices all 600 TB. (A TB is
1,000 GB, as in the price tables; a TiB is 1,024 GiB.) The last line is the page's note, passed on.
Moving the "Contact us" amount, or removing it, changes that line and
nothing above it.

**A price hidden from the page** works the same way. It's in the default
Offer, so a new customer is billed for it, the public price list has it, and
a public estimate that includes it prices it. Hiding it changes the page and
nothing else.

**An agreed rate the page doesn't show.** Say Acme has agreed $0.04 per
vCPU per hour, where the public price is $0.0504. The agreed rate is in
Acme's own Offer. Acme runs three 2-vCPU instances all month, which is
4,380 vCPU hours:

```text
$ datumctl billing estimate --usage 'vcpu=4380h'

Estimate for one month at your prices in USD (organization acme)

ITEM   USAGE         RATE             STANDARD           AMOUNT
vCPU   4,380 hours   $0.04 per hour   $0.0504 per hour   $175.20

Total before discounts:   $175.20
```

```text
$ datumctl billing estimate --usage 'vcpu=4380h' --public

Estimate for one month at public prices in USD

ITEM   USAGE         RATE               AMOUNT
vCPU   4,380 hours   $0.0504 per hour   $220.75

Total before discounts:   $220.75
```

- Acme's estimate is complete and comes from Acme's own Offer. The public
  page plays no part in it.
- The pricing page, the public price list and a public estimate are built
  only from the default Offer. Acme's rate isn't in anything a public
  reader can get.
- An account's prices can be read only by people with access to that
  billing account, and by staff. Being signed in isn't enough (see
  [The API](#the-api)).
- It's the same when the agreed price is for something the public page
  doesn't list at all. Acme sees it and is estimated on it. Nobody else
  does.

## Rollout

1. **The price list**, on staging, showing what's billed today. Where
   today's page and billing disagree, the page changes and the charge
   doesn't: DNS shows as announced until it's billed. A change to a charge,
   such as adding DNS to the default Offer, is proposed separately.
2. **Read it**: `--public` and the standard price in
   `datumctl billing prices`, and public prices in the assistant.
3. **The pricing page and the portal** read the API, and the staff portal's
   editor ships, so the page's owners can change it from the day it stops
   being a file.
4. **Estimates**, in datumctl, the assistant and the billing plugin.

Each step is useful without the next.

## Open questions

- **Nearing a "Contact us" amount.** Should staff be told when an account is
  on course to pass one, so we can talk to them about a rate?
- **How long are revisions kept?** Long enough to undo a mistake noticed
  late. 90 days is a starting point.
- **Galactic VPC egress.** When it's measured, is it billed at the same
  rates and against the same free allowance as load balancer egress? If so
  it's one item on the page; if not, two.

## Implementation History

- 2026-12-01: Enhancement drafted.
- 2026-12-11: Estimates (step 4). The rounding question is answered: invoices
  are priced by OpenMeter's rating engine, which rounds each tier and takes
  the discount per tier, and estimates do the same, so for the same usage in
  one billing period, measured in each price's unit, the amounts agree. An
  invoice differs when usage does, since allowances and tiers count all of
  the account's usage, and when it splits a period's usage into more than
  one line, each line rounded on its own (up to half a cent per tier per
  line). An account's estimate uses the account's own prices, every one in
  full. An estimate at public prices uses the prices the public price list
  publishes: those its items show and its hidden prices. A price billed but
  not yet on the list, or a rate no item shows, is listed as unpriced with
  why, never guessed; staff are already alerted while the list is
  incomplete. Fixed fees are counted only when asked for. datumctl's tables
  differ in layout from the sketches above; their figures are the same.

## References

- [#173](https://github.com/milo-os/billing/issues/173): Pricing API: serve
  the pricing page from the catalog.
- [datum.net/pricing](https://datum.net/pricing).
- AWS: [price change
  notices](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/price-changes.html),
  and its [pricing calculator API and cost-estimating skill for coding
  agents](https://www.linkedin.com/posts/fredriktunvall_aws-finops-aiagents-share-7533225602477113346-7Szw/).
