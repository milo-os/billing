---
status: implementable
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Invoice Memos

- [Summary](#summary)
- [What we have today](#what-we-have-today)
- [Goals](#goals)
- [Non-goals](#non-goals)
- [Design](#design)
  - [The field](#the-field)
  - [Which invoices a memo goes on](#which-invoices-a-memo-goes-on)
  - [Stripe's default memo](#stripes-default-memo)
- [What each repo does](#what-each-repo-does)
- [Rollout](#rollout)
- [Testing](#testing)
- [Open questions](#open-questions)

## Summary

Staff can give a contract an invoice memo: a short note for the customer,
printed in the memo of every Stripe invoice while the contract is in force
(Stripe's invoice `description`, labelled "Memo" in the dashboard). For
example "Year 1 of 3, per order form 2026-118".

It's separate from the PO number and agreement reference, which belong to
the account's payment terms and print on every invoice as Stripe custom
fields, and from a charge's `note`, which the customer never sees.

## What we have today

- `BillingArrangement.spec.invoice.purchaseOrderNumber` and
  `agreementReference` go on the Stripe customer's invoice custom fields
  (stripe-provider), so every invoice prints them.
- `Charge.spec.note` goes on the Stripe line's metadata (`datum_note`).
  It's for staff and finance and is never printed.
- stripe-provider sets the Stripe memo only on preview drafts, to warn staff
  not to send them. Real invoices have no memo.

## Goals

- A customer-facing note on every invoice while a contract is in force,
  which staff can change at any time.
- Nothing printed before the providers can carry it: the memo is refused
  until they do.

## Non-goals

- Memos on charges or charge drafts. A charge's description and `note`
  cover what it is; a memo can be added later if staff need one.
- Memos on Offers, which would print on every invoice of every account on
  them, pay-as-you-go included.
- Memos on invoices for accounts without a contract.
- Rich text. Stripe prints the memo as plain text, keeping line breaks.
- Showing the memo in the cloud portal's invoice view. A later change can
  copy it onto the `Invoice` projection.
- Showing the memo in invoice previews (`InvoiceRequest`). See
  [Open questions](#open-questions).

## Design

### The field

```yaml
kind: BillingEntitlement
spec:
  offerRef:
    name: acme-contract-2026
  contract:
    startsAt: "2026-04-01T00:00:00Z"
    invoiceMemo: Year 1 of 3, per order form 2026-118   # can change at any time
```

The memo is 1 to 500 characters, Stripe's limit, and can't be only
whitespace. Stripe prints it as plain text, keeping line breaks.

The memo, unlike the rest of the contract, can be added, changed
or removed after the contract starts. Invoices not yet finalized take the
new memo. Billing publishes it on the account's `status.contract.invoiceMemo`,
next to the contract's fees, so providers read it from the account. It
stays there after the contract stops, like the contract's start and term,
so the last invoices still carry it.

### Which invoices a memo goes on

openmeter-provider puts the contract's memo on every invoice for the
account whose period overlaps the contract: it ends after `startsAt` and,
once the contract has stopped, starts before `status.contract.term.endsAt`.
That includes invoices of charges invoiced now while the contract is in
force. Other invoices get no memo, and Stripe leaves theirs empty.

A memo changed after an invoice is marked to be finalized doesn't reach
that invoice; the next one carries it.

### Stripe's default memo

Stripe's Billing settings can hold a default memo for every invoice. When
an invoice has its own memo, Stripe prints that in place of the default.
Before turning this on in production, check whether Datum's Stripe account
has a default memo. If it does, it moves into stripe-provider's
configuration and is added after ours, so invoices with a memo keep it.

## What each repo does

| Repo | Change |
|---|---|
| billing | `invoiceMemo` on `BillingEntitlement.spec.contract`; `status.contract.invoiceMemo` on the account; the `InvoiceMemos` feature gate. |
| stripe-provider | `StripeInvoice.spec.memo` (up to 500 characters), written to the Stripe invoice's `description` and kept in step on the draft until it's finalized. Preview drafts keep their own memo. |
| openmeter-provider | Sets the contract's memo on the `StripeInvoice` of each invoice it's in force for, updating it until the invoice is marked to be finalized. Holds an invoice whose `StripeInvoice` CRD drops `spec.memo`. |
| staff-portal | "Memo on invoices" on the contract editor, labelled as shown to the customer. A memo-only edit patches just `spec.contract.invoiceMemo`. |

## Rollout

The webhooks refuse a new or changed memo while the `InvoiceMemos` feature
gate is off, so a memo never shows in the portals without reaching the
customer's invoice. A memo already set can be kept or removed.

| Step | Repo | Depends on |
|---|---|---|
| 1. The fields, with `InvoiceMemos` off | billing | Nothing |
| 2. `StripeInvoice.spec.memo` | stripe-provider | Nothing |
| 3. The writer builds and sets the memo | openmeter-provider | 1, 2 deployed |
| 4. The memo fields in the forms | staff-portal | 1 deployed |
| 5. Check Stripe's default memo; turn `InvoiceMemos` on | infra, per environment | 2 and 3 deployed there |

## Testing

- billing: validation of blank memos; the gate refuses new and changed
  memos and allows kept or removed ones; `status.contract.invoiceMemo`
  follows the entitlement.
- openmeter-provider: the contract's window, an invoice with no memo, a
  memo changed before and after the invoice is marked to be finalized.
- stripe-provider: the memo is written on create, updated on a draft,
  cleared when removed, and left alone once finalized.
- Staging: a contract with a memo; check it prints on the Stripe invoice
  PDF, and that changing it updates a draft invoice.

## Open questions

- Should previews show the memo? The staff portal's preview reads
  `InvoiceRequest` status, which has no memo yet. Adding `status.memo` there
  is a small follow-up once the writer builds memos.
