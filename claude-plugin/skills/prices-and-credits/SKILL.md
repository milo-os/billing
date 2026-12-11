---
name: prices-and-credits
description: Use when someone asks what they will pay on Datum Cloud, what a service or unit costs on their account or on Datum's public price list, how their prices compare with the standard ones, what discount they get, how much credit they have left or when it expires, or wants to estimate a bill. Reads the account's own prices, discounts and credits with datumctl billing prices and datumctl billing credits, and the public prices with datumctl billing prices --public.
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

5. Answer the question asked. For an estimate, show the arithmetic and call
   it an estimate.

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
