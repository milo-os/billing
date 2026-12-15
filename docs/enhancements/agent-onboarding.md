---
status: implementable
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Agent Onboarding: Billing Design

- [Summary](#summary)
- [Hosted payment methods](#hosted-payment-methods)
  - [API](#api)
  - [Who can read the link](#who-can-read-the-link)
  - [What a provider does](#what-a-provider-does)
  - [The Stripe provider](#the-stripe-provider)
- [Billing creates billing accounts](#billing-creates-billing-accounts)
  - [The controller](#the-controller)
  - [The account's name](#the-accounts-name)
  - [Clients that create accounts themselves](#clients-that-create-accounts-themselves)
- [What clients wait on](#what-clients-wait-on)
- [Testing](#testing)
- [Alternatives considered](#alternatives-considered)

## Summary

[Agent onboarding from the terminal][product-doc] lets a client with no
browser integration, such as a CLI driven by an agent, set up an
organization's billing. Two things in billing make that possible:

- **Hosted payment methods.** A payment method can ask the provider for a
  hosted page where the person enters their card. The client only hands
  the person a link.
- **Billing creates billing accounts.** Billing creates each
  organization's billing account from the organization's contact details,
  so clients don't have to, and retries until it exists.

This doc covers how billing and its providers behave. The product doc
covers the client experience and rollout.

## Hosted payment methods

### API

`PaymentMethod.spec.collection` says how the person enters the instrument:

- `Embedded` (default): in the client's own UI, with the provider's
  embeddable form. For Stripe, Stripe Elements confirming a SetupIntent.
- `Hosted`: on a page the provider hosts. For Stripe, a Checkout session
  in setup mode.

`collection` can't change after creation, because the provider has
already started one kind of setup flow. To switch, create another payment
method.

The hosted page's link lives on a separate resource,
`PaymentMethodSetupLink`, named after the payment method and owned by it:

```yaml
apiVersion: billing.miloapis.com/v1alpha1
kind: PaymentMethodSetupLink
metadata:
  name: pm-card            # same as the PaymentMethod
spec:
  paymentMethodRef: {name: pm-card}
status:
  url: https://checkout.stripe.com/c/pay/cs_…
  expiresAt: "2026-12-11T10:00:00Z"
```

- Billing creates it when a `Hosted` payment method is created, and
  deletes it once the payment method is `Active` or `Failed`, so a used
  link doesn't linger. Deleting the payment method deletes it too.
- The provider writes `status.url` and `status.expiresAt`. The URL must
  be `https://`.
- Nobody but these controllers writes it.

### Who can read the link

Anyone holding the link can attach a card to the payment method until it
expires. It can't charge anything or show anything about the account
beyond what the provider's page shows, but it is a write action, so it
belongs with the permission to add payment methods rather than the
permission to view billing.

That's why the link isn't a field on `PaymentMethod`.
[payment-methods.md][payment-methods] kept the SetupIntent `clientSecret`
off `PaymentMethod` status for the same reason. Billing viewers can read
`PaymentMethod`, but only the roles that can create payment methods
(Billing Admin) can read `PaymentMethodSetupLink`. A client that creates a
`Hosted` payment method then reads the link of the same name.

### What a provider does

For a `Hosted` payment method whose class it owns, a provider:

1. Creates the hosted page and writes its link and expiry to the
   `PaymentMethodSetupLink`, moving the payment method to
   `AwaitingConfirmation`.
2. When the link expires and the payment method is still waiting,
   creates a new page and updates the link.
3. Confirms the instrument the same way it does for `Embedded` payment
   methods: `phase: Active`, `status.details` and `InstrumentReady`. On
   failure, `phase: Failed` with a reason.

A provider that can't host a page sets the payment method `Failed` with
reason `HostedCollectionUnsupported`.

### The Stripe provider

- Creates a Checkout session with `mode=setup`, the account's Stripe
  customer and `payment_method_types=[card]`.
- Sets `billing_address_collection=required`, so every card added this
  way comes with a full billing address. stripe-provider already copies
  the default card's address onto the Stripe customer when the account has
  none.
- Puts the same `stripe_payment_method_namespace` and
  `stripe_payment_method_name` keys on `setup_intent_data.metadata` that it
  puts on SetupIntents today. The session's SetupIntent then finishes
  through the existing `setup_intent.succeeded` and
  `setup_intent.setup_failed` handlers. No new webhook event is needed.
- Takes `success_url` and `cancel_url` from new StripeProviderConfig
  fields, so each deployment chooses where people land afterwards.
- Sets the session to expire after 24 hours, the same as a SetupIntent
  today, and records the session ID on StripePaymentMethod status beside
  the SetupIntent, so it can tell an expired session from a completed one.

## Billing creates billing accounts

### The controller

`OrganizationBillingAccountReconciler`, modelled on `ProjectBillingBinder`,
which already binds new projects to their organization's account. For
each Organization:

1. Skip it if it's annotated `billing.miloapis.com/auto-create=false`,
   for organizations nobody should be billed for.
2. Skip it if its namespace holds **any** billing account, whatever it's
   called. An organization with an account already is managed by whoever
   created it. The check reads the API server rather than the cache, so an
   account created a moment ago isn't missed.
3. Skip it until its contact details are complete. The account is created
   from them.
4. Create the account named after the organization (below), with
   `spec.contactInfo` copied from the Organization's `spec.contactInfo`
   (email, name, business name and address map one to one) and
   `defaultForNewProjects: true`, in US dollars, leaving everything else
   to the usual defaults. Annotate it `billing.miloapis.com/auto-created=true`,
   and give it the organization's display name.
5. On failure, return the error so the controller backs off and retries.
   Milo reports the organization as `BillingAccountMissing` meanwhile. The
   exception is billing refusing the contact details themselves (an email
   address it won't accept, say): retrying can't fix that, so the
   controller logs it and tries again when the organization changes.

Contact details are copied once. Later changes go on the billing account,
as they do today.

The operator config's `organizationBillingAccounts` turns it `Off` (the
default), `On`, or `DryRun`, which logs the organizations the controller
would create an account for and creates nothing, so operators can see the
effect before turning it on.

### The account's name

The account has the same name as its organization. Organization names are
already unique and valid resource names, so anyone can work out the name
from the organization alone, which is what makes the next section work.

### Clients that create accounts themselves

Clients should leave account creation to billing and wait (see below). A
client that still creates the account during onboarding should name it
after the organization and treat `AlreadyExists` as success. Then, if it
and billing create the account at the same moment, one create fails and
the organization still ends up with one account. A client that uses any
other name can race billing and leave the organization with two.

## What clients wait on

Nothing new. Milo sets `OnboardingComplete` on the Organization from the
billing account's `PaymentReady` condition, which covers an active card
and approved payment terms alike. Its reasons tell a client what's left:
`ContactInfoIncomplete`, `BillingAccountMissing` or
`PaymentMethodNotReady`. A client adding a card can also wait on the
payment method's `phase` or `InstrumentReady` condition.

## Testing

- **CRDs:** `collection` defaults to `Embedded`, accepts only the two
  values and can't change; a setup link's URL must be https and its
  payment method can't change.
- **Payment method controller:** creates a setup link for a waiting
  `Hosted` payment method, keeps an existing one, deletes it once the
  payment method is `Active` or `Failed`, and makes none for `Embedded`.
- **Account controller:** opt-out, an existing account under another
  name, incomplete contact details, `AlreadyExists`, retries, and dry run.
  A chainsaw test for an organization getting its account.
- **Stripe provider:** Checkout parameters (metadata, address collection,
  URLs from config), expiry and replacement, and the webhook finishing a
  hosted payment method. An end-to-end run against Stripe test mode,
  completing the Checkout page with a test card.

## Alternatives considered

- **The link as a field on `PaymentMethod` status.** Simpler for clients,
  but billing viewers can read it and would gain a way to add a card. A
  CRD can't give one status field its own permission, so restricting it
  later would mean moving it, which breaks clients.
- **The link only on the provider's own resource (StripePaymentMethod).**
  Keeps it behind the provider's role, but every client then has to know
  which provider's resource to read, which `PaymentMethod` exists to hide.
- **Clients keep creating billing accounts.** Every client repeats the
  same logic, and an organization whose client stopped partway has no
  account until someone notices. Billing already does the same for project
  bindings.

[product-doc]: https://github.com/datum-cloud/enhancements/blob/main/enhancements/experiences/datumctl/agent-onboarding/README.md
[payment-methods]: ./payment-methods.md
