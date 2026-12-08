---
name: contract
description: Use when someone asks about their Datum Cloud contract, such as its fixed fees, what day it bills on, how long the term is, when it renews or ends, or what happens after the term. Reads the contract on the billing account with datumctl billing account.
---

# Contract terms

An account with a contract pays fixed fees, with or without usage on top. An
account without one pays only for usage at its plan's prices.

## Steps

1. Read the account:

   ```sh
   datumctl billing account
   datumctl billing account -o json     # every contract field
   ```

   If datumctl doesn't know `billing`, run `datumctl plugin install billing`;
   if `account` is missing, run `datumctl plugin upgrade billing`. Pass
   `--org` or `--project` for another scope, and `--account` when the
   organization has several billing accounts.

2. If it shows no contract, say so: the account is billed for usage only.
   Use `prices-and-credits` for what that costs.

3. Otherwise answer from the contract, using the notes below. Give dates as
   dates, and amounts as shown.

## Reading a contract

**Start and billing day.** The contract bills on one day of the month; a
month shorter than that bills on its last day. It is either the day the
contract started, so every period is whole, or another day (the account's
invoice day, or one agreed for the contract), so the first period runs from
the start to the next billing date and is prorated. On another day,
quarterly fees bill in January, April, July and October, and annual fees in
January.

**Fees.** Each fee is charged its amount times its quantity, sometimes per a
unit such as a port.

- A one-time fee is charged once, when the contract starts. After a contract
  is amended, one-time fees already charged are no longer listed.
- A recurring fee is charged every interval: monthly, quarterly or annual.
  It is invoiced in advance, at the start of each period, or in arrears, at
  the end with that period's usage.
- A fee with a number of periods stops after them, on the date shown.
- Fees are listed before discounts. Any discount is listed separately as a
  percentage.

**Usage.** The contract says whether usage is billed on top of the fees, at
the account's own prices.

**Term.** A contract may have no term. When it has one:

| Field | Meaning |
| --- | --- |
| Length | The first term, in months. |
| At the end | Renew for a set number of months, carry on month to month, or stop. |
| Where it is now | In term, month to month, or stopped. |
| Current term ends | When this term ends. Month to month, when the last term ended. |
| Renewals | How many times it has renewed so far. |
| Stops at | Set when the contract is due to stop. |

So "when does it renew" is the current term's end when the contract is set
to renew, and "when does it end" is the stop date, or the term's end when it
is set to stop. A contract set to go month to month keeps billing after its
term ends until someone stops it.

## Rules

- A contract can't be changed from the terminal or the portal. To renew
  early, change fees or stop a contract, the customer talks to their Datum
  contact or support@datum.net.
- Don't predict what a renewal will cost. The contract lists today's fees,
  not the next term's.
- Product codes (SKUs) are internal. If the JSON carries one, don't show or
  mention it; name a fee by its display name.
