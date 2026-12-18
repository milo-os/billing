# Answer a question about services, a contract or a renewal

Use when someone asks what they have with Datum, where it is, what they
committed to, when something renews or ends, or what is in their contract.

1. Call get_billing_account and read its services. Each is one thing the
   account has besides usage, such as two racks in Dallas.
   - No services: the account has none. It pays for usage at its plan's
     prices (list_prices). Say that, and stop here unless they ask about
     prices.
2. Answer from the services. Name each with its location's city, how many and
   its price, and group them by city when there are several places.
   - renewsAt is the day its next period starts, so that's when it renews.
     When it's the same day as startsAt, the service hasn't started yet.
   - lastDay is the last day the account has it. Without one, it carries on
     until it's changed.
   - No renewsAt and a lastDay: it's been cancelled or has run its course, and
     stays until then. It doesn't renew.
   - type OneTime: it's charged once and doesn't renew. servicePeriod is when
     the work is done, when that isn't the day it's charged.
   - billed says when each period is invoiced: in advance, at its start, or in
     arrears, at its end. lastBilledPeriod is the last one invoiced.
3. Each service has its own dates. Don't give one renewal date or end date for
   the whole account unless they're all the same.
4. Prices are before discounts; when a service has a discount, give
   priceAfterDiscount too. A change to how many or the price shows straight
   away, and is billed from the next renewal.
5. If payment terms are involved, check invoiceArrangement.
6. Say what you can't do: services are agreed with Datum, so the assistant and
   the portal can't add, renew, change or cancel one. Point them to their
   account manager.

Give dates as written, and don't work out notice periods or cancellation
deadlines: the tools don't carry them. Never guess at terms that aren't in
the result.
