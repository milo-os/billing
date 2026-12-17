# Work out what someone will pay

Use when someone asks what something costs them, what their rates or
discounts are, how much credit they have, or what their next invoice will
come to.

1. For "what does X cost" or "what are my rates", call list_prices, with
   search for the service or meter they mean (e.g. egress, compute, dns).
   - Quote the price as written. For tiers, give each range and its price,
     and point out a "Free" tier as the allowance. For a per-second rate,
     lead with perHour.
   - Prices are the account's own and are before discounts and taxes. When
     discountPercent is set, say what comes off; for a fee, give
     priceAfterDiscount.
   - Lead with the account's own price. Where a price has standard, give it
     after, labelled as the standard public price. It can be higher or lower
     than the account's; say so neutrally, don't advise switching, and point
     to support for a plan change. If the notes say the account's prices are
     the standard prices, say so when asked how they compare.
   - If the list is empty, the account's prices aren't published; if the
     person can't read the billing account, the error says so. Either way,
     call list_public_prices, give the public price and say it is Datum's
     public price, not their account's.
2. For "what are your public prices for X" or "what would a new customer
   pay", call list_public_prices with search. Say these are Datum's public
   prices, what a new customer pays, not the account's. They are before any
   discount; quote the price and don't promise a discount. An item with
   notBilled is announced and isn't billed yet; give a contactUsNote as
   written.
3. For "what discount do I get", call get_billing_account and read
   discounts: one percentage for everything, or the discounted prices. No
   discounts field means none.
4. For "how much credit do I have" or "what do I owe", call get_balance.
   Give creditRemaining and amountOwed, then the credits that matter: what
   is left of each and when it expires, soonest first. If amountOwed is
   above zero, call list_invoices with status PastDue, then Open, for the
   invoices and their links.
5. For "what will my next invoice be", put it together and call it an
   estimate:
   - get_balance's currentPeriod: usage spend so far this period, the credit
     expected to cover it, and what would be due if invoiced now.
   - get_billing_account's services, if there are any: those that renew
     before the next invoice date, after their discounts. Each has its own
     renewsAt. A one-time service goes on once, when its date has come. With a
     contract instead, its recurring fees.
   - The period isn't over, so usage will keep adding to it. Don't project
     the rest of the period unless they ask; if they do, scale the spend so
     far by the share of the period that has passed and say that is all it
     is.
   - Taxes are added on the invoice and aren't in any of these figures.
6. For "what would it cost if I used N of something" or "what would a
   design cost for a month", call estimate_cost with one usage entry per
   kind of usage. Don't do the sums yourself: it splits usage into tiers,
   applies free allowances and discounts, and rounds each tier the way the
   invoice does.
   - Name each entry by its price list item (egress, as
     list_public_prices names it), or by its meter or price as list_prices
     gives them.
   - Give the quantity in the price's unit. Data units work as the price
     tables count them: a TB is 1,000 GB and a TiB 1,024 GiB (600TB). For a price over time, a time unit means the thing times
     hours: 4380h of a per-second vCPU price is 4,380 vCPU-hours, six vCPUs
     running a 730-hour month. Work out that product for a design (three
     2-vCPU instances all month is 4380h); never pass wall-clock hours for
     several of something. K, M, B and T, in capitals, work for counts
     (50M); a lower-case m is refused as it could be minutes or months.
   - Usage of an item the public price list calls free counts as nothing,
     and an announced item as not billed yet, only in a public estimate.
     For an account's estimate, name such usage by its meter.
   - Where a rate depends on a dimension (region, model), pass it in
     dimensions, e.g. {"region": "eu"}. Without it the rate for everything
     else applies; if there is none, that usage comes back unpriced.
   - Usage of the same rate is added together, so two workloads share one
     free allowance, as on the invoice.
   - Fixed fees are left out unless you pass includeFees: true. Pass it only
     when they ask what the whole month comes to; recurring fees then count
     as a month's share, and one-time fees are listed but not counted.
   - For a design, work out what it's billed for, including what they
     didn't mention (traffic, requests, addresses), ask only about what moves
     the bill (traffic, hours, size), and state every assumption. Give a low,
     expected and high figure by varying those assumptions, never the
     prices.
   - Read complete: false as a subtotal, never a total. List what it
     couldn't price and why.
   - Give the notes as they are: how it rounds, where an invoice can differ,
     that it is before tax and credits and isn't a quote.
   - For public prices pass public: true, and say the figures are Datum's
     public prices, not the account's. On an account's estimate, a line's
     standard is the public price for the same usage; give it after the
     account's own, labelled as the standard price.
   Show the working from the result's bands (each tier's usage, rate and
   amount) and call the figure an estimate.

Use figures as the tools display them, and never quote a price from memory
or from datum.net/pricing. For usage already metered, always
prefer usage_summary's spend to your own arithmetic: it prices tiers and
discounts exactly as the invoice does.
