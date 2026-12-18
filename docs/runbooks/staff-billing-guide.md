# Billing Guide for Staff

How to use billing in the staff portal: prices, offers and discounts,
and how to onboard a new customer, including one with an Offer of their own.

This guide is for staff, not engineers. Every amount in it is made up.

- [The pieces](#the-pieces)
- [Where to find things](#where-to-find-things)
- [Prices](#prices)
- [Offers](#offers)
- [Discounts](#discounts)
- [Putting an account on an offer](#putting-an-account-on-an-offer)
- [Onboarding a new customer](#onboarding-a-new-customer)
- [Setting up a customer's own Offer](#setting-up-a-customers-own-offer)
- [Previewing the next invoice](#previewing-the-next-invoice)
- [Changing a customer's own Offer](#changing-a-customers-own-offer)
- [Adding to an invoice](#adding-to-an-invoice)
- [What happens automatically](#what-happens-automatically)
- [What the customer sees](#what-the-customer-sees)
- [When something looks wrong](#when-something-looks-wrong)
- [Further reading](#further-reading)

## The pieces

| Term | What it means |
|---|---|
| **Billing account** | Who pays. Belongs to an organization, and its projects are billed to it. The customer creates it in the cloud portal when they sign up |
| **Price** (ServicePricing) | One price: a rate for a kind of usage, such as vCPU time, or a fixed fee, charged once or monthly. A price never changes once it exists. A new price is a new one, such as `compute-vcpu-v2` |
| **Offer** | A named bundle of prices, optionally with discounts. Every billing account is on exactly one Offer |
| **Default offer** | The Offer new billing accounts are put on automatically |
| **Customer's own Offer** | An Offer made for one account: fees agreed with them, and optionally usage at list or agreed rates |
| **Service** | A fee on an account's Offer, such as a rack or a dedicated server. Each has its own start, renewal and end dates |
| **Discount** | A percentage off, set on an Offer, for all of it or for some prices in it |
| **Payment terms** | Lets an account pay by invoice instead of card, with a number of days to pay |
| **Invoice day** | The day of the month, the 1st to the 28th, an account is invoiced on |
| **Invoice** | What the customer is asked to pay. Billing builds it on the account's invoice day, and it's issued through Stripe. You can add lines to it, or send a separate invoice |

## Where to find things

In the staff portal:

- **Customers → Billing Accounts** lists every billing account. Open one to
  see its overview: usage, invoices, projects, payment and offer. Beside it
  are the account's **Invoices** (the upcoming invoice, held and separate
  invoices, and every invoice sent), **Ledger**, **Offer** (each service and
  when it bills) and **Activity**. The **More** menu at the top has the
  billing changes you can make:
  - **Grant payment terms** (or **Change payment terms**, or **Review terms
    application** when the customer has applied);
  - **Switch offer**;
  - **Set up offer** (or **Change offer** once the account has its own, and
    **Edit draft offer** or **Edit draft change** while a draft is saved).
- **Customers → Billing Accounts → Applications** is the queue of payment
  terms applications, with a count of those waiting for a decision.
- **Customers → Billing Accounts → Held invoices** lists invoices billing
  held for review, across every account.
- **Service Catalog** lists the platform's services. A service's page has a
  **Pricing** card with its prices, every rate and tier.
- **Offers** is next to Service Catalog: use the switcher in the page title
  (breadcrumb) on Service Catalog to get there. Customers' own Offers are
  hidden from the list unless you click **Show customer offers**.

If an action is missing or saving fails with a permission error, ask in the
billing team's channel for the role you need.

## Prices

**List prices aren't created in the staff portal.** The platform's prices are
written by each service's team in that service's repository, and go live
after review, the same way the service's meters do. Staging and production
have separate prices. To add or change a list price, ask the service's owners.

You can see every price, read-only, on the service's **Pricing** card in
**Service Catalog**.

A price can't be edited once it exists. Changing a price means a new price
(for example `compute-vcpu-v2`) and then a new Offer that uses it (see
[Raising prices for everyone](#raising-prices-for-everyone)). Customers
already on the old Offer keep the old price until you move them.

The prices you *do* create are a customer's own: the fees on their Offer, and
their agreed rates. **Set up offer** creates those for you (see
[Setting up a customer's own Offer](#setting-up-a-customers-own-offer)).

## Offers

### Creating an Offer

1. Go to **Offers** and click **Create Offer**.
2. Give it an **ID**, such as `payg-v7` or `payg-example-co`. It can't be
   changed later. Lowercase letters, numbers and dashes only.
3. Give it a **Display name**, such as "Pay as you go".
4. Pick the **Service pricings** it includes. An Offer can have only one
   price for each kind of usage: you can't include `compute-vcpu-v1` and
   `compute-vcpu-v2` together.
5. Tick the **Charge types** the prices need: **Usage** for usage prices,
   **One-time** and **Recurring** for fees. Every price you picked must be
   covered by a ticked charge type, or the Offer won't publish properly.
6. Add any [discounts](#discounts).
7. Click **Create draft**.

A draft does nothing yet. You can change its prices, charge types and
discounts on its page under **Draft configuration**, then **Save draft**.

### Publishing an Offer

On the draft's page, click **Publish**. Publishing copies the prices and
discounts into the Offer as they are at that moment, and from then on they
can't change: only the display name can be edited. To change anything else,
create a new Offer.

Only published Offers can be assigned to accounts or set as the default.
Right after publishing, the page may say **Pending snapshot** for a few
seconds while the prices are copied in.

### Setting the default offer

On a published Offer's page, click **Set as default**. New billing accounts,
and any account without an Offer, are put on it automatically.

The confirmation has a checkbox, **Also move accounts currently on the
previous default to this Offer**. Tick it when the new Offer replaces the old
one for everyone. Leave it unticked to change only what new accounts get.

### Raising prices for everyone

1. Ask the service's owners for the new prices (see [Prices](#prices)).
2. Create a new Offer, such as `payg-v7`, with the new prices.
3. Publish it.
4. Set it as the default, with **Also move accounts…** ticked.

Accounts on their own Offers, such as those with negotiated discounts or
fees, aren't moved. Give them new Offers of their own if they should get
the new prices.

## Discounts

A discount is a whole-number percentage off, from 0 to 100, set on an Offer:

- **General discount** applies to every price in the Offer that doesn't have
  its own.
- **Per-service discounts** override the general discount for one price.
  Leave it empty to use the general discount.

The discount is taken off the whole charge for the month, after the rates are
applied. A customer who used $400 of vCPU with 25% off pays $300. The invoice
shows the list price, the discount on its own line, and what's left, so the
customer can see what they saved.

Discounts are set while the Offer is a draft and are fixed once it's
published.

### Giving one customer a discount

1. Create an Offer for them with the same prices as the default offer. Name
   it after them, such as `payg-v7-example-co`.
2. Set the discount, for example 15% general.
3. Publish it.
4. On their billing account, use **Switch offer** to move them onto it.

The discount applies from now: their next invoice reflects it.

### Ending a discount

Discounts don't expire on their own. To end one, switch the account back to
the default offer (or to another Offer). If a discount is meant to last a set
time, put a reminder in your calendar to switch the account back.

### Discounts on a customer's own Offer

On a customer's own Offer, each fee and each kind of usage from the price
list has its own **% off** (see
[Setting up a customer's own Offer](#setting-up-a-customers-own-offer)).

## Putting an account on an offer

On the billing account, open **More → Switch offer**, pick a published
Offer and click **Switch**. The account moves straight away: what it uses
from now is billed at the new Offer's prices, and its next invoice reflects
the change.

Tiered prices carry on from what the account has already used this month.
If a price is free for the first 200 GB and the account used 150 GB before
the switch, only 50 GB more are free after it. The account doesn't get a
second free allowance by switching mid-month. Usage that reaches billing
after the switch but happened before it is billed at the old Offer's prices
and doesn't count towards the new Offer's tiers.

The list shows published Offers only, and leaves out other customers' own
Offers, which belong to one account each.

To change a customer's own Offer, use **Change offer** instead (see
[Changing a customer's own Offer](#changing-a-customers-own-offer)).

**Switch offer** always moves the account straight away. The staff portal
sets a later day only for a customer's own Offer (see
[Applies from](#applies-from)). To move an account onto another Offer from a
date, ask the billing team: they set `nextOffer` on its billing entitlement.
While a move is waiting, the account's Offer page says when it happens, with
**Cancel change** to keep the account where it is.

## Onboarding a new customer

Every customer starts the same way: they sign up in the cloud portal, create
their organization, add their contact details and create a billing account.
The billing account is put on the default offer automatically, and their
projects are billed to it. What happens next depends on how they pay.

### Customers who pay by card

Nothing to do. They add a card in the cloud portal, and each month's invoice
is charged to the card automatically.

### Customers who pay by invoice

The customer creates their billing account but doesn't add a card. Then
either:

- **You grant payment terms directly**, for example after a sales call. On
  the billing account, open **More → Grant payment terms**.
- **They apply in the cloud portal**, and you review the application under
  **Applications**. The review page shows what they asked for, their fraud check,
  their situation in their own words and the account's current terms.
  **Approve** grants the terms. **Decline** asks for a reason, a message to
  the customer and internal notes the customer never sees. If the account
  already has terms with no end date, **Approve** is greyed out: give those
  terms an end date first.

The payment terms form asks for:

| Field | What to enter |
|---|---|
| **Net days** | Days after the invoice date that payment is due, such as 30 |
| **Accounts payable email** | Where the customer wants invoices sent |
| **PO number** | The customer's purchase order number, if they have one. Printed on every invoice |
| **Agreement reference** | A signed MSA or order form, if there is one. Otherwise our standard terms apply. Printed on every invoice |
| **Start date** | Leave empty to start now |
| **End date** | Leave empty for terms with no fixed end |
| **Reason (internal)** | Why the terms were granted. Never shown to the customer |

Once the terms are active, the account's header says **Billed by invoice**.
Each month an invoice is emailed to the customer, payable within the net
days, by bank transfer.

To change the terms later, use **More → Change payment terms**. To stop
them, use **End** (or **Withdraw**, for terms that haven't started) on the
Payment card. The account then needs a card to keep using paid services.

Only one set of terms can be active at a time: end the current terms before
granting new ones that overlap.

### Customers with their own Offer

A customer with their own Offer, such as a bare metal customer, has agreed
fees and a day they start. Usually they pay by invoice. Here's the whole
flow, using a made-up customer, Example Co:

| | Agreed |
|---|---|
| Setup fee | $2,000, once |
| Dedicated servers | 4 at $800 each a month, billed in advance |
| Cross connects | 2 ports at $120 a port a month (list price $150), billed in advance |
| Usage | Billed at list prices |
| Start | 1 December |
| Payment | Net 30, PO 4500012345 |

1. **The customer signs up** and creates their billing account in the cloud
   portal, as above. You need their billing account before you can do
   anything else.
2. **Grant payment terms**, with the PO number and agreement reference from
   the agreement (see [Customers who pay by invoice](#customers-who-pay-by-invoice)).
3. **Set up their Offer**, with its fees, what it bills from the price list,
   and 1 December as the day it applies from (see
   [Setting up a customer's own Offer](#setting-up-a-customers-own-offer)).
   Check the **Summary** against what was agreed: $3,440 a month, plus the
   $2,000 setup fee, before discounts and tax.
4. **Publish it.** Until 1 December the account's Offer page says when it
   moves onto its own Offer, and it's billed as before.
5. **On 1 December, the account moves onto its Offer on its own.** A new
   account is invoiced on the day of the month it first uses anything, here
   the 1st. Its first invoice, dated 1 December, bills the setup fee and
   December's fees in advance: $2,000 + $3,200 + $240 = **$5,440**, before
   tax. You don't send it. If billing holds it for review, it's under
   **Held invoices**: check it, then **Review and release**.
6. **Check the first invoice** on the account's **Invoices** page.

After that, Example Co is invoiced on the 1st of each month: $3,440 for that
month's fees, plus the previous month's usage.

An existing customer can move onto their own Offer the same way. Until the
day it applies from they're billed as before, on their old Offer. From then,
their usage is priced on the new Offer and its fees start. Their invoice day
doesn't change. A fee that starts on another day renews on its own date,
unless you set it to renew on the invoice day (see
[A recurring fee's dates](#a-recurring-fees-dates)).

## Setting up a customer's own Offer

On the billing account, open **More → Set up offer**. The page has the
Offer's own fees, what it bills from the price list, the day it applies
from, and a summary.

### Offer fees

Anything that isn't on the price list, such as a manual product, one-off work
or a negotiated price. Each fee is its own invoice line. The page starts with
none: click **Add fee** for each. An Offer can have up to 20 fees, counting
those from the price list.

| Field | What to enter |
|---|---|
| **Name** | What the invoice calls it, such as "Setup fee" or "Dedicated server" |
| **Amount (USD)** | The price of one for one period, such as `800` or `800.00` |
| **Quantity** | How many, from 1 to 10,000. Four servers at $800 is one fee with quantity 4, charged $3,200 |
| **Charged** | **Once** or **Recurring** |
| **Every** | For a recurring fee: **Month**, **Quarter** or **Year** |
| **Billed** | For a recurring fee: **In arrears** (the default) or **In advance**. See [How fees are billed](#how-fees-are-billed) |
| **Renewals** | For a recurring fee: how many periods it's charged for, counted from its start. 36 monthly is three years. Leave it blank for a fee with no end |
| **Per** | Optional unit the amount is per, such as `port` or `kW`. Only a label: the invoice then reads "Cross connect: 2 port × $120.00" instead of "Cross connect × 2" |
| **SKU** | Optional product code finance knows the fee by, such as `DC-CAB-01`. It's for our tracking and reporting only: customers never see it, and invoices show only the name. A fee picked from the price list keeps the list fee's SKU |
| **Tax code** | Optional: Stripe's tax code for what the fee sells, such as `txcd_20030000`. Leave it empty for the account's default. Tick **Not taxable** for a fee that isn't taxed |
| **Service** | Optional. Pick one only if the fee is for a particular service. Setup, support and rack fees usually aren't |

### A recurring fee's dates

On an account billing builds invoices for, each recurring fee has its own
dates, under **Dates**:

- **Starts**: the day the customer gets it, in UTC. It can be up to a year
  ago. Left empty, it starts with the Offer, on the day it applies from. A
  fee that started in the past is billed for everything since then on the
  account's next invoice.
- **Renews on**: **The day it starts**, **The invoice day**, or **Another
  date**, the day its **First full period** starts, the 1st to the 28th. The
  days before its first full period, or before the next invoice day, are
  charged at the daily rate. A fee starting on the 29th to the 31st renews
  on the 1st.
- **Last day**: the last day the customer has it. It's billed to the end of
  the period that day is in, with no refund. Leave it blank for no end. A fee
  can have a last day or **Renewals**, not both.

A one-time fee has a **Supply date** instead: tick **Choose the dates** to
give the day the work is done, such as an install date. It's shown on the
invoice line, and the fee goes on the first invoice on or after it.
Unticked, the fee goes on the next invoice.

### How fees are billed

Each fee is billed on the account's invoice day, for the periods it has
then:

- **In advance** invoices a period ahead: each invoice bills every period
  that starts before the next invoice day, as is usual for rent-like charges
  such as rack space or servers.
- **In arrears** invoices a period once it has ended, on the same invoice as
  that period's usage.
- **Quarterly** and **yearly** fees renew every 3 or 12 months from their
  own start. A yearly fee billed in advance is charged for the whole year at
  once, ahead of each year.
- A fee with **renewals** stops after its last period: billed in advance, its
  last charge is at the start of its last period; in arrears, at its end. It
  stops on its own: you don't need to change the Offer.

For example, a $600 quarterly audit with 2 renewals, billed in arrears,
starting 1 January on an account invoiced on the 1st, is charged $600 on
1 April and $600 on 1 July, and then never again.

### Price list

What the Offer bills from the platform's prices: usage, and any fees the
platform lists, such as a server type or a cross connect. A new Offer starts
with nothing ticked. **Include everything in the default offer** ticks every
price in the default offer, at list price, without its discounts. If nothing
for usage is ticked, the summary warns that the account's usage will be free
under the Offer.

For each row you tick:

- **Billed** and **Renewals**, for a fee: as for an Offer fee (see
  [How fees are billed](#how-fees-are-billed)). How often it's charged comes
  from the price list. A fee's **Dates** work as for an Offer fee too.
- **Qty**, for a fee: how many. **Add another** adds the same fee again, for
  more of it that starts or is priced differently. For more on the same
  dates, change the quantity.
- **% off**: a discount on that row.
- **Customer price**, or **Customer rates** for usage: the customer's agreed
  price, if it differs from the list price. Leave it empty to bill the list
  price.

When you enter a customer price, the page creates a price of their own,
linked to the list price, so the list price is always shown beside it, on
this page and on the account's Offer page.

Use **% off** when the customer should see list prices with a discount on
their invoices. Use a customer price when the agreed price should appear as
the price itself.

Where a service has several versions of a usage price, they're listed newest
first. Pick the one the Offer should use.

### Applies from

The day usage starts being priced on the Offer, in UTC, and fees without
dates of their own start. Leave it empty for today, and the account moves
onto the Offer as soon as it's published. A later day can be up to a year
ahead. On an account billing builds invoices for, it can also be in the past,
back to the start of the current billing period: usage before that has been
invoiced.

### Summary

The summary on the right adds it all up as you type: the fees, and the usage
billed, with what the fees come to each month, quarter or year, before
discounts and tax, plus any usage.

Click **Save as draft** to finish later. Nothing is billed from a draft: the
account's overview shows it as **Draft offer**, with **Publish**,
**Discard** and, on an account billing builds invoices for, **Preview next
invoice**.

Click **Publish** to save it for real. The portal creates the Offer's prices
and the Offer, and moves the account onto it on the day it applies from. The
account's overview then shows an **Offer** card with its fees, and its
**Offer** page lists each service and when it bills.

## Previewing the next invoice

**Preview next invoice**, on the account's Offer page (and at the top of
its overview, for an account on its own Offer), shows the account's next
invoice as billing has it now. Nothing is sent to the customer.

It shows each line with its quantity, unit price, the dates it's for and any
discount, including lines staff have added and usage so far, at the prices it
has now. When the tax is worked out, it shows **Total before tax**, **Tax**
and **Total**. If the customer owes something from an earlier invoice, or has
credit, it shows that and the **Amount due**.

To see the invoice exactly as Stripe would make it, click **Open as a Stripe
draft**, then **Open the Stripe draft**. It opens a draft invoice in the
Stripe dashboard (you need Stripe access). The draft is never finalized or
sent, and it's deleted after a day. Don't send, charge or finalize it there.

To check a draft Offer before publishing it, click **Preview next invoice**
on its **Draft offer** (or **Draft fee change**) card. That shows the next
invoice as if the draft were published from the day it applies from, with
usage so far. Nothing is published or sent.

A new account has no upcoming invoice until it first uses something, a
service or usage, so there's nothing to preview yet: check the fees in the
summary instead.

The account's **Invoices** page shows the same invoice as the **Upcoming
invoice**, with the day it goes out. Only staff can see it until then.

If the preview is wrong, change the Offer before the invoice date (see
[Changing a customer's own Offer](#changing-a-customers-own-offer)), or
change your lines on the upcoming invoice (see
[Adding to an invoice](#adding-to-an-invoice)).

## Changing a customer's own Offer

On the billing account, open **More → Change offer**, or click **Change
offer** on the overview's Offer card, or **Change services** on the Offer
page. The same page opens, filled in with the Offer as it is. Change the
fees, quantities, dates, price list rows, discounts or customer prices, then
click **Publish**, or **Save as draft** to finish later.

- **Each fee changes from its next renewal**, so a period that has started
  is billed as agreed. If its next period was already invoiced in advance,
  the next invoice bills or credits the difference for that whole period.
  How often a fee is charged, and whether in advance or in arrears, change
  the same way.
- **A fee you add starts on the day the change applies from**, today unless
  you pick one, or on its own **Starts** date.
- **More of something is a new fee.** A customer with two racks who takes a
  third on the 10th gets a third rack fee starting on the 10th, billed and
  renewed on its own dates. The first two aren't touched.
- **A fee's start and renewal can't be changed** once it's published. To
  move it, give it a last day, and add a new fee that starts the day after
  its last billed period.
- **To end a fee**, give it a **Last day**. It's billed to the end of that
  period, with no refund. If the period after it was already invoiced, the
  next invoice credits it.
- **One-time fees aren't charged again.** A change leaves out the one-time
  fees the Offer already has. You can add a new one, such as an install, and
  it goes on the next invoice, or the first on or after its supply date.

**Applies from** works as when setting up (see [Applies from](#applies-from)):
it's when usage moves to the new prices and fees you add start. Until then,
the Offer page says **The offer changes on** that day, with **Edit change**
and **Cancel change**. The upcoming invoice already shows the change.

Each change publishes a new version of the customer's Offer. The Offer page
can show the versions before it. Don't edit or reuse a customer's Offers
directly.

## Adding to an invoice

On an account billing builds invoices for, the **Invoices** page has:

- **Upcoming invoice**: the account's next invoice, which billing keeps up
  to date until its day. Click **Add line** to put a one-off line on it, such
  as remote hands or a cross connect install. Pick an item from the price
  list or type a custom one, with its quantity, price, tax code, discount
  and a note for staff, which the customer never sees. Your lines go out
  with everything else on the invoice's day. You can change or remove them
  until then.
- **Separate invoices**: invoices you send yourself, apart from the
  account's usual one. **New invoice** starts one with your own lines.
  **Invoice services now** invoices services straight away, such as a
  large order: it bills each service's next period that hasn't been
  invoiced, and once it's sent, the account's next invoice skips it. Click
  **Review and send** to send it. Until then you can **Discard** it.
- **Held invoices**: invoices billing didn't send because they look wrong,
  such as a large first invoice or a big change in usage. They keep up to
  date until you release them. Check one, fix what's wrong, then **Review
  and release**.

**Change invoice day**, on the Upcoming invoice card, moves the day of the
month the account is invoiced on, as an exception. Its services keep their
own renewal dates, and the dialog shows when the next invoices go out.

## What happens automatically

For an account billing builds invoices for:

| When | What happens | Who does it |
|---|---|---|
| A customer creates a billing account | It's put on the default offer, and their projects are billed to it | Billing |
| The account first uses anything, a service or usage | If it has no invoice day yet, it's set to that day of the month (the 29th to 31st become the 1st), and its upcoming invoice starts | Billing |
| You publish a customer's own Offer | Its prices and Offer are created, and the account moves onto it, straight away or on the day it applies from | Staff portal |
| Until that day | The account is billed as before. The upcoming invoice already shows the change | Billing |
| The day it applies from | The account moves onto the Offer | Billing |
| Until each invoice day | The upcoming invoice is kept up to date as services, usage and the Offer change. Lines staff add stay on it | Billing |
| Each invoice day | The invoice is built a last time: fees billed in advance for periods starting before the next invoice day, fees billed in arrears for periods that have ended, usage since the last invoice, one-time fees and staff lines, with discounts applied. Quarterly and yearly fees only when they renew | Billing |
| Before it goes out | The invoice is checked. One that looks wrong is held for staff, and support is emailed. One with nothing on it isn't sent | Billing |
| An invoice is sent | The invoicing provider writes it to Stripe, which issues it and works out the tax. Card accounts are charged. Invoice accounts are emailed the invoice, payable within their net days | Invoicing provider and Stripe |
| A fee's last period ends | It's not charged again | Billing |
| You change a customer's own Offer | Each fee changes from its next renewal. Fees you add start on the day the change applies from, unless they have dates of their own | Billing |
| An invoice is voided | What it billed is owed again, and goes on the account's next invoice | Billing |

You don't build or send the account's usual invoice yourself. You can add
lines to it, or send a separate invoice (see
[Adding to an invoice](#adding-to-an-invoice)).

## What the customer sees

In the cloud portal, on their billing pages:

- **Services**: each fee on their Offer, grouped by where it is, with its
  price and when it renews, starts or ends, or that it's charged once.
  Prices are shown before discounts and taxes. `datumctl billing account`
  lists them too.
- **Pricing**: the rate they pay for each kind of usage, with their
  discounts.
- **Payment terms**: net days, PO number and agreement reference.
- **Usage**: grouped by the account's billing periods, from its invoice day.

They don't see the upcoming invoice. Each invoice is emailed to them and
listed in the cloud portal once it's sent. On an invoice:

- each fee is a line, named with its quantity, and with the dates it's for;
- a fee at a location says its city, such as "Colocation Rack · Dallas";
- a discount is its own line, after the list price;
- a customer price appears as the price itself;
- the PO number and agreement reference are printed on it.

Customers don't see Offer names, list prices behind their customer prices,
the lines you're still preparing, or your internal notes and reasons.

## When something looks wrong

| What you see | What it means |
|---|---|
| **Set up offer** is greyed out | The page hasn't loaded the account's billing entitlement yet, or couldn't. Try again in a minute. If it stays greyed out, ask the billing team |
| "The day it applies from has passed, and the account may have been invoiced for it" | A draft's day is earlier than billing takes now. Edit the draft and pick another |
| "The day it applies from is too far ahead" | A draft's day is more than a year ahead. Edit the draft and pick another |
| "the account switches to invoices billing builds on …; change it from then" | The account's Offer can't change until that day. Make the change from then |
| The Offer page says "Billing can't move it yet: …" | The account is due to move onto another Offer and can't, for example because it was retired. It stays on the Offer it has. Fix what the message says, or **Cancel change**, or ask the billing team |
| The upcoming invoice says "Billing hasn't started the next invoice yet." | The account hasn't used anything yet, so it has no invoice day. It starts when the account does |
| The preview says the invoice has nothing on it | Nothing new is due by then. An invoice with nothing on it isn't sent |
| An invoice is under **Held invoices** | It failed one of billing's checks, such as a large first invoice or a big change in usage. Check it, then **Review and release** |
| A published Offer has no **Published at** date after a few minutes | Its charge types probably don't cover every price in it. Create a new Offer with the right charge types |
| A customer says their invoice is wrong | Compare it with the account's Offer page and a preview, then ask the billing team. Don't edit anything in Stripe or OpenMeter |

## Further reading

For the detail behind this guide:

- [Billing builds its own invoices](../enhancements/billing-built-invoices.md)
- [Offer discounts](../enhancements/offer-discounts.md)
- [Invoicing](../enhancements/invoicing.md)
- [Billing arrangements (payment terms)](../enhancements/billing-arrangements.md)
