// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ChargeType distinguishes how a ServicePricing is billed.
// +kubebuilder:validation:Enum=Usage;OneTime;Recurring
type ChargeType string

const (
	// ChargeTypeUsage is metered consumption multiplied by a rate.
	ChargeTypeUsage ChargeType = "Usage"

	// ChargeTypeOneTime is a fixed amount charged once at a defined trigger.
	ChargeTypeOneTime ChargeType = "OneTime"

	// ChargeTypeRecurring is a fixed amount charged each billing cycle.
	ChargeTypeRecurring ChargeType = "Recurring"
)

// ChargeTrigger identifies when a OneTime charge fires.
// +kubebuilder:validation:Enum=BillingAccountActivation
type ChargeTrigger string

const (
	// ChargeTriggerBillingAccountActivation fires when a billing account
	// first becomes active on the service.
	ChargeTriggerBillingAccountActivation ChargeTrigger = "BillingAccountActivation"
)

// ChargeInterval is the cadence for a Recurring charge. It's the fee's
// own: an Offer is billed monthly, and a quarterly or annual fee in it is
// charged every third or twelfth month, counted from the account's billing
// day.
// +kubebuilder:validation:Enum=monthly;quarterly;annual
type ChargeInterval string

const (
	// ChargeIntervalMonthly bills once per calendar month.
	ChargeIntervalMonthly ChargeInterval = "monthly"
	// ChargeIntervalQuarterly bills once every three months.
	ChargeIntervalQuarterly ChargeInterval = "quarterly"
	// ChargeIntervalAnnual bills once a year.
	ChargeIntervalAnnual ChargeInterval = "annual"
)

// BillingTiming is when a Recurring fee is invoiced for each period.
// +kubebuilder:validation:Enum=InAdvance;InArrears
type BillingTiming string

const (
	// BillingTimingInAdvance invoices each period's fee when the period
	// starts.
	BillingTimingInAdvance BillingTiming = "InAdvance"
	// BillingTimingInArrears invoices each period's fee when the period
	// ends, with that period's usage.
	BillingTimingInArrears BillingTiming = "InArrears"
)

// OfferLaunchStage is the lifecycle stage of an Offer.
// +kubebuilder:validation:Enum=Draft;GA
type OfferLaunchStage string

const (
	// OfferLaunchStageDraft indicates the Offer is mutable and not yet
	// assignable to billing accounts.
	OfferLaunchStageDraft OfferLaunchStage = "Draft"

	// OfferLaunchStageGA indicates the Offer is published. Rates are
	// snapshotted and the Offer is immutable except for its display-name
	// annotation.
	OfferLaunchStageGA OfferLaunchStage = "GA"
)

// DisplayNameAnnotation is the well-known annotation carrying a
// human-readable Offer name. Editable after GA without bumping the Offer
// version.
const DisplayNameAnnotation = "kubernetes.io/display-name"

// DefaultServicePricingNamespace is the namespace into which service-catalog
// fans out ServicePricing resources.
const DefaultServicePricingNamespace = "milo-system"

// DimensionMatch selects a rate by a single MeterDefinition dimension
// value. Multi-dimension matches are deferred.
type DimensionMatch struct {
	// Dimension is the label key declared on the monitored resource type
	// (e.g. "tier", "region", "model").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Dimension string `json:"dimension"`

	// Value is the dimension value this rate applies to.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Value string `json:"value"`
}

// PricingTierBand is a single graduated volume band. Aggregation for
// tier breaks is monthly at billing-account scope. Each band has a rate
// and an exclusive upper bound upTo in pricingUnit units. The last band
// omits upTo (open-ended).
type PricingTierBand struct {
	// UpTo is the exclusive upper bound of this band in pricingUnit units.
	// Omit on the last band for an open-ended range.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	UpTo string `json:"upTo,omitempty"`

	// Rate is the USD decimal string applied to usage within this band.
	// Zero ("0") is valid for free allowances.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Rate string `json:"rate"`
}

// PricingRate is a single rate entry. Exactly one of Flat or Tiered must
// be set. An optional Match filters the rate by dimension value; the last
// unmatched entry is the default catch-all.
//
// +kubebuilder:validation:XValidation:rule="has(self.flat) != has(self.tiered)",message="exactly one of flat or tiered must be set"
type PricingRate struct {
	// Match optionally restricts this rate to a single dimension value.
	//
	// +kubebuilder:validation:Optional
	Match *DimensionMatch `json:"match,omitempty"`

	// Flat is a single decimal USD string multiplied by metered usage.
	// Mutually exclusive with Tiered.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Flat string `json:"flat,omitempty"`

	// Tiered is an ordered list of graduated volume bands.
	// Mutually exclusive with Flat.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinItems=1
	// +listType=atomic
	Tiered []PricingTierBand `json:"tiered,omitempty"`
}

// Discount specifies a percentage discount applied to a service's charges.
type Discount struct {
	// Percentage is a whole number from 0 to 100.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	Percentage int32 `json:"percentage"`
}

// ServicePricingRef names a ServicePricing resource referenced by an Offer
// while in Draft. Namespace defaults to milo-system when omitted.
type ServicePricingRef struct {
	// Name is the metadata.name of the ServicePricing.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace is the namespace of the ServicePricing. Defaults to
	// milo-system when empty.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// Location is the Milo Location a OneTime or Recurring fee is supplied
	// at, such as the data center a rack is in. The same pricing can be on
	// an Offer once for each, with its own quantity, discount and dates.
	// Required when the pricing lists the Locations it's sold at, and one of
	// them; otherwise any Location billing sells from. Not allowed on a
	// Usage pricing.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Location string `json:"location,omitempty"`

	// Discount specifies an optional discount override for this service pricing.
	//
	// +kubebuilder:validation:Optional
	Discount *Discount `json:"discount,omitempty"`

	// Quantity is how many of a OneTime or Recurring fee the Offer charges:
	// the fee's amount times its quantity, such as three servers at the
	// same monthly price. Defaults to 1. Not allowed on a Usage pricing,
	// whose quantity is what was used: the Offer controller won't publish
	// an Offer that sets it there.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	Quantity int32 `json:"quantity,omitempty"`

	// BillingTiming is when a Recurring fee is invoiced: InArrears at the
	// end of each period with that period's usage, or InAdvance at its
	// start. Unset, the fee is billed in advance, as every fee was before
	// this field existed; the staff portal sets InArrears on a customer's
	// own fees unless staff choose in advance. Only allowed on a Recurring
	// pricing: a OneTime fee is always invoiced when it's charged and usage
	// at the end of the period, and the Offer controller won't publish an
	// Offer that sets it on either.
	//
	// +kubebuilder:validation:Optional
	BillingTiming BillingTiming `json:"billingTiming,omitempty"`

	// Periods is how many of its intervals a Recurring fee is charged for,
	// counted from the service's start: 36 on a monthly fee is three
	// years, and 4 on an annual fee is four. The fee stops after its last
	// period. Unset, it's charged for as long as the account is on the
	// Offer. Only allowed on a Recurring pricing: the Offer controller
	// won't publish an Offer that sets it on any other.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1200
	Periods int32 `json:"periods,omitempty"`

	// ServicePeriod is the supply date of a OneTime fee: the days the
	// service it charges for was supplied, such as a cage's installation
	// date. It's the period on the fee's invoice line, which Revenue
	// Recognition spreads it over. Unset, the period is the day the fee is
	// charged. It doesn't change when the fee is charged or how much. Only
	// allowed on a OneTime pricing: a Recurring fee's period is the period
	// it pays for, and a Usage pricing's is when it was used.
	//
	// +kubebuilder:validation:Optional
	ServicePeriod *ServicePeriod `json:"servicePeriod,omitempty"`

	// Key is the line's identity across versions of the account's Offer.
	// A line with the same key on the next version is the same service,
	// and keeps its billing history. Defaults to the pricing's name, with
	// "-" and its location when it has one. Two lines on an Offer can't have
	// the same key. Staff set it on a customer's own fees, whose pricings get
	// a new name on every change, so the fee keeps its key.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Key string `json:"key,omitempty"`

	// StartsAt is when the customer gets a Recurring service, at midnight
	// UTC. It can be in the past. Unset, it's when the account moves onto
	// the Offer.
	//
	// +kubebuilder:validation:Optional
	StartsAt *metav1.Time `json:"startsAt,omitempty"`

	// BillingStartsAt is when a Recurring service starts billing, at
	// midnight UTC, on or after startsAt. Its periods are counted from it.
	// Unset, it's startsAt, or the 1st of the next month when startsAt is
	// on the 29th to the 31st. The days from startsAt to it are charged as
	// a stub at the daily rate. It must be the 1st to the 28th unless the
	// service is aligned to the invoice date.
	//
	// +kubebuilder:validation:Optional
	BillingStartsAt *metav1.Time `json:"billingStartsAt,omitempty"`

	// EndsAt is when a Recurring service stops, at midnight UTC, after it
	// starts billing. Notice given mid-period ends it at the end of that
	// period, with no partial refund. Unset, it runs until it's changed.
	// Not allowed with periods, which is another way to set it.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// AlignToInvoiceDate lines a Recurring service up with the account:
	// it's charged a stub from billingStartsAt to the account's next
	// invoice date, and renews on the invoice date after that.
	//
	// +kubebuilder:validation:Optional
	AlignToInvoiceDate bool `json:"alignToInvoiceDate,omitempty"`

	// ParentKey makes a Usage line a child of a Recurring line on the same
	// Offer, such as power used above a power reservation. The child is
	// measured over its parent's periods, against its commitment, and ends
	// when the parent does.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	ParentKey string `json:"parentKey,omitempty"`
}

// ServicePricingSnapshot is an immutable copy of a ServicePricingSpec taken
// at Offer publish time, plus the source ServicePricing name.
type ServicePricingSnapshot struct {
	// Name is the metadata.name of the source ServicePricing.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Location is the Milo Location the fee is supplied at, captured from
	// the reference when the Offer becomes GA. Unset for a fee that isn't at
	// one.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Location string `json:"location,omitempty"`

	// Discount is the resolved discount for this service pricing snapshot,
	// captured when the Offer becomes GA.
	//
	// +kubebuilder:validation:Optional
	Discount *Discount `json:"discount,omitempty"`

	// Quantity is how many of a OneTime or Recurring fee the Offer charges,
	// captured from the reference when the Offer becomes GA: 1 unless the
	// reference set it. Providers charge the fee's amount times its
	// quantity, and treat an unset quantity (in a snapshot taken before it
	// existed) as 1. Unset for Usage pricings.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	Quantity int32 `json:"quantity,omitempty"`

	// BillingTiming is when a Recurring fee is invoiced, captured from the
	// reference when the Offer becomes GA, and only when the reference sets
	// it. Providers bill a Recurring snapshot without it in advance. Unset
	// for OneTime and Usage pricings.
	//
	// +kubebuilder:validation:Optional
	BillingTiming BillingTiming `json:"billingTiming,omitempty"`

	// Periods is how many of its intervals a Recurring fee is charged for,
	// counted from the service's start, captured from the reference when
	// the Offer becomes GA. Unset when the fee has no end.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1200
	Periods int32 `json:"periods,omitempty"`

	// ServicePeriod is a OneTime fee's supply date, captured from the
	// reference when the Offer becomes GA. Unset, the fee's period is the
	// day it's charged.
	//
	// +kubebuilder:validation:Optional
	ServicePeriod *ServicePeriod `json:"servicePeriod,omitempty"`

	// Key is the line's identity across Offer versions, captured from the
	// reference when the Offer becomes GA: the pricing's name, with its
	// location when it has one, unless the reference set one. A snapshot taken before keys existed has none,
	// and its key is the pricing's name.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key,omitempty"`

	// StartsAt is when the customer gets the service, captured from the
	// reference. Unset, it's when the account moves onto the Offer.
	//
	// +kubebuilder:validation:Optional
	StartsAt *metav1.Time `json:"startsAt,omitempty"`

	// BillingStartsAt is when the service starts billing, captured from
	// the reference. Unset, it's startsAt, or the 1st of the next month
	// when startsAt is on the 29th to the 31st.
	//
	// +kubebuilder:validation:Optional
	BillingStartsAt *metav1.Time `json:"billingStartsAt,omitempty"`

	// EndsAt is when the service stops, captured from the reference.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// AlignToInvoiceDate is whether the service renews on the account's
	// invoice date, captured from the reference.
	//
	// +kubebuilder:validation:Optional
	AlignToInvoiceDate bool `json:"alignToInvoiceDate,omitempty"`

	// ParentKey is the key of the Recurring line a Usage line is a child
	// of, captured from the reference.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	ParentKey string `json:"parentKey,omitempty"`

	// Spec is a deep copy of the source ServicePricingSpec at publish time,
	// without its notes, which are for staff only.
	//
	// +kubebuilder:validation:Required
	Spec ServicePricingSpec `json:"spec"`
}

// OfferReference names a cluster-scoped Offer.
type OfferReference struct {
	// Name of the Offer.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

const (
	// ChargePurposeLabel, set to ChargePurposeCustomCharge on a
	// ServicePricing, marks the pricing whose product custom invoice lines
	// use: ones staff type rather than pick from the price list. The staff
	// portal hides it from its pickers.
	ChargePurposeLabel = "billing.miloapis.com/purpose"
	// ChargePurposeCustomCharge is ChargePurposeLabel's value for the
	// custom line pricing.
	ChargePurposeCustomCharge = "custom-charge"
)

// ServicePeriod is the dates something billed once is for, as UTC days. Both ends are
// included, so a single day has start equal to end.
//
// +kubebuilder:validation:XValidation:rule="self.end >= self.start",message="the service period can't end before it starts"
type ServicePeriod struct {
	// Start is the first day, as YYYY-MM-DD.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=10
	// +kubebuilder:validation:Pattern=`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`
	Start string `json:"start"`

	// End is the last day, as YYYY-MM-DD.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=10
	// +kubebuilder:validation:Pattern=`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`
	End string `json:"end"`
}
