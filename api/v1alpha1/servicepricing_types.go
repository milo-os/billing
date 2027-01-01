// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ServicePricingSpec defines the desired state of a ServicePricing.
//
// A ServicePricing is a price the platform sets, authored as a manifest
// next to the service's meters. A Usage pricing selects one meter by name;
// any number of pricings may select the same meter, and each Offer picks the
// one it bills. OneTime and Recurring pricings name a service and carry a
// fixed amount. Providers read the Offer's snapshot of this shape,
// distinguished by chargeType.
//
// A OneTime or Recurring pricing is a fee, such as a setup or monthly
// fee. A fee may name a service and a pricingUnit, and an Offer
// charges it as many times as its reference's quantity.
//
// A pricing with basedOn is a customer's own price: a copy of the list
// pricing basedOn names, with only its rate amounts (Usage) or its amount
// (OneTime and Recurring) changed.
//
// A new price is a new ServicePricing: once created, the only change a spec
// takes is more locations for a fee that lists them, at the same amount.
//
// +kubebuilder:validation:XValidation:rule="self.chargeType != 'Usage' || (has(self.metric) && has(self.pricingUnit) && has(self.rates))",message="Usage ServicePricing requires metric, pricingUnit, and rates"
// +kubebuilder:validation:XValidation:rule="self.chargeType == 'Usage' || !has(self.unitConversion)",message="unitConversion is only allowed for Usage ServicePricing"
// +kubebuilder:validation:XValidation:rule="self.chargeType != 'OneTime' || (has(self.amount) && has(self.trigger))",message="OneTime ServicePricing requires amount and trigger"
// +kubebuilder:validation:XValidation:rule="self.chargeType != 'Recurring' || (has(self.amount) && has(self.interval))",message="Recurring ServicePricing requires amount and interval"
// +kubebuilder:validation:XValidation:rule="self.chargeType != 'Usage' || has(self.serviceRef)",message="Usage ServicePricing requires serviceRef"
// +kubebuilder:validation:XValidation:rule="self.chargeType != 'Usage' || !has(self.locations)",message="locations is only allowed for OneTime and Recurring ServicePricing"
type ServicePricingSpec struct {
	// ChargeType distinguishes Usage, OneTime, and Recurring pricing.
	//
	// +kubebuilder:validation:Required
	ChargeType ChargeType `json:"chargeType"`

	// ServiceRef is the canonical service identifier (e.g.
	// "compute.datumapis.com"). Required for Usage pricings, where it names
	// the service that owns the meter. Optional for OneTime and Recurring
	// fees, which needn't be for any one service, such as a setup or
	// support fee; when set, it must name a Service.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ServiceRef string `json:"serviceRef,omitempty"`

	// Currency is the ISO 4217 currency code. USD only in v1.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^USD$`
	// +kubebuilder:default=USD
	Currency string `json:"currency"`

	// DisplayName is a human-readable label for invoices and portals.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Description says what the price is for, in a sentence or two, for
	// customers and staff: the portals show it with the item, and it's the
	// description of the price's Product in Stripe. It isn't printed on
	// invoice lines.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1000
	Description string `json:"description,omitempty"`

	// Notes are for staff and finance only: how the price was agreed, what
	// it covers, who to ask. They're never shown to customers, and they
	// aren't copied into an Offer's snapshot, which customers can read.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=2000
	Notes string `json:"notes,omitempty"`

	// SKU is the product code finance knows this price's product by (e.g.
	// "DC-CAB-01"). It's internal, for tracking and reporting, and never
	// printed on an invoice. It names the product, not the price: a
	// customer's pricing with basedOn has its list pricing's SKU, and a new
	// price for the same product keeps it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`
	SKU string `json:"sku,omitempty"`

	// Tax says how this price's charges are taxed. Without it, they're
	// taxed by the billing profile's default, as every charge was before
	// prices carried their own. A customer's pricing with basedOn has its
	// list pricing's tax, as it has its SKU.
	//
	// +kubebuilder:validation:Optional
	Tax *PricingTax `json:"tax,omitempty"`

	// Metric is the meterName of the MeterDefinition a Usage pricing
	// selects (e.g. "compute.datumapis.com/instance/cpu-allocated").
	// Required when chargeType is Usage. The meter must exist and not be
	// Retired, and serviceRef must name the service that owns it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	Metric string `json:"metric,omitempty"`

	// PricingUnit is a human-readable billing unit label (e.g. "vcpu",
	// "gib"). Required when chargeType is Usage. Does not need to be the
	// literal UCUM unit string of the meter.
	//
	// Optional for OneTime and Recurring fees, where it labels what the
	// amount is per (e.g. "port", "kW"), so invoices and portals show a
	// fee's quantity in it ("4 port × $300.00"). It doesn't change what's
	// charged.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	PricingUnit string `json:"pricingUnit,omitempty"`

	// UnitConversion converts the meter's usage into pricingUnit before the
	// rates apply, for a metric measured in a different unit than it is
	// priced in (e.g. bytes priced per GiB). Omitted when the metric is
	// already measured in pricingUnit. Usage charges only.
	//
	// +kubebuilder:validation:Optional
	UnitConversion *UnitConversion `json:"unitConversion,omitempty"`

	// Rates is the ordered list of rate entries for Usage charges.
	// Required when chargeType is Usage.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinItems=1
	// +listType=atomic
	Rates []PricingRate `json:"rates,omitempty"`

	// Amount is the fixed USD decimal string for OneTime and Recurring
	// charges.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Amount string `json:"amount,omitempty"`

	// Locations are the places a OneTime or Recurring fee is sold at, such
	// as the data centers with racks. An Offer adds the fee once for each
	// Location the customer takes it at. Unset, it can be added without a
	// Location, or at any billing sells from.
	//
	// Each is a Milo Location on the platform control plane, of a class
	// billing sells from. The amount is the same at all of them. Places can
	// be added later, but not removed: an Offer may have the fee there. A
	// pricing created without locations can't be given any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=200
	// +listType=map
	// +listMapKey=name
	Locations []PricingLocation `json:"locations,omitempty"`

	// Trigger identifies when a OneTime charge fires.
	//
	// +kubebuilder:validation:Optional
	Trigger ChargeTrigger `json:"trigger,omitempty"`

	// Interval is the cadence for a Recurring charge: monthly, quarterly
	// or annual. It's the fee's own, so an Offer billed monthly can charge
	// an annual fee once a year, on the account's billing day.
	//
	// +kubebuilder:validation:Optional
	Interval ChargeInterval `json:"interval,omitempty"`

	// BasedOn names the list pricing, in the same namespace, that this
	// pricing gives a customer their own price for. It must have the same
	// chargeType, and the named pricing can't itself have basedOn.
	//
	// A Usage pricing must match it in everything but its rate amounts:
	// serviceRef, metric, pricingUnit, unitConversion, each rate's match and
	// whether it's flat or tiered, and tier bounds. A OneTime or Recurring
	// pricing must match it in everything but its amount and displayName:
	// serviceRef, pricingUnit, trigger, interval and locations. Either kind
	// has its list pricing's sku and tax. When the list pricing gets another
	// location, this one can too, but doesn't have to.
	//
	// Billing doesn't change with basedOn: it records which list price the
	// customer's price replaces, so portals can show them side by side.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	BasedOn string `json:"basedOn,omitempty"`
}

// PricingLocation is a place a fee is sold at. It's an object so a place can
// have its own amount later.
type PricingLocation struct {
	// Name is the metadata.name of the Milo Location (e.g. "us-central-1").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Name string `json:"name"`
}

// TaxLocation is whose address a price's charges are taxed at.
//
// +kubebuilder:validation:Enum=Customer;Facility
type TaxLocation string

const (
	// TaxLocationCustomer taxes a charge at the customer's address.
	TaxLocationCustomer TaxLocation = "Customer"
	// TaxLocationFacility taxes a charge where it's delivered: at the
	// address of the facility behind its Location.
	TaxLocationFacility TaxLocation = "Facility"
)

// PricingTax is how a price's charges are taxed. Tax is calculated by the
// invoicing provider's tax engine, from the customer's address, or the
// facility's, and the customer's tax IDs and exemptions; this says what kind
// of product is being sold.
//
// +kubebuilder:validation:XValidation:rule="!has(self.taxable) || self.taxable || !has(self.code)",message="code can't be set on a pricing that isn't taxable"
// +kubebuilder:validation:MinProperties=1
type PricingTax struct {
	// Code is the tax engine's code for what this price sells, which sets
	// the rate it's taxed at. With Stripe Tax it's one of Stripe's tax
	// codes (e.g. "txcd_10103001" for software as a service). Finance
	// chooses it. Omitted, the billing profile's default code applies.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9_.-]*$`
	Code string `json:"code,omitempty"`

	// Taxable is false for a charge that's never taxed, wherever the
	// customer is. Omitted, the charge is taxable.
	//
	// +kubebuilder:validation:Optional
	Taxable *bool `json:"taxable,omitempty"`

	// Location is whose address the charge is taxed at. Customer, the
	// default, suits what's used from anywhere. Facility is for what's
	// delivered at a place, such as rack space and power: each line is
	// taxed at the facility behind its Location, whatever the customer's
	// address. A fee taxed there has to list its locations. The facility's
	// address is the invoicing provider's, and nobody else sees it.
	//
	// +kubebuilder:validation:Optional
	Location TaxLocation `json:"location,omitempty"`
}

// AtFacility reports whether charges with this tax are taxed where they're
// delivered, not at the customer's address.
func (t *PricingTax) AtFacility() bool {
	return t != nil && t.Location == TaxLocationFacility
}

// IsTaxable reports whether charges with this tax are taxed. Nil means the
// billing profile's default, which taxes them.
func (t *PricingTax) IsTaxable() bool {
	return t == nil || t.Taxable == nil || *t.Taxable
}

// UnitConversion converts usage measured in the meter's unit into the
// ServicePricing's pricingUnit: usage in pricingUnit = metered usage /
// meterUnitsPerPricingUnit. Rates and tier bounds stay in pricingUnit, and
// invoices show the converted quantity.
type UnitConversion struct {
	// MeterUnitsPerPricingUnit is how many of the meter's units make one
	// pricingUnit, as a positive decimal string (e.g. "1073741824" for a
	// meter in bytes priced per GiB, "1000" for millicore-seconds priced
	// per vCPU-second).
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^([1-9]\d*(\.\d+)?|0\.\d*[1-9]\d*)$`
	MeterUnitsPerPricingUnit string `json:"meterUnitsPerPricingUnit"`

	// Description explains the conversion to the people who maintain the
	// pricing (e.g. "Memory is metered in byte-seconds and priced per
	// GiB-second; 1 GiB = 2^30 bytes").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Description string `json:"description"`
}

// ServicePricingStatus defines the observed state of a ServicePricing.
type ServicePricingStatus struct {
	// Conditions represent the latest available observations of the
	// resource's state.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the most recent generation observed by the
	// controller.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// ServicePricing is the Schema for the servicepricings API. One resource
// per price: a rate for one meter, or a fixed charge. Kept in GitOps and
// applied to milo-system.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="ChargeType",type=string,JSONPath=`.spec.chargeType`
// +kubebuilder:printcolumn:name="Service",type=string,JSONPath=`.spec.serviceRef`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Platform"
// +genclient
type ServicePricing struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:XValidation:rule="self.chargeType == oldSelf.chargeType && has(self.serviceRef) == has(oldSelf.serviceRef) && (!has(self.serviceRef) || self.serviceRef == oldSelf.serviceRef) && self.currency == oldSelf.currency && has(self.displayName) == has(oldSelf.displayName) && (!has(self.displayName) || self.displayName == oldSelf.displayName) && has(self.description) == has(oldSelf.description) && (!has(self.description) || self.description == oldSelf.description) && has(self.notes) == has(oldSelf.notes) && (!has(self.notes) || self.notes == oldSelf.notes) && has(self.sku) == has(oldSelf.sku) && (!has(self.sku) || self.sku == oldSelf.sku) && has(self.tax) == has(oldSelf.tax) && (!has(self.tax) || self.tax == oldSelf.tax) && has(self.metric) == has(oldSelf.metric) && (!has(self.metric) || self.metric == oldSelf.metric) && has(self.pricingUnit) == has(oldSelf.pricingUnit) && (!has(self.pricingUnit) || self.pricingUnit == oldSelf.pricingUnit) && has(self.unitConversion) == has(oldSelf.unitConversion) && (!has(self.unitConversion) || self.unitConversion == oldSelf.unitConversion) && has(self.rates) == has(oldSelf.rates) && (!has(self.rates) || self.rates == oldSelf.rates) && has(self.amount) == has(oldSelf.amount) && (!has(self.amount) || self.amount == oldSelf.amount) && has(self.trigger) == has(oldSelf.trigger) && (!has(self.trigger) || self.trigger == oldSelf.trigger) && has(self.interval) == has(oldSelf.interval) && (!has(self.interval) || self.interval == oldSelf.interval) && has(self.basedOn) == has(oldSelf.basedOn) && (!has(self.basedOn) || self.basedOn == oldSelf.basedOn)",message="only locations can be added to a ServicePricing; create a new one for a new price"
	// +kubebuilder:validation:XValidation:rule="has(self.locations) == has(oldSelf.locations) && (!has(oldSelf.locations) || oldSelf.locations.all(l, l in self.locations))",message="locations can only be added to, on a ServicePricing that has some"
	Spec   ServicePricingSpec   `json:"spec,omitempty"`
	Status ServicePricingStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ServicePricingList contains a list of ServicePricing.
type ServicePricingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ServicePricing `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ServicePricing{}, &ServicePricingList{})
}
