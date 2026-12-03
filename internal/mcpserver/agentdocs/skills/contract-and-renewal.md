# Answer a contract or renewal question

Use when someone asks what is in their contract, what they committed to,
when it started or ends, whether it renews, or what happens when the term is
up.

1. Call get_billing_account and read its contract.
   - No contract field: the account has no contract. It pays for usage at
     its plan's prices (list_prices) with no term or commitment. Say that,
     and stop here unless they ask about prices.
   - started is false: the contract is agreed but not in effect until
     startsAt; until then the account is billed as before.
   - stopped is true: the contract has ended; give the date from its
     summary and say the account is billed at its plan's prices since.
2. Answer from the contract's own words. Its summary and its term's summary
   are written to be quoted: when it started, the term's length and end, and
   what happens then.
   - atEnd Renew: it renews by itself for renewMonths at a time, at the same
     prices.
   - atEnd MonthToMonth: after the term it carries on a month at a time, at
     the same prices, until something else is agreed.
   - atEnd Stop: the contract's charges end on that date and the account
     moves to plan prices. stopsAt is the date when one is set.
   - phase MonthToMonth: the term has already ended and the contract is
     running month to month now.
   - No term: the contract runs until it is changed.
3. For what the contract costs, list its fees: name, price, and how each is
   billed (Once, In advance, In arrears), with duration or endsAt when a fee
   has an end. Prices are before discounts; when a fee has a discount, give
   priceAfterDiscount too. If usageBilled is true, add that usage is billed
   on top at the account's rates (list_prices with type usage).
4. If the term's renewalDue is true, say so and give its notice: the term
   ends on endsAt, and what happens next is agreed with Datum through the
   customer's account manager.
5. If payment terms are involved, check invoiceArrangement: endsWithContract
   means the invoice terms last as long as the contract and end when it
   stops.
6. Say what you can't do: contracts are agreed with Datum, so the assistant
   and the portal can't renew, change or cancel one. Point them to their
   account manager.

Give dates as written, and don't work out notice periods or cancellation
deadlines: the tools don't carry them. Never guess at terms that aren't in
the result.
