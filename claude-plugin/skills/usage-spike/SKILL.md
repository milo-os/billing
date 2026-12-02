---
name: usage-spike
description: Use when someone sees their Datum Cloud usage or spend jump, or asks when or why a meter changed. Finds the meter, the day it started and the project, region, load balancer or model behind it with datumctl billing usage.
---

# Investigate a usage spike

Work from the meter, to the day, to the dimension. All of it only reads.

## Steps

1. **Which meter.** If they name a resource rather than a meter, list the
   meters and pick the one that measures it. The list also gives each
   meter's unit, aggregation and dimensions.

   ```sh
   datumctl billing meters
   ```

   If datumctl doesn't know `billing`, run `datumctl plugin install billing`.

2. **Which day.** Read daily usage over a range that covers the change, with
   a few days either side. `--to` is exclusive. Find the day the meter leaves
   its usual level.

   ```sh
   datumctl billing usage --daily --from 2026-11-01 --to 2026-11-15
   ```

   The command reads every meter; read the rows for yours, or filter
   `-o json`.

3. **Which dimension.** Break the same meter down over the spike days by the
   dimension most likely to explain it: `project_name` across an
   organization, `httproute_name` (which load balancer) or `region` for
   networking, `runtime_class` for compute, `model` for the assistant. Use
   only dimensions the meter lists.

   ```sh
   datumctl billing usage --by httproute_name --from 2026-11-08 --to 2026-11-11
   datumctl billing usage --by httproute_name --daily --from 2026-11-01 --to 2026-11-15
   ```

   If one value accounts for the jump, that is the source. If none does, try
   the next dimension.

4. **What changed.** If you have activity or audit log tools (the
   `milo-activity` plugin, or datum-mcp's activity tools), look at what was
   created or changed in that project on or just before the first spike day.
   For a load balancer, its access logs show the traffic itself.

5. **Report** when it started, how large it is against the usual level, what
   drives it, and whether it is still going on.

## Rules

- A meter marked `latest` or `peak` is a gauge. A rise means more is
  allocated, not that more was consumed that day. Say it that way, and never
  add gauge readings across days.
- Daily and broken-down views show usage, not spend. For what the spike
  costs, read the meter's spend for the whole period with
  `datumctl billing usage`, and don't work out a per-day cost yourself: tiered
  prices make it wrong.
- With a project selected (`datumctl ctx`), only that project's usage is
  read. Pass `--org` to look across the organization.
- A meter with no usage in the range is hidden; `--all` shows it.
