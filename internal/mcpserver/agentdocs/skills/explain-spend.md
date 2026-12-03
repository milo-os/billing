# Explain this project's spend

Use when someone asks what they are paying for, why the bill is what it is,
or where their spend goes.

1. Call usage_summary for the period they mean (default: the current billing
   cycle). Note the period label and whether the cycle is still in progress.
2. Rank the meters by spend. Lead with the total and the two or three meters
   that make up most of it; mention meters with usage but no price only if
   they ask about everything. When the total has a summary, a discount took
   something off: give it as written, e.g. "$0 after a $412.30 discount
   (100% off $412.30)", and rank the meters by their amount before discounts
   if the discount leaves them all at or near $0.
3. For the meter driving most of the spend, call usage_breakdown with the
   dimension that explains it best: region for networking and compute, model
   for the assistant, httproute_name for a single ALB. Name the biggest
   contributors.
4. If they ask whether spend is going up, call usage_summary with
   cycle: previous and compare meter by meter. For a cycle still in progress,
   say how far through it is rather than comparing a partial cycle to a whole
   one as if they were equal.
5. State the caveats that apply: spend is after the plan's discounts and
   before taxes, credits and minimum commitments; gauge meters (marked
   latest or peak) are levels, not amounts;
   spendUnavailable means the price couldn't be worked out, so don't estimate
   it.

6. If they ask why a meter costs what it does, call list_prices with search
   for that meter: its rate, tiers and discount explain the figure. If they
   ask what they will actually be charged, call get_balance: credit may
   cover some or all of the spend.

Answer with figures from the tools as they display them, not recomputed ones.
