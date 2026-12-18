---
name: explain-spend
description: Use when someone asks what they are spending on Datum Cloud, what they are paying for, why the bill is what it is, or which service, project or meter the money goes to. Reads usage and spend for a billing cycle with datumctl billing usage, and shows how tiers made up a charge with datumctl billing estimate.
---

# Explain spend

Every Datum service reports what a project consumes on meters, and
`datumctl billing usage` prices that usage the way the invoice will.

## Before you start

1. `datumctl billing --help` should list `usage`. If datumctl doesn't know
   `billing`, run `datumctl plugin install billing`.
2. `datumctl ctx` shows the active organization and project. With a project
   selected, usage covers that project only; otherwise the whole
   organization. `--org` and `--project` read another.
3. Everything here only reads.

## Steps

1. Read the period they mean. The default is the current billing cycle:

   ```sh
   datumctl billing usage                       # current billing cycle
   datumctl billing usage --cycle previous
   datumctl billing usage --from 2026-10-01 --to 2026-11-01   # --to is exclusive
   ```

2. Lead with the total (`Spend this period`) and the two or three meters that
   make up most of it. Leave out meters with usage but no spend unless they
   ask about everything.
3. For the meter that costs the most, find what drives it. Pick a dimension
   that meter has (`datumctl billing meters` lists them): `project_name`
   across an organization, `region` for networking and compute,
   `httproute_name` for one load balancer, `model` for the assistant.

   ```sh
   datumctl billing usage --by project_name
   ```

4. If they ask whether spend is going up, compare with `--cycle previous`
   meter by meter. The current cycle is still running, so say how far through
   it is before comparing it with a whole one.

## Reading the figures

- **Spend is after the plan's discounts, and before taxes, credits and
  minimum commitments.** The invoice can differ for those reasons, and
  because fees for services, such as racks, are not usage. `-o json` gives each meter's
  `amount`, and `amountBeforeDiscounts` and `discountAmount` when a discount
  applies.
- Spend is per meter for the whole period. `--by` and `--daily` show usage
  only.
- A meter with usage and no spend has no price on the account's plan.
- `unavailable` means the price couldn't be worked out. Say so; never
  estimate it.
- A value marked `latest` or `peak` is a level (allocated CPU, active DNS
  records), not an amount used. Never add those across days.
- A project's spend is priced as if it were the billing account's only
  usage, so with tiered prices the projects don't always add up to the
  organization's figure.
- Quote figures as the command shows them; don't recompute them.

## Showing the working

If datumctl says `estimate` is unknown, run `datumctl plugin upgrade
billing`; if it's still unknown, the command isn't released yet, so explain
the charge from the rate and tiers `datumctl billing prices` gives instead.

To show how a meter's spend came about (the usage in each tier and what each
came to), run `datumctl billing estimate` with that meter's usage for the
period, in the price's unit:

```sh
datumctl billing estimate --usage 'networking.datumapis.com/gateway/egress-bytes=800GB' -o json
```

Its `bands` give each tier's usage, rate and amount. The spend from
`datumctl billing usage` is what is billed; the estimate only shows how the
tiers split it. If the two differ, give the spend, and say the working is
approximate: usage is converted from the meter's unit by a factor the prices
don't show, and a period can be invoiced in parts.

For what a unit costs, use `prices-and-credits`. For a jump in usage, use
`usage-spike`.
