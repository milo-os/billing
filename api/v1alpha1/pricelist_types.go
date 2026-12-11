// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PublicPriceListName is the name of the PriceList that the pricing page,
// the cloud portal, datumctl and the assistant read as the public price
// list.
const PublicPriceListName = "public"

// PriceListConditionComplete is False on a PriceList while one of the
// Offer's prices is neither shown nor hidden, or an item has no price.
const PriceListConditionComplete = "Complete"

// PriceListItemKind says where an item's price comes from.
// +kubebuilder:validation:Enum=Priced;Announced;Free
type PriceListItemKind string

const (
	// PriceListItemKindPriced shows a price from the Offer: what we bill
	// for it. It follows the Offer when the price changes.
	PriceListItemKindPriced PriceListItemKind = "Priced"

	// PriceListItemKindAnnounced shows a price written in the list,
	// because we don't bill it yet. Estimates never price it.
	PriceListItemKindAnnounced PriceListItemKind = "Announced"

	// PriceListItemKindFree shows the item as free, with no price.
	PriceListItemKindFree PriceListItemKind = "Free"
)

// PriceListSpec is the layout and wording of a price list: its sections,
// their items, and which of the Offer's prices are left off the page.
//
// Nothing in the spec is a rate. A priced item names a ServicePricing in
// the default Offer, and the controller copies that price into status.
// Editing a PriceList changes what is shown, never what is billed or
// estimated.
//
// A PriceList always shows the default Offer, which is what any new
// customer is billed, so anyone signed in may read every PriceList. It
// never holds an account's own prices.
type PriceListSpec struct {
	// Sections are the page's sections, in the order they're shown.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	Sections []PriceListSection `json:"sections,omitempty"`

	// HiddenPrices names the Offer's prices that are left off the pricing
	// page, the same way an item names its price. Hiding is about the page's
	// layout, not secrecy: a hidden price is still in status.hiddenPrices,
	// with its full price, which everyone who can read the PriceList sees,
	// and datumctl, the assistant and estimates use it. A price that mustn't
	// be public doesn't belong in the default Offer.
	//
	// An entry that doesn't name one of the default Offer's prices, or names
	// a usage price by its ServicePricing instead of its meter, hides
	// nothing.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	HiddenPrices []PriceListPriceSelector `json:"hiddenPrices,omitempty"`
}

// PriceListSection is one section of the page, such as "Networking".
type PriceListSection struct {
	// Name identifies the section. It isn't shown.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Title is the section's heading.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Title string `json:"title"`

	// Description is shown under the heading. It may hold Markdown links.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description,omitempty"`

	// Items are the section's items, in the order they're shown.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=name
	Items []PriceListItem `json:"items,omitempty"`
}

// PriceListItem is one row of the page, such as "Egress data".
//
// +kubebuilder:validation:XValidation:rule="self.kind == 'Priced' ? has(self.price) : !has(self.price)",message="price is required for a Priced item and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="self.kind == 'Announced' ? has(self.announcedPrice) : !has(self.announcedPrice)",message="announcedPrice is required for an Announced item and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="!has(self.freeLabel) || self.kind == 'Free'",message="freeLabel is only allowed on a Free item"
// +kubebuilder:validation:XValidation:rule="!has(self.contactUsAbove) || self.kind == 'Priced'",message="contactUsAbove is only allowed on a Priced item"
// +kubebuilder:validation:XValidation:rule="!has(self.priceDisplay) || self.kind == 'Priced'",message="priceDisplay is only allowed on a Priced item"
type PriceListItem struct {
	// Name identifies the item. It's unique across the whole list and isn't
	// shown.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// Kind says where the item's price comes from: Priced from the Offer,
	// Announced from announcedPrice, or Free.
	//
	// +kubebuilder:validation:Required
	Kind PriceListItemKind `json:"kind"`

	// Title is the item's name on the page.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Title string `json:"title"`

	// Description is shown under the title. It may hold Markdown links.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description,omitempty"`

	// Tooltip is the item's help text.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1024
	Tooltip string `json:"tooltip,omitempty"`

	// Badge is a short label beside the title, such as "Soon".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=32
	Badge string `json:"badge,omitempty"`

	// Price names the Offer's price a Priced item shows.
	//
	// +kubebuilder:validation:Optional
	Price *PriceListPriceRef `json:"price,omitempty"`

	// PriceDisplay replaces how a Priced item's price is written on the
	// page, such as "From $0.03 per GB". The exact price is still given
	// beside it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	PriceDisplay string `json:"priceDisplay,omitempty"`

	// ContactUsAbove is the usage, in the price's pricing unit, above which
	// the page says "Contact us" in place of the rate. It's wording only:
	// usage above it is still billed and estimated at the Offer's rate.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	// +kubebuilder:validation:MaxLength=32
	ContactUsAbove string `json:"contactUsAbove,omitempty"`

	// AnnouncedPrice is the written price of an Announced item, such as
	// "$0.10 per GB". It isn't billed, and estimates don't price it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	AnnouncedPrice string `json:"announcedPrice,omitempty"`

	// FreeLabel is how a Free item's price is written. Defaults to "Free".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	FreeLabel string `json:"freeLabel,omitempty"`
}

// PriceListPriceSelector names one of the default Offer's prices: a usage
// price by the meter it bills, a fee by its ServicePricing name.
//
// A usage price is named by its meter because the meter stays the same when
// the price changes: a new price is a new ServicePricing (compute-vcpu-v2)
// in a new Offer, and an Offer prices each meter only once. So an item
// named by meter shows the new rate as soon as the new Offer is the
// default, with no edit.
//
// A fee bills no meter, so it can only be named by ServicePricing, and a new
// fee price is a new name. Until staff point the item or hidden entry at the
// new name, the item is left off the page and the new fee is unlisted, so
// the Complete condition says so.
//
// +kubebuilder:validation:XValidation:rule="has(self.metric) != has(self.servicePricing)",message="exactly one of metric or servicePricing must be set"
type PriceListPriceSelector struct {
	// Metric is the meter a usage price bills, e.g.
	// "compute.datumapis.com/instance/cpu-allocated".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Metric string `json:"metric,omitempty"`

	// ServicePricing is a fee's ServicePricing name, as the Offer's snapshot
	// has it. Use it only for a OneTime or Recurring fee, which bills no
	// meter, or for a usage price that names no meter.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ServicePricing string `json:"servicePricing,omitempty"`
}

// PriceListPriceRef names the price a Priced item shows.
type PriceListPriceRef struct {
	PriceListPriceSelector `json:",inline"`

	// Match narrows the price to the rate for one dimension value, for a
	// pricing with a rate per value. Unset, every rate is shown.
	//
	// +kubebuilder:validation:Optional
	Match *DimensionMatch `json:"match,omitempty"`
}

// PriceListStatus is the price list as readers get it: the page's sections
// and items with the Offer's prices filled in.
type PriceListStatus struct {
	// OfferRef is the default Offer the prices came from.
	//
	// +kubebuilder:validation:Optional
	OfferRef *OfferReference `json:"offerRef,omitempty"`

	// ResolvedAt is when the list's prices or layout last changed.
	//
	// +kubebuilder:validation:Optional
	ResolvedAt *metav1.Time `json:"resolvedAt,omitempty"`

	// Sections are the page's sections and items, ready to show. An item
	// whose price the Offer no longer has is left out and listed in
	// itemsWithoutPrice.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Sections []PriceListSectionStatus `json:"sections,omitempty"`

	// HiddenPrices are the Offer's prices left off the page, resolved in
	// full like a shown item's price. They're still billed, estimates price
	// them, and everyone who can read the PriceList sees them.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	HiddenPrices []PriceListPrice `json:"hiddenPrices,omitempty"`

	// UnlistedPrices are the Offer's prices that no item shows and that
	// aren't hidden. They're billed but off the page until staff add an
	// item for them or hide them.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	UnlistedPrices []PriceListUnlistedPrice `json:"unlistedPrices,omitempty"`

	// ItemsWithoutPrice are the Priced items whose price can't be shown,
	// with why. They're left off the page until staff fix them.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=item
	ItemsWithoutPrice []PriceListItemWithoutPrice `json:"itemsWithoutPrice,omitempty"`

	// Conditions are Ready, which is False while the Offer can't be read
	// (the last prices are kept), and Complete, which is False while a
	// price is unlisted or an item has no price.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the sections, prices and Complete
	// condition were resolved from. While the default Offer can't be read
	// (Ready is False) an edit to the spec isn't resolved, so this stays at
	// the last generation that was, and the page keeps showing that layout.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// PriceListUnlistedPrice is a price in the Offer that the page neither shows
// nor hides, or shows only some of the rates of.
type PriceListUnlistedPrice struct {
	// Metric is the meter a usage price bills. Name it in an item's price
	// or in hiddenPrices.
	//
	// +kubebuilder:validation:Optional
	Metric string `json:"metric,omitempty"`

	// ServicePricing is the price's ServicePricing name in the Offer.
	ServicePricing string `json:"servicePricing"`

	// DisplayName is the price's name as invoices show it.
	//
	// +kubebuilder:validation:Optional
	DisplayName string `json:"displayName,omitempty"`

	// UnshownRates are the rates no item shows, when items show the price
	// only for some dimension values through price.match. Empty when no item
	// shows the price at all. Add an item for each, or show the whole price
	// with an item that sets no match.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	UnshownRates []PriceListUnshownRate `json:"unshownRates,omitempty"`
}

// PriceListUnshownRate is one rate of a price that no item shows.
type PriceListUnshownRate struct {
	// Match is the dimension value the rate applies to. Unset for the rate
	// that applies to every value no other rate matches.
	//
	// +kubebuilder:validation:Optional
	Match *DimensionMatch `json:"match,omitempty"`
}

// PriceListItemWithoutPrice is a Priced item left off the page.
type PriceListItemWithoutPrice struct {
	// Item is the item's name.
	Item string `json:"item"`

	// Reason says why, e.g. "the default Offer has no price for metric
	// compute.datumapis.com/instance/cpu-allocated".
	Reason string `json:"reason"`
}

// PriceListSectionStatus is a section with its items resolved.
type PriceListSectionStatus struct {
	Name        string                `json:"name"`
	Title       string                `json:"title"`
	Description string                `json:"description,omitempty"`
	Items       []PriceListItemStatus `json:"items,omitempty"`
}

// PriceListItemStatus is an item as it's shown.
type PriceListItemStatus struct {
	Name        string            `json:"name"`
	Kind        PriceListItemKind `json:"kind"`
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	Tooltip     string            `json:"tooltip,omitempty"`
	Badge       string            `json:"badge,omitempty"`

	// Display is the price as the page writes it: the Offer's price, the
	// item's priceDisplay, an announced price, or the free label.
	Display string `json:"display"`

	// Price is the Offer's price, for a Priced item.
	//
	// +kubebuilder:validation:Optional
	Price *PriceListPrice `json:"price,omitempty"`

	// ContactUsAbove is the usage above which the page says "Contact us",
	// in the price's pricing unit. Usage above it is still billed at the
	// Offer's rate.
	//
	// +kubebuilder:validation:Optional
	ContactUsAbove string `json:"contactUsAbove,omitempty"`

	// ContactUsNote says it for people, e.g. "Above 100 TB a month: contact
	// us for volume pricing."
	//
	// +kubebuilder:validation:Optional
	ContactUsNote string `json:"contactUsNote,omitempty"`

	// NotBilled is true for an Announced item: its price isn't charged
	// yet, and estimates don't price it.
	//
	// +kubebuilder:validation:Optional
	NotBilled bool `json:"notBilled,omitempty"`
}

// PriceListPrice is one of the Offer's prices, exactly and as written.
// Amounts and rates are decimal strings in currency, never rounded.
type PriceListPrice struct {
	// ServicePricing is the price's ServicePricing name.
	ServicePricing string `json:"servicePricing"`

	// DisplayName is the price's name as invoices show it.
	//
	// +kubebuilder:validation:Optional
	DisplayName string `json:"displayName,omitempty"`

	// ServiceRef is the service the price is for.
	//
	// +kubebuilder:validation:Optional
	ServiceRef string `json:"serviceRef,omitempty"`

	ChargeType ChargeType `json:"chargeType"`

	// Currency is the ISO 4217 code every amount is in.
	Currency string `json:"currency"`

	// Metric is the meter a usage price bills.
	//
	// +kubebuilder:validation:Optional
	Metric string `json:"metric,omitempty"`

	// PricingUnit is what a usage rate is per, e.g. "GB" or "vcpu-hour".
	//
	// +kubebuilder:validation:Optional
	PricingUnit string `json:"pricingUnit,omitempty"`

	// Rates are a usage price's rates, in the order billing tries them.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Rates []PriceListRate `json:"rates,omitempty"`

	// Amount is a fee's amount for one, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	Amount string `json:"amount,omitempty"`

	// Quantity is how many of a fee are charged.
	//
	// +kubebuilder:validation:Optional
	Quantity int32 `json:"quantity,omitempty"`

	// Interval is a recurring fee's cadence.
	//
	// +kubebuilder:validation:Optional
	Interval ChargeInterval `json:"interval,omitempty"`

	// Display is the price written for people, e.g. "$1.00 per million
	// requests" or "$1,200 / month". Unset when the price has tiers or a
	// rate per dimension value: each rate and tier has its own.
	//
	// +kubebuilder:validation:Optional
	Display string `json:"display,omitempty"`

	// PerHour is a per-second rate again per hour, written for people.
	//
	// +kubebuilder:validation:Optional
	PerHour string `json:"perHour,omitempty"`

	// DiscountPercentage is the Offer's whole-number discount on the price.
	// The price is before it.
	//
	// +kubebuilder:validation:Optional
	DiscountPercentage int32 `json:"discountPercentage,omitempty"`
}

// PriceListRate is one usage rate.
type PriceListRate struct {
	// Match is the dimension value the rate is for. Unset on the rate for
	// everything else.
	//
	// +kubebuilder:validation:Optional
	Match *DimensionMatch `json:"match,omitempty"`

	// For says which usage the rate is for, e.g. "region: us-east", or
	// "Everything else" after matched rates.
	//
	// +kubebuilder:validation:Optional
	For string `json:"for,omitempty"`

	// Flat is a flat rate per pricing unit, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	Flat string `json:"flat,omitempty"`

	// Display is a flat rate written for people.
	//
	// +kubebuilder:validation:Optional
	Display string `json:"display,omitempty"`

	// PerHour is a per-second flat rate again per hour.
	//
	// +kubebuilder:validation:Optional
	PerHour string `json:"perHour,omitempty"`

	// Tiers are graduated bands, counted across the billing account each
	// month.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Tiers []PriceListTier `json:"tiers,omitempty"`
}

// PriceListTier is one graduated band.
type PriceListTier struct {
	// From is the band's inclusive lower bound in pricing units.
	From string `json:"from"`

	// UpTo is the band's exclusive upper bound. Unset on the last band.
	//
	// +kubebuilder:validation:Optional
	UpTo string `json:"upTo,omitempty"`

	// Rate is the band's rate per pricing unit, as a decimal string. "0"
	// is a free allowance.
	Rate string `json:"rate"`

	// Range is the band written for people, e.g. "200 GB – 10 TB".
	Range string `json:"range"`

	// Display is the rate written for people, e.g. "$0.05 per GB" or
	// "Free".
	Display string `json:"display"`

	// PerHour is a per-second rate again per hour.
	//
	// +kubebuilder:validation:Optional
	PerHour string `json:"perHour,omitempty"`
}

// PriceList is the Schema for the pricelists API: what we sell and what it
// costs, laid out the way the pricing page shows it, with prices taken from
// an Offer.
//
// The PriceList named "public" is the public price list that the pricing
// page, the portal, datumctl and the assistant read. Every PriceList shows
// the default Offer: what a new customer is billed.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Offer",type=string,JSONPath=`.status.offerRef.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Complete",type=string,JSONPath=`.status.conditions[?(@.type=="Complete")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Platform"
// +genclient
type PriceList struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PriceListSpec   `json:"spec,omitempty"`
	Status PriceListStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PriceListList contains a list of PriceList.
type PriceListList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PriceList `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PriceList{}, &PriceListList{})
}
