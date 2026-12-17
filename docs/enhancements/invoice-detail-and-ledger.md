---
status: provisional
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Invoice Detail and the Account Ledger

- [Summary](#summary)
- [What we have today](#what-we-have-today)
- [Gaps](#gaps)
- [Design](#design)
  - [Invoice amounts and dates](#invoice-amounts-and-dates)
  - [Invoice lines](#invoice-lines)
  - [Tax breakdown](#tax-breakdown)
  - [Payments](#payments)
  - [Tax on contract fees](#tax-on-contract-fees)
  - [The ledger](#the-ledger)
  - [Who writes what](#who-writes-what)
- [Alternatives considered](#alternatives-considered)
- [Rollout](#rollout)
- [Testing](#testing)
- [Out of scope](#out-of-scope)
- [Open questions](#open-questions)

## Summary

Staff can't answer "what does this account owe, and why" from Milo. An
`Invoice` holds a total and what's left to pay, and nothing about what was
on it, what tax was charged, or how it was paid. The only dated record of
money moving is the billing activity feed.

This enhancement adds that detail to `Invoice`, adds tax to the contract
fees on `BillingAccount`, and adds a `BillingAccountLedger`: every invoice,
payment, credit, credit note, refund, chargeback, change to the customer's
balance and void on an account in date order, with the balance after each
one, and what's owed split by how overdue it is. The staff portal's Ledger and Contract pages read them
(mockups: staff-portal `docs/design/billing-account-ledger.pen`).

Nothing here is new data. The invoice writer already has all of it, and
most of it is already on stripe-provider's `StripeInvoice`.

## What we have today

`Invoice.status` has `phase`, `currencyCode`, `total`, `amountPaid`,
`amountDue`, `creditsApplied`, `dueDate`, `paidAt`, `number` and
`documentUri`. [Invoicing](invoicing.md) left lines, tax and vendor
identifiers off on purpose, and listed a line-item schema as future work.

stripe-provider's `StripeInvoice`, which writes every Stripe invoice, has
more in its status: `subtotal`, `discount`, `tax`, `total`,
`startingBalance`, `finalizedAt`, and each line's amount, discount and tax.
Its spec lines have the description, quantity, unit price, service period,
pricing and tax code. openmeter-provider copies only the fields above into
`Invoice` and drops the rest.

Payments exist as Events. `InvoicePaymentSucceeded` has an amount,
`InvoicePartiallyPaid` has running totals, and `InvoicePaymentFailed` has a
decline reason. None says how the customer paid.

Tax codes are on `ServicePricing.spec.tax` and on the lines staff add. A
contract's fees on `BillingAccount.status.contract.fees` don't carry them.

`BillingAccountBalance` gives one number for what's owed now. There's no
history behind it.

## Gaps

- No tax amount on an invoice, and no reason when tax is zero.
- No lines on an issued invoice. Only an `InvoiceRequest` preview has them.
- No issue date or void date. The portals use the object's creation time
  for the first, and have nothing for the second.
- A void and a write-off look the same: both are phase `Void`.
- No record of a payment: when, how much, by what means, or the reference
  a bank transfer quoted.
- No record of credit notes, refunds or chargebacks. A refunded invoice
  looks paid.
- No record of the customer's balance with the provider: goodwill credit
  staff gave, an overpayment kept as credit, or an invoice too small to
  charge carried to the next one.
- No tax code on a contract fee.
- No way to list what changed an account's balance over time, or to see
  how overdue what's owed is.

## Design

### Invoice amounts and dates

`Invoice.status` gains:

| Field | Meaning |
|---|---|
| `issuedAt` | When the provider issued the invoice. |
| `voidedAt` | When it was voided or written off. |
| `voidReason` | `Voided` or `Uncollectible`. Set with `voidedAt`. |
| `subtotal` | The lines before discounts and tax. |
| `discount` | The discounts on the lines. |
| `tax` | The tax charged. Unset when the provider didn't work out tax. |
| `startingBalance` | The account balance the provider carried onto the invoice, as on `InvoiceRequest`: positive for what was already owed, negative for credit. |

`total` stays what it is: `subtotal - discount + tax`, before credits.
`amountDue` stays provider-authoritative.

Tax paid isn't a field. It's the tax on a paid invoice.

### Invoice lines

`status.lines` lists what's on the invoice, in the invoice's order, at most
500 lines. A line is an `InvoiceRequestLine` (description, period, amount,
quantity, unit amount, discount, tax), so a preview and the invoice it
becomes read the same, plus:

| Field | Meaning |
|---|---|
| `key` | Identifies the line within the invoice. |
| `source.type` | `Usage`, `Fee` or `Staff` (a line staff added): what the line bills. |
| `source.servicePricingRef` | The pricing the line was billed at. |
| `taxCode` | The tax engine's code the line was taxed under. |

The SKU isn't on the line. Staff tools read it from the pricing, and it
never reaches the customer.

An invoice billing builds has lines in `spec` too (see
[Billing-built invoices](billing-built-invoices.md)). `spec.lines` are what
billing asked the provider to bill, an `InvoiceLine` each, and never change.
`status.lines` are what the provider issued, tax included, an
`InvoiceStatusLine` each.

### Tax breakdown

`status.taxes` splits `tax` by what was charged, at most 50 entries:

| Field | Meaning |
|---|---|
| `name` | What the invoice calls it, such as "Sales Tax" or "VAT". |
| `jurisdiction` | Where it's charged, such as "California" or "United Kingdom". |
| `country`, `state` | ISO 3166 codes, when the provider has them. |
| `rate` | The percentage, as a decimal string. |
| `taxableAmount` | What the rate was applied to. |
| `amount` | The tax. |
| `reason` | Why: `Taxed`, `ReducedRate`, `ZeroRated`, `ReverseCharge`, `CustomerExempt`, `ProductExempt`, `NotCollecting`, `NotSubjectToTax` or `Unknown`. |

`reason` is what makes a zero worth reading. An invoice with no tax because
we aren't registered where the customer is (`NotCollecting`) is a different
thing from one whose customer is exempt.

### Payments

`status.payments` lists the payments of the invoice, oldest first, at most
50. A payment is one entry however many times it's tried: a charge that's
declined and later succeeds is one payment that goes from `Failed` to
`Succeeded`, and its `failureReason` clears. Each failed try is still on
billing activity as an `InvoicePaymentFailed` event.

| Field | Meaning |
|---|---|
| `id` | The provider's identifier for the payment. Opaque; it keys the list. |
| `status` | `Succeeded`, `Failed`, `Pending` or `Canceled`. |
| `amount` | What was paid, or what the payment is for while it hasn't succeeded. |
| `time` | When it reached that status. |
| `method.type` | `Card`, `BankAccount`, `BankTransfer`, `OutOfBand` or `Other`. |
| `method.brand`, `method.last4`, `method.bankName` | The instrument, in the form `PaymentMethod` already uses. |
| `method.paymentMethodRef` | The account's `PaymentMethod` that was charged, when it was one. |
| `failureReason` | A `DeclineReason`, on a failed payment. |
| `reference` | What the payer quoted with the payment: a bank transfer's remittance reference, or the reference given when a payment made outside the provider was recorded. |

`OutOfBand` is a payment recorded by hand, such as a wire that staff
marked paid. `reference` is what lets finance match it to a bank
statement. Who recorded it isn't a field: Stripe doesn't say which
dashboard user marked an invoice paid. If Milo gets its own way to record a
payment, the person can go there.

Payments stay on the invoice instead of becoming their own kind. The
provider ties each one to a single invoice, an invoice has a handful at
most, and the people who can read an invoice are the people who should see
how it was paid. A separate kind is worth it only if one payment has to
cover several invoices.

`amountPaid` is still the provider's total of the succeeded payments.
Refunds don't lower it; they're listed on their own.

### Credit notes, refunds and chargebacks

These stay on the invoice too: the provider ties each to one invoice, and
an invoice has a few at most.

`status.creditNotes`, at most 50:

| Field | Meaning |
|---|---|
| `id`, `number` | The provider's identifier, and the number the customer sees. |
| `status` | `Issued` or `Void`. |
| `amount` | What it takes off the invoice, tax included. |
| `issuedAt`, `voidedAt` | When it was issued, and voided. |
| `reason` | `Duplicate`, `Fraudulent`, `OrderChange`, `ProductUnsatisfactory`, `RequestedByCustomer` or `Other`. |
| `memo` | The note shown to the customer. |

A credit note lowers what the invoice charged. On an open invoice that
lowers `amountDue`. On a paid one the provider either refunds the customer,
credits their balance, or records that it was settled outside the provider,
and the refund or the balance shows that.

`status.refunds`, at most 50:

| Field | Meaning |
|---|---|
| `id` | The provider's identifier. |
| `status` | `Succeeded`, `Pending`, `Failed` or `Canceled`. |
| `amount`, `time` | What was returned, and when it reached its status. |
| `paymentId` | The payment, in `payments`, it returns money from. |
| `creditNoteId` | The credit note, in `creditNotes`, it was issued with. Unset for a refund made on its own. |
| `reason` | As for credit notes. |

Stripe lets staff refund a payment without a credit note, and then still
has the invoice as paid in full. A provider reports that refund with no
`creditNoteId`, and the ledger treats it as if a credit note had come with
it. A credit note settled outside Stripe (`out_of_band_amount`) is reported
as a refund with that credit note's id, so the money that left shows up.

`status.disputes`, at most 20:

| Field | Meaning |
|---|---|
| `id` | The provider's identifier. |
| `status` | `Inquiry`, `Open`, `Won` or `Lost`. |
| `amount` | What's disputed. |
| `openedAt`, `closedAt` | When the bank opened it, and when it was decided or closed. |
| `paymentId` | The disputed payment. |
| `reason` | The bank's reason, as the provider gives it. A display string. |

An inquiry moves no money. A chargeback takes the amount back from us when
it opens, returns it when it's won, and keeps it when it's lost.

### Tax on contract fees

`BillingAccount.status.contract.fees[].tax` is the fee's pricing's
`PricingTax`: its code, and whether it's taxable. Billing copies it from the
Offer's snapshot when it publishes the contract. It says what kind of
product the fee is, not what tax a given customer pays; that's on the
invoice.

### The ledger

`BillingAccountLedger` (`usage.billing.miloapis.com/v1alpha1`) is read like
`BillingAccountBalance`: a GET in the billing account's namespace, named
after the account, never stored.

```yaml
apiVersion: usage.billing.miloapis.com/v1alpha1
kind: BillingAccountLedger
metadata:
  name: ba-halcyon-robotics-x7k2m
  namespace: organization-halcyon-robotics
status:
  retrievedAt: "2026-12-04T10:00:00Z"
  currency: USD
  openingBalance: "0.00"
  balance: "15196.02"
  customerBalance: "0.00"
  totals:
    invoiced: "39173.59"
    paid: "23177.57"
    credited: "500.00"
    creditNotes: "0.00"
    refunded: "0.00"
    disputed: "0.00"
    voided: "300.00"
    adjusted: "0.00"
  aging:
    current: "8341.80"
    overdue1To30: "6854.22"
    overdue31To60: "0.00"
    overdue61To90: "0.00"
    overdueOver90: "0.00"
  entries:
    - time: "2026-11-01T01:12:00Z"
      type: Invoice
      amount: "7354.22"
      balance: "9381.79"
      invoiceRef: {name: ba-halcyon-robotics-x7k2m-2026-10, number: "1042-0003"}
      dueDate: "2026-11-15T00:00:00Z"
    - time: "2026-11-01T01:12:00Z"
      type: Credit
      amount: "-500.00"
      balance: "8881.79"
      invoiceRef: {name: ba-halcyon-robotics-x7k2m-2026-10, number: "1042-0003"}
    - time: "2026-11-06T14:02:00Z"
      type: Payment
      amount: "-2027.57"
      balance: "7304.22"
      invoiceRef: {name: ba-halcyon-robotics-x7k2m-2026-09, number: "1042-0002"}
      payment: {id: "…", methodType: BankTransfer, reference: "HALCYON 1042-0002"}
```

Entries are oldest first. `amount` is signed: positive adds to what the
account owes, negative takes from it. `balance` is what the account owed
after the entry.

Amounts keep the invoices' precision. A provider writes an invoice's
amounts in its currency's precision, so the ledger writes every amount with
as many decimal places as the most precise amount on the account's
invoices: two for USD, three for KWD, none for JPY. Nothing is rounded, so
the entries add up to the balance exactly as written, and a mismatch is
never shown as zero.

The entries come from the account's `Invoice` objects:

| Entry | From | Time | Amount |
|---|---|---|---|
| `Invoice` | An issued invoice | `issuedAt` | `total` |
| `Credit` | `creditsApplied` above zero | `issuedAt` | `-creditsApplied` |
| `CreditNote` | Each credit note | `issuedAt` | `-amount` |
| `CreditNoteVoid` | Each `Void` credit note | `voidedAt` | `amount` |
| `Payment` | Each `Succeeded` payment | its `time` | `-amount` |
| `Refund` | Each `Succeeded` refund | its `time` | `amount` |
| `RefundCredit` | A `Succeeded` refund with no credit note | its `time` | `-amount` |
| `Dispute` | Each `Open`, `Won` or `Lost` dispute | `openedAt` | `amount` |
| `DisputeWon` | A `Won` dispute | `closedAt` | `-amount` |
| `DisputeLost` | A `Lost` dispute | `closedAt` | `-amount` |
| `Void` | `voidReason: Voided` | `voidedAt` | minus what was still open |
| `WriteOff` | `voidReason: Uncollectible` | `voidedAt` | minus what was still open |

and from the changes the provider made to the customer's balance that
aren't tied to an invoice's amounts:

| Entry | From | Amount |
|---|---|---|
| `BalanceAdjustment` | A change staff made: a goodwill credit, a debit, a balance brought over | signed, as the provider has it |
| `Overpayment` | Money paid beyond what an invoice asked for, kept as credit | negative |

A balance adjustment's entry has no description. The note staff write on
it in Stripe isn't shown to the customer anywhere, and Billing Viewer,
which every organization owner and editor has, can read the ledger. Staff
read the note in Stripe. A credit note's memo is kept, because the
customer already sees it on the credit note.

The provider leaves out the balance moves an invoice or credit note
already counts: credit applied to an invoice (its `amountDue` is already
lower), an invoice too small to charge carried to the next one, and a
credit note credited to the balance. It also leaves out
[account credit](credits/README.md) it puts on the balance for an invoice to
use: that's the invoice's `Credit` entry, from `creditsApplied`, and would
otherwise count twice. `status.customerBalance` is the
balance as it stands now: what the provider will carry onto the next
invoice.

So the ledger can't disagree with the invoices, and `balance` is always the
sum of `amountDue` over the account's open and past-due invoices, plus the
customer balance, plus whatever is under open chargebacks. The server
checks that and reports a difference in `status.balanceMismatch`, so a bug
shows up as a number and not as a silent drift. A provider that doesn't
report the customer balance leaves it out of the check. Failed payments,
reminders and due-date changes aren't entries: they don't move money, and
the portal reads them from billing activity.

`status.aging` splits what's due on open and past-due invoices by whole
days past `dueDate`, as of `retrievedAt`: `current` (not yet due, or no due
date), `overdue1To30`, `overdue31To60`, `overdue61To90` and
`overdueOver90`. Each `Invoice` entry carries its invoice's `dueDate`, so a
page can show how overdue it is without reading the invoice.

An invoice written before this enhancement has no `issuedAt` or `payments`.
For those the server uses the object's creation time, and one payment of
`amountPaid` at `paidAt`.

The response holds the newest 1,000 entries. When older ones are left out,
`truncated` is true and `openingBalance` carries their sum.

Reading a ledger needs `billingaccountledgers.get`. The Billing Viewer
role has it, next to its permission to read invoices: the ledger says
nothing an account's invoices and its balance with the provider don't.

The rules are in billing, in `api/usage/ledger`, so any server that answers
a `BillingAccountLedger` lists the account's invoices, reads the customer's
balance and its changes, and calls `Build`.

### Who writes what

| Change | Repo |
|---|---|
| The types above, CRDs, IAM, contract fee tax | billing |
| `StripeInvoice.status`: `voidedAt`, `uncollectible`, `payments` (with `reference`), `taxes`, `creditNotes`, `refunds`, `disputes`, each line's tax code | stripe-provider |
| `StripeCustomer.status`: the customer's balance and its changes | stripe-provider |
| Project `StripeInvoice` into `Invoice`; set each line's source; serve `BillingAccountLedger` with the customer's balance | openmeter-provider |
| Ledger and Contract pages | staff-portal |

stripe-provider reads an invoice's payments and tax lines from Stripe when
it refreshes a `StripeInvoice`, which Stripe's `invoice.*` events already
trigger. openmeter-provider takes a failed payment's reason from the
`StripeInvoice` where it can, and still reads the payment intent itself
for invoices without one and for a payment that's waiting on the customer,
which `StripeInvoice` reports as `Pending` like any other unsettled
payment.

## Alternatives considered

- **The portal adds up the ledger.** It would walk every invoice in the
  organization on each load, as the Invoices page does now, and each client
  would repeat the rules for voids and credits.
- **Build the ledger from billing activity.** Events don't say how a
  payment was made, give part payments only as running totals, and depend
  on how long activity is kept.
- **Read the ledger from Stripe on each request.** Several Stripe calls per
  page load, and a second answer that could disagree with the `Invoice`
  objects the rest of the product reads.
- **A ledger stored in billing.** Turned down in [Credits](credits/README.md)
  for the same reason: it copies what the provider keeps and can drift.
- **A `Payment` kind.** See [Payments](#payments).
- **Keep lines off `Invoice`.** The original reason was to keep the type
  the same for any provider. The line here is the one `InvoiceRequest`
  already defines, and has nothing Stripe-specific in it.

## Rollout

Every field is optional and every reader treats a missing one as "not
known", so the repos can release in any order without breaking each other.
To have data, the order is billing, stripe-provider, openmeter-provider,
then the staff portal.

Existing invoices fill in the next time the provider reconciles them,
since a `StripeInvoice` is kept for every invoice the writer made. Invoices
from before the invoice writer get amounts and dates from Stripe but no
line sources.

## Testing

- billing: round-trip tests for the new types; the contract status test
  covers fee tax. Table tests for the ledger, including a void after a
  part payment, credit applied, legacy invoices without payments,
  truncation, the balance check, and currencies with three decimal places
  and with none. Credit notes on open and paid invoices, a voided credit
  note, a refund with and without a credit note, chargebacks won, lost,
  open and inquiry only, staff balance adjustments, an overpayment, an
  invoice too small to charge, aging buckets at their edges, and a
  payment's reference.
- stripe-provider: `StripeInvoice` status from recorded Stripe invoices
  with one payment, a failed then a succeeded payment, a part payment, an
  out-of-band payment, a bank transfer with a reference, tax that is
  charged, reverse-charged and not collected, a credit note refunded and
  one credited to the balance, a refund without a credit note, and a
  dispute through each status. `StripeCustomer` status with a balance and
  each kind of balance transaction.
- openmeter-provider: the projection into `Invoice`, which balance
  transactions become changes and which are left out, and that the served
  ledger is `Build` over the account's invoices and balance and no one
  else's.
- Staging: bill a line staff added to a card account and to an account on
  terms, pay one in two parts, void one, refund one with a credit note and
  one without, give a goodwill credit, use a `CreditGrant`, open a test-mode dispute and lose
  it, and compare the ledger with the Stripe dashboard.

## Out of scope

- Ledgers for a date range, and reading entries older than the newest
  1,000. A statement for a past month needs a query with a start and end
  (or paging); that changes how the ledger is read, so it's a decision of
  its own.
- The history of a credit: when it was granted, and when it expired. Each
  `CreditGrant` says what's used and what remains, and the ledger shows what
  each invoice used.
- A readable name for a tax code. The portals show the code.

## Open questions

- Customers who can read their invoices can read their ledger through the
  API. Should the cloud portal show it, or is it a staff page to start?
