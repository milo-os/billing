---
name: contract
description: Use when someone asks what services they have with Datum Cloud or about their contract, such as how many racks and where, what each costs, when it renews or ends, or what happens after a term. Reads the services on the billing account with datumctl billing account.
---

# Services and contract

Besides usage, an account can have services it pays for each period or once,
such as racks, power, cross connects or support. Each has its own dates. An
account without any pays only for usage at its plan's prices.

## Steps

1. Read the account:

   ```sh
   datumctl billing account
   datumctl billing account -o json     # every field
   ```

   If datumctl doesn't know `billing`, run `datumctl plugin install billing`;
   if `account` is missing, run `datumctl plugin upgrade billing`. Pass
   `--org` or `--project` for another scope, and `--account` when the
   organization has several billing accounts.

2. If it shows no services and no contract, say so: the account is billed for
   usage only. Use `prices-and-credits` for what that costs.

3. Otherwise answer from what it shows, using the notes below. Give dates as
   dates, and amounts as shown.

## Reading services

- **Location** is the city the service is in. Group them by city when there
  are several.
- **Price** is for all of them each period, before any discount, with how it's
  made up, such as 2 × $1,000 / rack.
- **Renews** is when the next period starts. "starts" with a date means the
  customer doesn't have it yet. "charged once" never renews.
- **Ends** is the day it's gone, so its last day is the day before. Blank
  means it carries on until it's changed. One that was cancelled stays listed
  until the period it was billed for is over.

Each service has its own dates, so don't give one renewal or end date for the
whole account unless they're all the same. A change to how many or the price
shows straight away, and is billed from the next renewal.

## Reading a contract

Some accounts show a contract instead. Its summary says when it started, how
long the term is and what happens at the end: it renews for a set number of
months, carries on month to month, or stops. Its fees are listed under it.
Until it starts, the account is billed as before. Once it has stopped, the
account pays its plan's prices.

## Rules

- Services can't be added, changed or cancelled from the terminal or the
  portal. For that, the customer talks to their Datum contact or
  support@datum.net.
- Don't predict what a service will cost later. The account lists today's
  prices.
- Product codes (SKUs) are internal. If the JSON carries one, don't show or
  mention it; name a fee by its display name.
