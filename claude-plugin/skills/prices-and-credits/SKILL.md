---
name: prices-and-credits
description: Use when someone asks what they will pay on Datum Cloud, what a service or unit costs on their account or on Datum's public price list, how their prices compare with the standard ones, what discount they get, how much credit they have left or when it expires, or wants to estimate a bill or a month of usage. Reads the account's own prices, discounts and credits with datumctl billing prices and datumctl billing credits, the public prices with datumctl billing prices --public, and estimates a month's cost with datumctl billing estimate.
---

# What will I pay

A bill is the account's usage at its own prices, less its discounts, plus
any contract fees, less credits, plus tax. Read each part; don't assume the
public price list applies.

## Steps

1. **Prices and discounts.** List every price on the account's plan:

   ```sh
   datumctl billing prices
   datumctl billing prices -o json
   ```

   If datumctl doesn't know `billing`, run `datumctl plugin install billing`;
   if `prices` is missing, run `datumctl plugin upgrade billing`. Pass
   `--org` or `--project` for another scope, and `--account` when the
   organization has several billing accounts.

   Where one of the account's rates or fees differs from Datum's public
   price for the same item, the table's `STANDARD` column (`standard` in
   JSON) gives the public price. When every price that has a public price
   matches it, the table ends with "Your prices are the standard prices."

2. **Public prices.** For what a new customer pays, or when the account's
   prices aren't published or can't be read, list Datum's public price list:

   ```sh
   datumctl billing prices --public
   datumctl billing prices --public --search egress -o json
   ```

   It needs no organization, project or billing account. If `--public` is
   unknown, run `datumctl plugin upgrade billing`.

3. **Credits.** Read the credit balance and each grant:

   ```sh
   datumctl billing credits
   ```

4. **What this period costs so far.** `datumctl billing usage` gives spend
   for the current billing cycle, already after discounts. A contract's fees
   are on `datumctl billing account` (see `contract`).

5. **An estimate for a month.** For "what would a month of this cost", a
   design, or "if I used N of something", run:

   ```sh
   datumctl billing estimate --usage 'egress=800GB' --usage 'vcpu=4380h'
   datumctl billing estimate --usage 'memory[region=eu]=730h' -o json
   datumctl billing estimate --usage 'egress=600TB' --public
   ```

   Name each kind of usage by its price list item (its key, the `item`
   field of `datumctl billing prices --public -o json`, or its title), its
   meter, or its price's name; a free or announced item counts only with
   `--public`. Give the quantity in the price's unit: data units work as
   the price tables count them (a TB is 1,000 GB, a TiB 1,024 GiB). For a price over time, a
   time unit means the thing times hours: `4380h` of a per-second vCPU price
   is 4,380 vCPU-hours, six vCPUs running a 730-hour month, so for three
   2-vCPU instances give `4380h`, never `730h`. K, M, B and T, in capitals,
   work for counts (`50M`). Where a rate depends on a dimension such as
   region or model, name the value in brackets. The account's prices apply,
   with the standard public price beside any that differ, unless `--public`
   is passed, which uses Datum's public prices (say so when quoting them).

   If datumctl says `estimate` is unknown, run
   `datumctl plugin upgrade billing`. If it's still unknown, the command
   isn't released yet: work the figure out from `datumctl billing prices`,
   tier by tier, and say it was worked out by hand.

   Don't do the arithmetic yourself. The command splits usage into tiers,
   applies free allowances and discounts, and rounds each tier the way the
   invoice does; usage of the same rate is added together, so it shares one
   allowance. Fixed fees are left out unless `--include-fees` is passed: use
   it only when asked what the whole month comes to.

   If `complete` is false, the figure is a subtotal, never a total: give the
   subtotal, list what it couldn't price and why, and don't call it a total.
   Pass on the notes as they are: how it rounds, where an invoice can
   differ, and that it is before tax and credits and isn't a quote.

6. Answer the question asked. For an estimate, show the working and call it
   an estimate.

## Reading prices

- A usage price is a rate per unit, such as per GB or per request. It is
  flat or tiered, and can differ by a dimension such as region. Tiers count
  usage from the start of the billing period, so the rate for the next unit
  depends on what has been used already.
- A fee is an amount times a quantity, charged once or every interval.
- Prices are shown before the discount, with the discount as a percentage
  beside them. The discount comes off on the invoice.
- Lead with the account's own price. Where a price has a standard price,
  give it after, labelled as the standard public price. It can be higher or
  lower than the account's (an older plan, or negotiated prices); say so
  neutrally, don't advise switching, and point to support for a plan change.
  A contract's fees and a discount alone never have a standard price.
- Quote a public price only labelled as Datum's public price, never as the
  account's. When the account's prices aren't published, give the public
  price from `--public` and say it is the public price, not their account's.
- Never quote prices from memory or from datum.net/pricing.
- On the public list, announced items aren't billed yet, prices under `Not on
  the page` are billed though the pricing page leaves them off, and a
  "contact us" note is the pricing page's threshold: usage above it is still
  billed at the listed rate. Public prices are before any discount too; quote
  the price and don't promise a discount.
- A meter with no price on the plan has no usage charge. That doesn't make
  it free: a fee may cover it.

## Reading credits

- Credit belongs to one billing account and pays only for projects billed
  to it.
- The grant that expires first is used first. Credit left when a grant
  expires is lost, so mention a grant that expires soon.
- Between invoices the balance is an estimate. What is deducted is fixed
  when the invoice is issued.
- Usage beyond the credit is charged to the account's payment method or
  invoice terms as usual.

## Rules

- Quote amounts as shown. Never estimate tax, and say an estimate leaves it
  out.
- For usage they haven't had yet, multiply by the account's rate and take
  off its discount, and say tiered prices can change the result.
- Product codes (SKUs) are internal. If the JSON carries one, don't show or
  mention it; name a price by its display name.
- Prices, discounts and credits can't be changed from the terminal. A
  different plan or more credit comes from Datum: support@datum.net.
