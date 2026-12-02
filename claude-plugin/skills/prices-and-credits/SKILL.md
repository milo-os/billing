---
name: prices-and-credits
description: Use when someone asks what they will pay on Datum Cloud, what a service or unit costs on their account, what discount they get, how much credit they have left or when it expires, or wants to estimate a bill. Reads the account's own prices, discounts and credits with datumctl billing prices and datumctl billing credits.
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

2. **Credits.** Read the credit balance and each grant:

   ```sh
   datumctl billing credits
   ```

3. **What this period costs so far.** `datumctl billing usage` gives spend
   for the current billing cycle, already after discounts. A contract's fees
   are on `datumctl billing account` (see `contract`).

4. Answer the question asked. For an estimate, show the arithmetic and call
   it an estimate.

## Reading prices

- A usage price is a rate per unit, such as per GB or per request. It is
  flat or tiered, and can differ by a dimension such as region. Tiers count
  usage from the start of the billing period, so the rate for the next unit
  depends on what has been used already.
- A fee is an amount times a quantity, charged once or every interval.
- Prices are shown before the discount, with the discount as a percentage
  beside them. The discount comes off on the invoice.
- These are the account's own prices. They can differ from the list prices
  at https://www.datum.net/pricing, so quote the account's.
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
