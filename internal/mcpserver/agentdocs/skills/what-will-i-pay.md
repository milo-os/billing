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
   - get_billing_account's contract, if there is one: its recurring fees,
     after their discounts, billed in advance or in arrears.
   - The period isn't over, so usage will keep adding to it. Don't project
     the rest of the period unless they ask; if they do, scale the spend so
     far by the share of the period that has passed and say that is all it
     is.
   - Taxes are added on the invoice and aren't in any of these figures.
6. For "what would it cost if I used N of something", multiply the rate from
   list_prices, walking the tiers in order, then take off discountPercent.
   Show the working and call it an estimate: tiers count the whole billing
   account's usage in the period, so usage already metered moves the
   starting tier.

Use figures as the tools display them, and never quote a price from memory
or from datum.net/pricing. For usage already metered, always
prefer usage_summary's spend to your own arithmetic: it prices tiers and
discounts exactly as the invoice does.
