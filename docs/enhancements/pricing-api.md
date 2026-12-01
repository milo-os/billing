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
  - [Usage that needs a quote](#usage-that-needs-a-quote)
- [Rollout](#rollout)
- [Open questions](#open-questions)
- [Implementation History](#implementation-history)
- [References](#references)

## Summary

The pricing page on datum.net is written by hand. Nothing connects a price on
it to the price we bill, and there's no way for a customer, a script or an
agent to ask what something costs.

This enhancement adds a **price list**: one list of what we sell and what
each thing costs, taken from the prices we bill. It's read three ways:

- **The API.** The pricing page is built from it, and the cloud portal shows
  a customer the same page with their own rates.
- **datumctl.** `datumctl billing prices` shows the price list, and
  `datumctl billing estimate` prices a month of usage.
- **The assistant.** Patch can answer "what does this cost?" and "what would
  this design cost me a month?".

The people who own the pricing page edit its wording and layout in the staff
portal, without touching a price.

Tracked in [#173](https://github.com/milo-os/billing/issues/173).

## What we have today

- Prices are in the billing catalog. Every new customer is put on the
  **default Offer**, the standard set of prices, and some customers have
  their own.
- The pricing page is a file in the marketing site, with each price typed in.
- A customer can see their own prices on the cloud portal's billing page.
  They can't see them in datumctl or ask Patch about them.
- Nobody can ask what a design would cost before building it.

The page and what we bill have already drifted. Checked on staging on
2026-12-01:

| On the pricing page | Billed today |
|---|---|
| Egress, ALB requests, compute | Yes. Egress is load balancer traffic only, and its tier sizes differ slightly from the page. |
| DNS | Priced, but not in the default Offer |
| Tunnels, internal data | Not measured yet |
| GSLB, Object Storage ("Soon") | Not launched |
| Public IPv4 (not on the page) | Yes |
| The assistant (on the page as always free) | On staging only. It won't be billed in production. |

## Goals

- A price is written once. The pricing page, the portal, datumctl and the
  assistant all show the same one.
- A visitor sees what a new customer is billed. A customer sees what they
  are billed.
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
usage and spend. Now it can give the rate, and the tier the usage fell in.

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
| **Hidden** | A price we're trialling | In the default Offer, but left off the public list |

- A priced item always shows the current price. When the price changes, the
  item follows without an edit.
- An announced item is marked as not yet billed, so nobody, and no agent
  making an estimate, mistakes it for a charge.
- An item can say "Contact us" above an amount, as egress does above 500 TB.
  The list gives no rate above it, to people or to programs (see
  [Usage that needs a quote](#usage-that-needs-a-quote)).
- A new price that the list neither shows nor hides is flagged to staff, so
  nothing is billed without being on the page by accident.
- Prices are written for people ("$1.00 per million requests", "$0.0504 per
  hour", "200 GB – 10 TB") and also given as plain numbers and units, so
  every reader shows a price the same way and programs can do sums with it.

Decided so far:

- **Public IPv4** is shown.
- **Egress above 500 TB** is "Contact us".
- **Egress** is load balancer traffic today. Galactic VPC traffic joins the
  same item when we start measuring it, and until then the item's tooltip
  says what's billed.
- **The assistant** won't be billed in production, so it stays on the page
  as always free. Staging prices its tokens for testing, and hides them.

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
their rate differs from the standard one, they see both. Hidden items apply
to the public list only: a customer always sees everything they're billed
for.

Prices belong to a billing account, and most organizations have one. With
one, its prices are simply the organization's prices: nothing names the
account or asks about it. With more than one, the portal, datumctl and the
assistant show each account's prices under its name, and let the customer
pick one.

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
| "Contact us" above an amount | Set the amount |
| Hiding a price | Tick it in the list of prices not shown |

Tier ranges and the way a rate is written come from the price, so they
aren't typed. The editor shows them as they'll appear, and the wording can
be overridden for one item.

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

The price list is available from the Datum API like any other resource, to
anyone signed in, in a form programs can read: every price, unit, tier and
discount, and which kinds of resource each price applies to.

- **datum.net** builds the pricing page from the public list.
- **The cloud portal** shows the list with the customer's own prices.
- **Anyone without an account** reads the same prices from a file the
  marketing site publishes beside the pricing page.

### datumctl

Two commands join `datumctl billing usage`.

```sh
datumctl billing prices             # your prices
datumctl billing prices --public    # the public price list
datumctl billing prices -o json     # for a script
```

```text
Prices for organization acme

SECTION            ITEM           PRICE                               YOURS
Galactic VPC       Egress data    0 – 200 GB       Free
                                  200 GB – 10 TB   $0.05 per GB       $0.04 per GB
                                  10 – 150 TB      $0.04 per GB       $0.03 per GB
                                  150 – 500 TB     $0.03 per GB
                                  500 TB+          Contact us
Hosted Resources   ALB requests   $1.00 per million
                   vCPU           $0.0504 per hour
                   Memory         $0.0162 per GiB per hour
                   Public IPv4    $0.005 per IP per hour

Free during the public beta: 100% off usage until 1 February 2027.
```

`YOURS` is filled in only where the customer's rate differs. An
organization with several billing accounts gets one table per account, or
one account's with `--billing-account`.

```sh
datumctl billing estimate --usage 'alb-requests=50M' --usage 'egress=800GB'
```

`estimate` prints a line per item with the quantity, the rate, any free
allowance and the amount, then the monthly total before and after discounts,
and what it assumed. When part of the usage has no price, it prints a
subtotal and says so (see
[Usage that needs a quote](#usage-that-needs-a-quote)).

### The assistant

Patch can:

- **Show prices**, the customer's own or the public ones. It asks which
  billing account only when the organization has more than one.
- **Estimate a design.** From a description of what the customer wants to
  run, it works out what's billed, asks only about what moves the bill
  (traffic, hours, size), states every assumption, and gives a low, expected
  and high monthly figure.
- **Explain a charge** with the rate and tier behind it.

Patch only reads. It can't change a customer's prices.

Coding agents outside Datum, such as Claude Code and Cursor, get the same
through the Datum Cloud plugin.

### Estimates

An estimate applies the price list to the usage it's given, the same way in
datumctl and the assistant.

- Free allowances and tiers count across a whole billing account each month.
  An estimate for one new workload says so, because the allowance may
  already be used.
- Announced prices are listed separately and left out of the total.
- An estimate isn't a quote. It's before tax and credits, and only as good
  as the usage it was given.

### Usage that needs a quote

Some usage has no price on the list: egress above 500 TB is "Contact us".
An estimate that reaches it can't give a total. Treating that usage as free
would be wrong, and so would carrying the last rate on, because we haven't
offered that rate. So the estimate prices what has a price, says how much
usage is left over, and doesn't call the result a total.

For 600 TB of egress in a month, at public prices and before discounts:

```text
$ datumctl billing estimate --usage 'egress=600TB' --public

Estimate for one month at public prices

ITEM          USAGE         RATE            AMOUNT
Egress data   200 GB        Free            $0.00
              9,800 GB      $0.05 per GB    $490.00
              140,000 GB    $0.04 per GB    $5,600.00
              350,000 GB    $0.03 per GB    $10,500.00
              100,000 GB    Contact us      Needs a quote

Subtotal for the first 500 TB:   $16,590.00
Not priced:                      100 TB of egress above 500 TB

This is a subtotal, not a total. Egress above 500 TB a month is priced by
agreement. Contact us for a rate.
```

- **In datumctl**, the last line is labelled "Subtotal", never "Total", and
  the unpriced usage is listed under it. The command still succeeds.
- **The assistant** says the same in words: the priced part, the usage that
  needs a quote, and that the figure isn't the whole bill. When only the
  high end of a low, expected and high estimate passes 500 TB, it gives the
  low and expected totals and a subtotal for the high one.
- **For programs**, an estimate says whether it's complete. An incomplete
  one has a subtotal and no total, and lists each item's unpriced usage with
  the amount it starts from. A program can't read a total that isn't one.
  The price list itself gives no rate above the amount, so a program doing
  its own sums has nothing to carry on with.
- **An account with an agreed rate** above 500 TB has that rate on its own
  price list, so its estimate is complete and has a total.

An estimate and a bill answer different questions. An account that does pass
500 TB in a month without an agreed rate isn't cut off, and the usage isn't
free: it's billed at the last priced tier's rate. The estimate doesn't
assume that, because it's what happens when nothing was agreed, not a price
we're offering.

## Rollout

1. **The price list**, matching today's pricing page, on staging. Close the
   gaps found above: DNS into the default Offer once it has a price, and
   egress tiers that match the page.
2. **Read it**: `datumctl billing prices`, and prices in the assistant.
3. **The pricing page and the portal** read the API, and the staff portal's
   editor ships, so the page's owners can change it from the day it stops
   being a file.
4. **Estimates**, in datumctl, the assistant and the Datum Cloud plugin.

Each step is useful without the next.

## Open questions

- **Nearing a "Contact us" amount.** Should staff be told when an account is
  on course to pass one, so a rate is agreed before the usage is billed?
- **How long are revisions kept?** Long enough to undo a mistake noticed
  late. 90 days is a starting point.
- **Galactic VPC egress.** When it's measured, is it billed at the same
  rates and against the same free allowance as load balancer egress? If so
  it's one item on the page; if not, two.

## Implementation History

- 2026-12-01: Enhancement drafted.

## References

- [#173](https://github.com/milo-os/billing/issues/173): Pricing API: serve
  the pricing page from the catalog.
- [datum.net/pricing](https://datum.net/pricing).
- AWS: [price change
  notices](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/price-changes.html),
  and its [pricing calculator API and cost-estimating skill for coding
  agents](https://www.linkedin.com/posts/fredriktunvall_aws-finops-aiagents-share-7533225602477113346-7Szw/).
