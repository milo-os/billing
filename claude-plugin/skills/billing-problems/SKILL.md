---
name: billing-problems
description: Use when billing on Datum Cloud isn't working, such as a failed, declined or expired card, an overdue invoice, a billing account that is suspended or stuck provisioning, or a project that can't be created or was suspended for billing. Reads the account, its payment methods and its invoices with datumctl, then names the cause and what fixes it.
---

# Diagnose a billing problem

Read three things in order, then name the cause and the fix. You can read
billing from the terminal but not change it: fixes happen on the
organization's **Billing** page in the Datum Cloud portal
(https://cloud.datum.net).

## Before you start

- `datumctl billing --help` should list `account`. If datumctl doesn't know
  `billing`, run `datumctl plugin install billing`; if `account` is missing,
  run `datumctl plugin upgrade billing`.
- The billing account belongs to the organization. Reading it needs an
  organization role, even when the project's usage is readable. A permission
  error means the signed-in user doesn't have one.
- Pass `--org` or `--project` to read another scope than `datumctl ctx`
  shows, and `--account` when the organization has several billing accounts.

## Steps

1. **The account.** Note its phase (Provisioning, Ready, Suspended or
   Archived) and anything it reports as not right. That usually names the
   cause.

   ```sh
   datumctl billing account
   ```

2. **The payment methods.** Find the default one and its status, a failed
   one's reason, an expired card, and whether another active method could
   become the default.

   ```sh
   datumctl billing payment-methods
   ```

3. **The invoices.** Look for PastDue, then Open. For each, give its number,
   period, amount due, due date and link.

   ```sh
   datumctl billing invoices
   ```

4. **Say the cause and the fix.**

   | What you find | Fix |
   | --- | --- |
   | The default card failed, was declined or has expired | Add a new payment method and make it the default, on the Billing page's Payment Methods tab. |
   | A payment method is Pending or AwaitingConfirmation | Finish confirming it in the portal. Until it is Active it can't be charged. |
   | No payment method, and the account isn't ready | Add one. An account needs an active default payment method, or approved payment terms, before projects can use it. |
   | An application for payment terms is under review | Nothing to do but wait for Datum's decision. A card added now works in the meantime. |
   | Payment terms have ended | Add a card, or apply to renew the terms, on the Billing page. |
   | An invoice is Open or PastDue | Pay it from its link. On payment terms, pay it the way the invoice says (bank transfer, ACH or wire). |
   | The account or a project is suspended | Pay every unpaid invoice and fix the default payment method. A project suspended for billing comes back by itself once payment is sorted out. If it doesn't, or the suspension is for another reason, contact support@datum.net. |
   | The account is Archived | It is closed and read-only. Contact support@datum.net. |

5. **Say who can fix it.** Changing payment methods needs someone with an
   organization role that can edit billing.

## Rules

- Never ask for, or repeat, a full card or bank account number. Brand or
  bank and the last four digits identify one.
- Cards on file aren't charged while payment terms are active, so a failed
  card is not the cause of an overdue invoice on those accounts.
- Refer to an invoice by its number, quoted exactly as shown, never by its
  resource name.
- Don't guess when an account will be suspended or reinstated. Say what is
  unpaid and what the account reports.
