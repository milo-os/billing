---
name: invoices
description: Use when someone asks about their Datum Cloud invoices, such as listing them, whether one is paid or overdue, how much is due and when, where to view, download or pay one, or why an invoice doesn't match their usage. Reads them with datumctl billing invoices.
---

# Invoices

## Steps

1. List the account's invoices, newest first:

   ```sh
   datumctl billing invoices
   datumctl billing invoices -o json      # for scripts, or to pick fields
   ```

   If datumctl doesn't know `billing`, run `datumctl plugin install billing`;
   if `invoices` is missing, run `datumctl plugin upgrade billing`. Invoices
   belong to the organization's billing account: pass `--org` or `--project`
   for another scope, and `--account` when the organization has several
   billing accounts. `datumctl billing invoices --help` lists any filters.

2. Answer from what it shows: the invoice's number, the period it covers,
   its status, total, amount due, due date and link.

3. To view, download or pay an invoice, give its link. It opens the
   invoice's hosted page, which has the line items and the PDF and takes
   payment. An invoice can't be paid from the terminal.

## Reading an invoice

| Status | Meaning |
| --- | --- |
| Open | Issued, payment outstanding, including while a payment is processing. |
| PastDue | Not paid by its due date. |
| Paid | Paid in full. |
| Void | Cancelled or written off. Nothing is owed. |

- **Total** is what the invoice charges. **Amount due** is what is left to
  pay, after payments and credits.
- Quote an invoice number exactly as the command shows it. The billing
  provider assigns it, so its format can differ: `1042-0003` and
  `DATUM-0042` are equally valid. Don't parse it, reformat it, or work out
  what its parts mean. Always name an invoice by its number, not its
  resource name.
- The line items are on the hosted page, not in the command's output. For
  the usage behind an invoice, read the same period:
  `datumctl billing usage --from <period start> --to <period end>`.

## When the answer isn't there

- **No invoice for this month yet.** An invoice is issued once its billing
  cycle closes. The current cycle's charges show as spend in
  `datumctl billing usage`, not as an invoice.
- **The invoice differs from the spend.** Spend is usage after the plan's
  discounts. The invoice adds taxes and any fees for services, takes off
  credits, and applies any minimum commitment.
- **When is it due.** The due date comes from the account's payment terms:
  `datumctl billing account` shows the invoice day, frequency and the days
  allowed to pay.
- **It is overdue, or a payment failed.** Use `billing-problems`.
- **A problem is reported on the invoice,** such as a currency that doesn't
  match the account's. Pass it on as written and point them to
  support@datum.net.
