---
status: implementable
stage: alpha
latest-milestone: "v0"
---

<!-- omit from toc -->
# Agent Onboarding: Technical Design

- [Summary](#summary)
- [What changes where](#what-changes-where)
- [1. Card links](#1-card-links)
  - [Billing API](#billing-api)
  - [Who can see the link](#who-can-see-the-link)
  - [stripe-provider](#stripe-provider)
  - [The "Card added" page](#the-card-added-page)
- [2. Billing creates billing accounts](#2-billing-creates-billing-accounts)
  - [The controller](#the-controller)
  - [The account's name](#the-accounts-name)
  - [Switching over from the portal](#switching-over-from-the-portal)
- [3. datumctl onboarding](#3-datumctl-onboarding)
- [4. Billing plugin commands](#4-billing-plugin-commands)
- [5. The onboard-org skill](#5-the-onboard-org-skill)
- [Testing](#testing)
- [Alternatives considered](#alternatives-considered)

## Summary

This is the technical design for the product enhancement
[Agent onboarding from the terminal][product-doc]. An agent such as
Claude Code takes a signed-in person from no organization to one that can
create projects, using `datumctl` and its billing plugin. The person still
accepts the terms, types their card into a page Stripe hosts, and confirms
they're authorized to apply for payment terms.

Read the product doc first. This one only covers how each piece is built,
in the order the product doc's rollout ships them.

## What changes where

| Step | Repo | Change |
| --- | --- | --- |
| 1 | billing | `PaymentMethod.spec.collection` and `status.hostedSetup` |
| 1 | stripe-provider | Checkout sessions in setup mode for `Hosted` payment methods |
| 1 | cloud-portal | "Card added" page; Stripe sends people there afterwards |
| 2 | billing | Controller creates each organization's billing account |
| 2 | cloud-portal | Predictable account name first; later stops creating accounts and rolling back organizations |
| 3 | datumctl | Login without an organization, terms, account check, invitations, `create organization`, setup status |
| 4 | milo-os/cli-plugins | Billing plugin: `payment-methods add`, `payment-terms apply / status / withdraw` |
| 5 | billing (`claude-plugin/`) | `onboard-org` skill |

Making the accounts payable email the invoice email on a terms application
is already billing's job (`paymentterms_application_email_controller.go`),
so nothing moves out of the portal for that.

## 1. Card links

### Billing API

`PaymentMethod` gains a way to ask for a hosted page, and a
provider-neutral place for the page's link:

```yaml
spec:
  billingAccountRef: {name: acme}
  displayName: Card
  collection: Hosted          # Embedded (default) | Hosted; immutable
status:
  phase: AwaitingConfirmation
  hostedSetup:                # set by the provider while AwaitingConfirmation
    url: https://checkout.stripe.com/c/pay/cs_…
    expiresAt: "2026-12-11T10:00:00Z"
```

- `collection` defaults to `Embedded`, today's behaviour, so the portal
  and existing payment methods are untouched. It can't change after
  creation: the provider has already started one kind of setup flow, and
  switching would leave it behind. To switch, create another payment
  method.
- `hostedSetup.url` must be `https://`. The provider sets `hostedSetup`
  while the phase is `AwaitingConfirmation` and clears it once the phase
  moves on, so a used link doesn't linger.
- Clients wait on `phase` and the `InstrumentReady` condition as they do
  today. Nothing about becoming `Active` changes.

### Who can see the link

[payment-methods.md][payment-methods] rejected putting the SetupIntent
`clientSecret` on `PaymentMethod` status, for two reasons: the secret is
sensitive and `PaymentMethod` is readable more widely than
`StripePaymentMethod`, and the portal had to talk to Stripe anyway. The
hosted link is different on the second point. The client never touches
Stripe, it just prints the link, so a provider-neutral field is the whole
point.

On the first point, the link is like the client secret: whoever has it
can attach a card to this payment method until it expires. It can't
charge anything, and it shows nothing about the account beyond what
Stripe's page shows. Billing viewers can read `PaymentMethod` status, so
a viewer could open a link an admin created and put their own card on it.
We accept that because:

- the payment method was created to take a card, so a viewer can only
  pay for the organization, not take anything from it;
- the link lasts at most 24 hours and is cleared once used;
- the admin sees which card was attached, as with any card.

If that turns out to be wrong, the fix is a `status.hostedSetup`
subresource with its own permission, not a different shape.

### stripe-provider

For a `Hosted` payment method, stripe-provider creates a Checkout session
instead of a bare SetupIntent:

- `mode=setup`, `customer` set to the account's Stripe customer,
  `payment_method_types=[card]`.
- `billing_address_collection=required`, so every card added this way
  comes with a full billing address. stripe-provider#69/#70 already copy
  the default card's address onto the Stripe customer when the account
  has none.
- `setup_intent_data.metadata` carries the same
  `stripe_payment_method_namespace` and `stripe_payment_method_name` keys
  `CreateSetupIntent` sets today. The session's SetupIntent then goes
  through the existing `setup_intent.succeeded` and
  `setup_intent.setup_failed` handlers (`internal/webhook/http.go`),
  which look the StripePaymentMethod up by that metadata. No new webhook
  event is needed to make the payment method `Active`.
- `success_url` and `cancel_url` come from two new StripeProviderConfig
  fields. They point at the portal's "Card added" page.
- `expires_at` is 24 hours out, matching today's SetupIntent lifetime.
  When a session expires and the payment method is still waiting, the
  controller creates a new one and updates `hostedSetup`, the same way it
  recreates SetupIntents today.
- The session ID goes on StripePaymentMethod status beside the
  SetupIntent, so the controller can tell an expired session from a
  completed one.

### The "Card added" page

A public portal route, no sign-in needed, that says the card was added
and the person can go back to their terminal. `cancel_url` goes to the
same page with a "No card was added" message. Neither page reads anything
about the account, so neither needs the person signed in.

## 2. Billing creates billing accounts

### The controller

A new `OrganizationBillingAccountReconciler`, modelled on
`ProjectBillingBinder` (billing#209). For each Organization:

1. Skip it if it's annotated `billing.miloapis.com/auto-create=false`,
   for organizations nobody should be billed for.
2. Skip it if `organization-<name>` holds **any** billing account,
   whatever it's called. Older accounts don't use the name below, and an
   organization that already has an account is someone else's to manage.
   The list reads the API server, not the cache, so an account created a
   moment ago isn't missed.
3. Skip it until its contact details are complete (Milo's
   `ContactInfoIncomplete` reason). The account is created from them.
4. Create the account named as below, with `spec.contactInfo` copied
   from `spec.contactInfo` on the Organization (email, name, business
   name and address map one to one) and
   `defaultForNewProjects: true`, leaving everything else to billing's
   usual defaults. Annotate it
   `billing.miloapis.com/auto-created=true`.
5. On failure, return the error so controller-runtime backs off and
   retries. Milo keeps the organization at `BillingAccountMissing`
   meanwhile, which is what clients wait on.

Contact details are copied once. Later changes go on the billing account,
as they do today.

The controller has a dry-run mode, like the project binder, that logs the
organizations it would create an account for and creates nothing.

### The account's name

`<organization-name>`, which is already unique and a valid name, so it's
predictable from the organization alone. Today the portal names accounts
`ba-<slug of the display name>-<6 random characters>`
(`slugifyBillingAccountName`), which billing can't predict. That matters
for the switch-over.

### Switching over from the portal

The product doc said billing would use the portal's name so a race ends
in `AlreadyExists`. The portal's random suffix makes that impossible, so
the portal changes first:

1. **Portal: predictable name.** Onboarding names the account after the
   organization. Today it already treats a 409 on its own account name as
   success and skips rollback once any account exists, so it's safe when
   billing gets there first.
2. **Billing: dry run in production.** Logs which existing organizations
   would get an account. Expect only organizations abandoned partway
   through onboarding.
3. **Billing: on.** A race now ends in one create failing with
   `AlreadyExists`, which both sides treat as done. Step 2 of the
   controller covers older accounts with other names.
4. **Portal: stop creating.** Onboarding waits for Milo's
   `OnboardingComplete` to move past `BillingAccountMissing` instead of
   creating the account, and drops its rollback. The organization can
   always be finished later, because billing keeps retrying.

## 3. datumctl onboarding

All native `datumctl`, not a plugin:

- **Login with no organization** saves the session and carries on to the
  steps below instead of opening the portal and returning an error.
- **Terms and country.** Show the portal's text and links ("By
  continuing, you agree to Datum's Terms of Service and Privacy Policy,
  and to receive periodic emails with updates."), ask for the country,
  and save both with the same user update the portal makes.
  `--accept-terms` is for agents, which pass it only after showing the
  person and asking. Where the agreement enhancement's
  `DocumentAcceptance` is available, record the acceptance there with a
  `CLI` method, so it's clear how and when it was accepted.
- **Account check.** Read the user's fraud status and use the portal's
  messages: wait while the check runs (with a timeout) or the email is
  unverified, stop for a review or a suspension.
- **Invitations.** List pending invitations and organizations the
  person's email domain can join, before offering to create one. Joining
  finishes setup only if that organization's billing is ready, so show
  its setup status after joining too.
- **`datumctl create organization`** creates the Organization on the
  person's control plane
  (`/apis/iam.miloapis.com/v1alpha1/users/<uid>/control-plane`) with
  `generateName: org-`, the display-name annotation and full contact
  details, including an address. It then waits for billing's account.
- **Setup status.** `datumctl get organizations` already shows the setup
  status. Add what's left to do and the command that does it, with JSON
  output an agent can act on.

## 4. Billing plugin commands

The plugin moves to the [`milo-os/cli-plugins`][cli-plugins] catalog
(the `datumctl-plugins` `plugins/billing.yaml` entry is deprecated). New
commands, each safe to re-run and each with `-o json`:

```sh
# Create a Hosted PaymentMethod, print its link, wait for Active.
datumctl billing payment-methods add [--wait] [--timeout 30m]

# Payment terms (BillingArrangementApplication).
datumctl billing payment-terms apply --legal-name … --type … --website … \
  --situation … [--invoice --ap-email … --spend … --po … --agreement …] \
  --authorized
datumctl billing payment-terms status
datumctl billing payment-terms withdraw
```

- `payment-methods add` reuses a payment method that's still waiting
  rather than creating another, and prints the current link (a fresh one
  if the old one expired).
- `payment-terms apply` refuses to run without `--authorized`, which the
  agent passes only after the person says they're authorized to apply for
  their organization.
- Plugins already run without datumctl's onboarding check, so these work
  before the organization is ready.

## 5. The onboard-org skill

`claude-plugin/skills/onboard-org` walks the flow: sign in (hand off to
`sign-in`), terms (show the text, ask), account check, invitations (ask
whether to join), create the organization, card or terms (ask; give the
person the link, or ask the authorization question), then the first
project once setup status says ready. Every question only the person can
answer is a stop in the skill, not a flag the agent fills in.

## Testing

- **billing:** CRD tests for `collection` (defaults, enum, immutable) and
  `hostedSetup` (https only). Controller tests for creating accounts:
  opt-out, an existing account under another name, incomplete contact
  details, `AlreadyExists`, retries. A chainsaw test for an organization
  getting its account.
- **stripe-provider:** unit tests for the Checkout params (metadata,
  address collection, URLs from config), expiry and recreation, and the
  webhook path finishing a hosted payment method. An e2e run against
  Stripe test mode, completing the Checkout page with a test card.
- **datumctl and the plugin:** fake-API tests for each command and each
  setup status.
- **End to end on staging:** a new user, driven by Claude Code with the
  skill, gets to a project with a test card, and separately to a pending
  terms application.

## Alternatives considered

- **Putting the link only on StripePaymentMethod.** Keeps it behind the
  narrower role, but every client then has to know which provider's
  resource to read, which is what `PaymentMethod` exists to hide.
- **A portal page that reuses Stripe Elements.** Less backend work, but
  the person signs in to the portal again, the step this is meant to
  remove.
- **Stripe shared payment tokens or Link's agent wallet.** Can't be saved
  for Stripe to charge monthly invoices. See the product doc.
- **Billing using the portal's random account name.** Not possible: it
  can't predict the suffix. Hence the predictable name.

[product-doc]: https://github.com/datum-cloud/enhancements/blob/main/enhancements/experiences/datumctl/agent-onboarding/README.md
[payment-methods]: ./payment-methods.md
[cli-plugins]: https://github.com/milo-os/cli-plugins
