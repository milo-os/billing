# The public price list

How to edit the public price list, and how to show it on a page. It's for
the people who build the pricing page, the portal and the staff portal, and
for staff who keep the list current.

The price list is a `PriceList` resource named `public`. Staff write its
`spec`: the sections, the items and their wording. Billing writes its
`status`: the same layout with every price filled in from the default
Offer. A page reads only the status.

## Where the prices come from

The default Offer is set on billing's service configuration in
service-catalog. On staging today it's `payg-v7`:

```sh
datumctl get serviceconfigurations.services.miloapis.com billing-miloapis-com \
  --platform-wide -o jsonpath='{.spec.defaultOffer}'
```

The spec never holds a rate. A priced item names a price in the default
Offer, usually by the meter it bills, and billing copies that price into
the status. When staff make a new Offer the default, every item picks up
the new rates within about a minute, with no edit to the price list.

Editing the price list changes what the page shows. It never changes what
anyone is billed.

## Editing the list

The staff portal doesn't edit price lists yet, so use datumctl. You need
the Price List Admin role (`billing.miloapis.com-price-list-admin`) at
platform scope. Anyone signed in can read the list.

```sh
datumctl get pricelist public --platform-wide -o yaml > pricelist.yaml
# edit spec in pricelist.yaml
datumctl apply -f pricelist.yaml --platform-wide
datumctl get pricelist public --platform-wide
```

The last command prints the Offer and two conditions. Both should say
`True`:

| Condition | `False` means | What to do |
|---|---|---|
| `Ready` | Billing can't read the default Offer. The page keeps the last prices. | Check the default Offer exists and is published. |
| `Complete` | An Offer price is on no item and isn't hidden, or an item has no price. | Read `status.unlistedPrices` and `status.itemsWithoutPrice`, then add an item, hide the price, or fix the item. |

`Complete` turns `False` most often after a new default Offer adds a
price. The page still works, but the new price isn't on it.

### The spec, item by item

Each item has a `kind`:

| Kind | Use it for | Price comes from |
|---|---|---|
| `Priced` | Anything the Offer bills | The Offer, through `price.metric` (usage) or `price.servicePricing` (a fee) |
| `Free` | Something we don't charge for and never will, such as data received | `freeLabel`, default "Free" |
| `Announced` | Something coming soon, with a price we've announced but don't bill yet | `announcedPrice`, written by hand |

Other fields on an item: `title`, `description`, `tooltip`, `badge` (such
as "Soon"), `price.match` (show one dimension's rate only),
`contactUsAbove` (usage above which the page says "contact us"), and
`priceDisplay` (replaces the headline price text).

`spec.hiddenPrices` names Offer prices to leave off the page. A hidden
price is still billed, estimates still use it, and it's still readable in
`status.hiddenPrices`. Hiding is layout, not secrecy.

### Don't write prices in text

Billing never checks the words staff write against the Offer. Text that
quotes a price goes stale the moment the price changes:

| Written | When the price changes |
|---|---|
| "Free" or an amount in `description` or `tooltip` | Stays, next to a different real price. |
| `priceDisplay: Free` | Replaces the headline, so the page says "Free" while we bill. |
| A `Free` item for something the Offer bills | The Offer's price shows up as unlisted and `Complete` turns `False`, so at least staff see it. |

Leave prices, allowances and discounts out of the wording. The status
already carries them as data, and the page can write its own text from
that data (see below), which stays right when the Offer changes.

## Showing the list

Read `status.sections`, in order, and each section's `items`, in order.
Ignore `spec`.

```sh
datumctl get pricelist public --platform-wide -o json | jq .status
```

`status.observedGeneration` is the spec generation the status was built
from. Right after an edit it can lag `metadata.generation` for a moment.

### One item in status

Every item has `name`, `kind`, `title` and `display`, the headline price
text. `description`, `tooltip` and `badge` come through from the spec as
written.

| `kind` | `display` is | Also set |
|---|---|---|
| `Priced` | Built from the Offer, or `priceDisplay` if staff set one | `price`, and `contactUsAbove` and `contactUsNote` if set |
| `Free` | The free label | Nothing else |
| `Announced` | The announced price | `notBilled: true`. Don't add it to estimates. |

A `Priced` item's `price` holds the exact Offer price. Amounts and rates
are decimal strings in `currency`, never rounded:

```yaml
price:
  displayName: ALB Egress
  currency: USD
  pricingUnit: GB
  discountPercentage: 100
  rates:
  - tiers:
    - {from: "0",     upTo: "200",    rate: "0",    range: "0 – 200 GB",      display: Free}
    - {from: "200",   upTo: "10240",  rate: "0.05", range: "200 – 10,240 GB", display: $0.05 per GB}
    - {from: "10240", upTo: "153600", rate: "0.04", range: "10,240 – 153,600 GB", display: $0.04 per GB}
    - {from: "153600",                rate: "0.03", range: "153,600 GB+",     display: $0.03 per GB}
```

Shapes a price can take:

| Shape | How to tell | What to show |
|---|---|---|
| One flat rate | `price.display` is set | `price.display`, and `price.perHour` if set |
| A rate per dimension value | Several `rates`, each with `for` | One row per rate: `for`, then its `display` and `perHour` |
| Tiers | `rates[0].tiers` | One row per tier: `range`, then `display` |
| A fee | `amount` is set | `price.display`, such as "$1,200 / month" |

The headline `display` summarises the shape: "Varies by runtime_class"
for per-value rates, "From $0.03 per GB" for tiers (the lowest rate above
zero), or the single rate's text.

### Free prices

Billing writes "Free" in a `display` whenever the rate behind it is zero:

| Where | When |
|---|---|
| `tiers[].display` | That tier's `rate` is "0": a free allowance |
| `price.display`, `rates[].display` | A flat rate is "0" |
| The item's `display` | Its only rate is zero, or every tier is |

To write your own text, test the number, not the word. Check `rate` or
`flat` against zero, since the word could change or be translated. Some
text a page can build from the data:

| Data | Text |
|---|---|
| First tier `rate: "0"`, `upTo: "200"`, unit GB | "First 200 GB free each month". Tiers count usage across the billing account each month. |
| Every tier zero, or flat "0" | "Free" |
| `kind: Free` with a `freeLabel` | The label as written |

Because the text comes from `upTo`, it follows the Offer: if the
allowance becomes 500 GB, the page says 500 GB.

### Discounts

`price.discountPercentage` is the Offer's discount on that price, a whole
number. Every `display`, `rate`, `flat` and `amount` is the price before
the discount. Billing never writes the discount into any text, so a
100% discount still shows "$3.00 per million tokens".

The page decides whether and how to show it. Some options:

| `discountPercentage` | Possible text |
|---|---|
| Unset | Nothing |
| 1 to 99 | "$3.00 per million tokens, 20% off", or the price struck through with the discounted price beside it |
| 100 | "Free during the beta", with the list price beside it so people know what's coming |

Work out a discounted price from the decimal strings, not from `display`.
Use a decimal library rather than floats, since rates go down to
fractions of a cent.

Today's tools don't show the discount on public prices.
`datumctl billing prices --public` heads its table "before discounts and
taxes" and has no discount column. The assistant gets the percentage but
is told to quote the price and not promise the discount. A discount on
the default Offer can end with no notice, so a page that shows one needs
a product decision first.

### Contact us and announced items

When `contactUsAbove` is set, show `contactUsNote` ("Above 100 TB a
month: contact us for volume pricing.") near the price. Usage above it is
still billed at the Offer's rate, so an estimate shouldn't stop there.

An `Announced` item has `notBilled: true`. Show its `display` and its
`badge`, and leave it out of any cost estimate.

### Hidden and unlisted prices

`status.hiddenPrices` are prices off the page that we still bill. A
calculator or estimate should price them. A pricing page shouldn't list
them.

`status.unlistedPrices` and `status.itemsWithoutPrice` are for staff. A
page can ignore them. Nothing in them is on the page until staff fix it.

## Other ways to read it

These arrive with the change that adds public prices to datumctl and the
assistant.

| Tool | Command or name |
|---|---|
| datumctl | `datumctl billing prices --public`, `-o json` for the data |
| The assistant | `list_public_prices` |
| An account's own prices against the list | `datumctl billing prices` adds a STANDARD column where the account's price differs |

The field reference is in `api/v1alpha1/pricelist_types.go`, and a
commented example is in `config/samples/billing_v1alpha1_pricelist.yaml`.
