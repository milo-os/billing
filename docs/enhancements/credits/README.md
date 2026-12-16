---
status: implementable
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Credits

- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [How It Works](#how-it-works)
  - [User Stories](#user-stories)
  - [Notes and Constraints](#notes-and-constraints)
  - [Risks and Mitigations](#risks-and-mitigations)
- [Design Details](#design-details)
  - [CreditGrant Resource](#creditgrant-resource)
  - [BillingAccountBalance Resource](#billingaccountbalance-resource)
  - [Signup Credit](#signup-credit)
  - [Invoices](#invoices)
  - [What Lives Where](#what-lives-where)
  - [IAM](#iam)
- [Rollout](#rollout)
- [Open Questions](#open-questions)
- [Future Work](#future-work)
- [Alternatives](#alternatives)
- [Implementation History](#implementation-history)

> [!NOTE]
> **Changed in December 2026.** Billing now [builds its own
> invoices](../billing-built-invoices.md), so it applies credit and keeps the
> balance itself. Earlier versions of this design left both to the billing
> provider. Credit is only used on invoices billing builds, and everything is
> behind the `CreditGrants` feature gate, off by default.

## Summary

A billing account can hold **credits**: dollars that pay for its invoices
before anything is charged to a payment method. Staff grant credits with a
`CreditGrant` (`billing.miloapis.com/v1alpha1`), a record of who got how
much, why, and until when, and its status says how much is used and left.
Optionally, every new organization gets a signup credit, configured on its
Offer.

Credit comes off after tax, like a payment: a $90 invoice on an account with
$50 of credit asks the payment method for $40. Each invoice records which
credits it used, and that record is the ledger.

## Motivation

Today every dollar of usage is invoiced and charged to the account's
payment method. We can't:

- give a new customer, or a friend we invite, $500 to get started;
- sponsor nonprofits, education or partners. [Billing
  Arrangements](../billing-arrangements.md) decided sponsored access will be
  "a credit added to a normal billable account (like AWS startup credits)"
  and deferred it "until invoicing supports credits";
- make goodwill corrections without refunding payments by hand.

### Goals

- Staff grant a dollar amount of credit to a billing account, with a reason
  and an optional expiry, and can void what's left of it.
- Invoices use credit first, and only charge the remainder.
- Customers and staff see what's left after each invoice.
- Every grant is an auditable Milo resource: who granted what, to whom,
  when, why.
- One record of what was used: the invoices. Nothing else to disagree with
  them.
- Optionally, a signup credit for every new organization, configured, not
  coded.

### Non-Goals

- **Customers buying credits** (prepaid top-ups). This is about promotional
  and sponsored credit. See [Future Work](#future-work).
- **A balance that moves between invoices.** What's left changes when an
  invoice is issued, not as usage comes in. See [Future
  Work](#future-work).
- **Recurring credits** (e.g. $10 every month). Grants are one-off.
- **Referral or promo-code flows.** They can create `CreditGrant`s later;
  this enhancement is the primitive they would use.
- **Prepaid-only offerings** where usage is blocked when credits run out.
  Anything beyond the credit is invoiced as today.

## Proposal

### How It Works

1. **Staff grant a credit**, or billing grants a signup one. It's active at
   once.
2. **Billing sends an invoice** and names on it the credits it may use, in
   order, each with what's left of it (`Invoice.spec.credits`). Nobody knows
   the tax yet, so billing can't say how much will be used.
3. **The invoicing provider works out what's used** once it has the tax, with
   billing's rule (`pkg/credits`), takes it off what's due, and issues the
   invoice. It reports what was used in `status.credits` and
   `status.creditsApplied`.
4. **Billing adds it up** on each `CreditGrant`: `used` and `remaining`.

While an invoice hasn't said what it used, billing doesn't send the
account's next one, since both would be offered the same credit. That's
normally a few seconds. The waiting draft's `Sent` condition says which
invoice it's waiting for. An account without credit never waits.

> [!NOTE]
> Credits are used automatically, on every invoice of the account's: the
> monthly one and any staff send separately. The customer can't choose when
> to use them or save them for later.

### User Stories

- As staff, I give a friend we invited $500 of credit so they can try the
  platform. Their usage comes out of it, and their card isn't charged until
  it runs out.
- As staff, I sponsor a nonprofit with $5,000 for a year, the "sponsored
  access" path from Billing Arrangements.
- As staff, I make a goodwill correction after an incident by granting a
  credit, and I can see later who granted it and why.
- As staff, I void what's left of a credit that was granted by mistake.
- As staff, I give a credit that only pays for one service.
- As a customer, I open the billing page and see the credit I have left.
- As a customer, my invoice shows the usage, the credit applied, and the
  amount charged.
- As a platform operator, I configure that every new organization starts
  with $50 of credit that expires after 30 days, without a code change.

### Notes and Constraints

- **Credits belong to billing accounts,** not users, organizations or
  projects: the billing account is who pays. A credit only pays for its own
  account's invoices.
- **One signup credit per organization,** so creating more billing accounts
  in the same organization doesn't earn more credit.
- **USD only,** like every price today.
- **Credit pays for anything on an invoice,** tax and fees included, unless
  it's limited to some services.
- **Order of use:** the credit expiring first is used first, then one limited
  to some services before one that isn't, then the oldest. Each pays the
  lines it covers in order, as far as it goes.
- **Limited to some services:** it pays for the lines with those service
  keys, and their tax. A line staff add has no service key, so a limited
  credit doesn't pay for it.
- **Expiry.** A monthly invoice goes out after the month it's for, so a
  credit that was good for any of that month pays for it. What's then left is
  forfeited. An invoice staff send separately needs a credit that's good that
  day.
- **A voided invoice gives its credit back.** One written off as
  uncollectible doesn't.
- **A grant isn't edited.** To change one, void it and grant again.

### Risks and Mitigations

| Risk | Mitigation |
| --- | --- |
| Two invoices use the same credit | Billing sends an account's invoices one at a time while one of them might use credit, reading past its cache |
| An invoice that never settles holds up the next | The waiting draft names it, and an invoice that will never be issued settles as having used none |
| A provider that doesn't know about credits sends the full bill | The `CreditGrants` gate stays off until the provider applies them |
| Signup credits invite abuse (many accounts or organizations to collect free credit) | Manual credit is the main way to give it. Signup credit is off by default, once per organization, and only for accounts paying by a ready card |
| Staff grant the wrong amount | Void it and grant again. Both stay on record |

## Design Details

### CreditGrant Resource

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: CreditGrant
metadata:
  name: welcome-acme
  namespace: organization-acme        # the billing account's namespace
spec:
  billingAccountRef:
    name: acme-main
  amount: "500.00"                    # decimal string, > 0
  currency: USD
  reason: Promotional                 # Promotional | Sponsorship | Goodwill
  description: "Invited at KubeCon"   # free text, required
  expiresAfter: 2160h                 # optional duration from effective time; omitted = never
  services: [compute]                 # optional; omitted = anything on an invoice
  voided: false                       # one-way: true voids what's left
status:
  phase: Active                       # Pending | Active | Expired | Voided | Failed
  used: "420.00"                      # by invoices so far
  remaining: "80.00"
  effectiveAt: "2026-10-20T14:00:00Z"
  expiresAt: "2027-01-18T14:00:00Z"
  conditions:
    - type: Ready
      status: "True"
```

- **Immutable except `voided`,** enforced by billing's webhook. `voided`
  only goes from `false` to `true`.
- **Voiding forfeits what's left.** Credit already used stays used.
- **Deleting a CreditGrant is refused by billing's webhook.** Voiding
  (`voided: true`) is the only way to cancel one, so the record stays. A
  grant goes with its billing account.
- **Customers can read it,** its description included.
- **The billing account must exist** in the same namespace (webhook).

### BillingAccountBalance Resource

Not served yet: what's left of each credit is on the `CreditGrant`. This
type is kept for a balance that also forecasts the current period, which
needs its usage priced on every read.

It's a read-only aggregated resource in `usage.billing.miloapis.com/v1alpha1`,
next to `UsageQuery`, with `get` and `list` in the billing account's
namespace.

```yaml
apiVersion: usage.billing.miloapis.com/v1alpha1
kind: BillingAccountBalance
metadata:
  name: acme-main                     # the billing account's name
  namespace: organization-acme
status:
  retrievedAt: "2026-11-10T09:00:00Z"
  currency: USD
  balance:                            # posted
    creditRemaining: "130.00"         # 80 (welcome) + 50 (goodwill)
    amountOwed: "75.00"               # past invoices outstanding (e.g. card declined)
  forecast:                           # current billing period so far, not invoiced
    periodStart: "2026-11-01T00:00:00Z"
    periodEnd: "2026-12-01T00:00:00Z"
    estimatedSpend: "60.00"
    estimatedCreditUsed: "60.00"
    estimatedAmountDue: "0.00"
    estimatedCreditRemaining: "70.00"
  grants:                             # active grants, soonest-expiring first
    - name: welcome-acme
      amount: "500.00"
      used: "420.00"                  # by past invoices
      remaining: "80.00"
      expiresAt: "2027-01-01T00:00:00Z"
    - name: support-goodwill
      amount: "50.00"
      used: "0.00"
      remaining: "50.00"              # no expiry
```

- **`balance` represents posted ledger state:**
  - `creditRemaining`: Total posted credit balance remaining across all grants.
  - `amountOwed`: Total unpaid/outstanding amount from finalized invoices.
- **`forecast` represents un-invoiced, forward-looking activity for the current period:**
  - `estimatedSpend`: Metered usage charges accumulated so far this period, priced as the invoice will price it.
  - `estimatedCreditUsed`: Amount of available credit projected to offset current period spend.
  - `estimatedAmountDue`: Projected amount that will be due if invoiced now (`estimatedSpend` − `estimatedCreditUsed`).
  - `estimatedCreditRemaining`: Projected credit remaining after covering current period spend.
- **`grants` lists individual active grants:** Includes total granted `amount`, `used` by posted invoices, `remaining`, and optional `expiresAt`.
- **A billing account with no credits** still has a balance: `creditRemaining: "0.00"` and reports current period forecast, providing a unified place to read accrued charges and account balance.
- **Accounts on several billing periods** (rare) report the current one.

### Signup Credit

An optional `signupCredit` field on the commercial `Offer` (`billing.miloapis.com/v1alpha1`), allowing each commercial plan/tier to specify welcome credits awarded upon account onboarding. Manual credit granting is the primary mechanism for MVP (e.g. promotional grants for trusted accounts); automated signup credit delivery is optional and configured per Offer.

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: Offer
metadata:
  name: payg-v1
spec:
  launchStage: GA
  chargeTypes: [Usage]
  signupCredit:
    amount: "50.00"
    currency: USD
    expiresAfter: 720h
    description: "Welcome credit"
```

When an Offer specifies `signupCredit`, billing's signup credit controller creates **one `CreditGrant` per organization**. It goes to whichever of the organization's billing accounts entitled to that GA Offer is first to have a ready card as its default payment method.

The grant is named `signup-credit` in the organization's namespace, with
reason `Promotional` and the label:
`services.miloapis.com/credit-grant-default=true`.

- **One per organization, guaranteed by its name.** A namespace can only
  hold one `signup-credit`, so a second billing account, or the same
  organization reconciled twice, can't get another.
- **Only accounts paying by card.** An account on an approved arrangement
  (invoice terms) has no card to check, so it gets no automatic signup
  credit. Staff reviewed it anyway and can grant one by hand.
- **Only for organizations whose first billing account is set up after the
  setting exists.** Existing organizations get nothing retroactively.
- **Void it rather than delete it.** Deleting CreditGrants is refused by billing's
  webhook (voiding is the only mechanism), preventing a deleted `signup-credit` from
  re-triggering automatic grants.
- **Removing the setting stops new grants;** existing ones are untouched.

This keeps every credit a `CreditGrant`: one way to audit, void and display
them, whoever created them.

### Invoices

```yaml
kind: Invoice
spec:
  lines: [...]
  credits:                            # what it may use, in order
    - grant: support-goodwill
      amount: "100.00"                # what was left when it was sent
status:
  total: "125.00"                     # with tax, before credit
  creditsApplied: "100.00"
  credits:
    - grant: support-goodwill
      amount: "100.00"
  amountDue: "25.00"
```

- `total` is what was billed, and `amountDue` what's left to pay. An invoice
  credit pays in full is `Paid`, and nothing is charged.
- The provider sets `creditsApplied` once it has settled what the invoice
  uses, `"0.00"` included: for one that will never be issued, and for one
  that's voided, which gives its credit back.
- The invoice the customer receives shows the credit as a deduction.
- `pkg/credits` is the rule, for billing and its providers to share. The
  provider must recheck it if the tax changes before the invoice is issued.

### What Lives Where

| Piece | Repository |
| --- | --- |
| `CreditGrant`, its webhook, status and roles; the rule (`pkg/credits`); which credits an invoice may use; signup credit | billing |
| Taking credit off the invoice, and reporting what was used | stripe-provider |
| Credit left, and the credit on each invoice | cloud-portal |
| Granting and voiding | staff-portal |

### IAM

- `CreditGrant`: create and update (void) for staff only (direct deletion is refused),
  through a new `billing.miloapis.com-credit-admin` role bound to staff in infra.
  Organization members with billing view access can `get` and `list` them
  (`billing.miloapis.com-viewer`).
- billing's signup credit controller has `create` and cluster-wide `list`
  on `creditgrants`, and reads `billingaccounts`, `billingentitlements`,
  `offers` and `paymentmethods`.

## Rollout

1. **billing:** the API, the rule and the ledger, behind the `CreditGrants`
   gate.
2. **stripe-provider:** applies `spec.credits`. It has to be running before
   the gate is turned on.
3. **Turn the gate on**, staging first.
4. **Portals:** granting and voiding in staff-portal, what's left in
   cloud-portal.
5. **Signup credit:** `signupCredit` on an Offer, left unset until product
   decides the amount.

## Open Questions

1. **Signup credit at all, and how much?** It's optional in this design.
   Product decides whether to set it, the amount and the expiry.
2. **Who can grant?** Staff only in v0. Should support be capped (for
   example, grants over $1,000 need a second approver)?
3. **Delete or void.** Resolved: deleting a `CreditGrant` is refused by the webhook.
   Voiding is the only mechanism to cancel a credit, preserving an immutable audit trail in Milo.
   (The only exception is cascading deletion when the parent `BillingAccount` is deleted/gone).
## Future Work

- Customers buying credits (grants paid by invoice or externally).
- A balance that moves with usage, with a forecast for the period
  (`BillingAccountBalance`).
- Recurring credits, referral and promo-code flows that create grants.
- Low-balance notifications ("you have $10 of credit left").
- The credit history (grants, use, expiry) in the portal.

## Alternatives

- **The billing provider keeps the balance,** as this design first had it.
  It would have to agree with invoices it no longer builds.
- **Billing works out how much credit an invoice uses.** It can't until the
  provider has the tax, so every invoice would go back and forth before it's
  issued.
- **Credit before tax, as a discount.** Simpler, but it lowers the tax, and
  account credit is a payment.
- **Hand the whole credit to the payment processor up front.** It would apply
  to whatever invoice is issued next, billing's or not, can't be limited to a
  service, and wouldn't expire.
- **A `CreditPolicy` (or `CreditProgram`) resource** with selectors and
  amounts, for signup, referral and campaigns. More general, but there is
  one rule today, and a field on the Offer covers it. A policy
  resource can come later and create the same `CreditGrant`s.
- **Signup credits in code,** for example in service-catalog with an amount
  from a flag. No API to review and a deploy for every change; the
  Offer field is just as simple and can be changed by staff.
- **Credits as part of an Offer.** An Offer is a price list shared by many
  accounts and immutable once published, while credits are per account and
  change over time. Offer-level "included usage" could be future work, as a
  pricing feature rather than credits.
- **Usage allowances instead of dollars** (for example, 100 free
  vCPU-hours). They don't cover "$500 to spend on anything", and belong with
  pricing as included usage.
## Implementation History

- 2026-10-20: Enhancement proposed.
- 2026-10-23: Manual grants by staff are the main way to give credit for
  the first release; revised the balance and forecast schema.
- 2026-10-27: Deleting a grant voids it in the provider, including when its
  billing account is deleted.
- 2026-10-28: billing implemented `CreditGrant`, `BillingAccountBalance`,
  `Invoice.status.creditsApplied` and their webhooks, and `signupCredit`
  moved from service-catalog to the Offer, with billing creating the grant.
- 2026-11-02: All of it put behind the `CreditGrants` feature gate, off by
  default, until the provider side is ready.
- 2026-12-16: Billing builds its own invoices, so it applies credit and
  keeps the balance. Credits can be limited to services.
