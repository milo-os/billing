// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BillingEntitlementConditionOfferAssigned is True when the referenced
// Offer exists and is in the GA launch stage.
const BillingEntitlementConditionOfferAssigned = "OfferAssigned"

// BillingEntitlementInvoiceRunSwitchDateAnnotation records the account's
// switch date, as YYYY-MM-DD: the first invoice date billing builds for
// it, a billing day no service's period runs across. Billing switches the
// account on the billing day before. OpenMeter's subscription ends on it,
// and its last invoice, that day, bills what was used before it. Billing
// bills from it on: usage from the switch date, every service period that
// starts on or after it, and all of a service made on or after it. The
// account's Offer can't change between switching and the switch date. Billing sets it once, when it switches the account.
const BillingEntitlementInvoiceRunSwitchDateAnnotation = "billing.miloapis.com/invoice-run-switch-date"

// BillingEntitlementInvoiceRunPeriodAnchorAnnotation records the date, as
// YYYY-MM-DD, that OpenMeter counted the periods of the account's
// recurring fees from: the account's billing day in January 2025. Fees
// OpenMeter was billing keep those periods. Billing sets it once, with the
// switch date, so payment terms that change later don't move fees already
// running.
const BillingEntitlementInvoiceRunPeriodAnchorAnnotation = "billing.miloapis.com/invoice-run-period-anchor"

// BillingEntitlementInvoicedSinceAnnotation records, as YYYY-MM-DD, the day
// an account first used anything, a service or usage, when billing has
// invoiced it from the start: OpenMeter never had a subscription for it, so
// there's nothing to split at its switch date, which is its first invoice
// date. The account's invoice day comes from it.
const BillingEntitlementInvoicedSinceAnnotation = "billing.miloapis.com/invoiced-since"

// BillingEntitlementConditionInvoiceRun is True once billing builds the
// account's invoices, and False with the reason when it can't switch it.
const BillingEntitlementConditionInvoiceRun = "InvoiceRun"

// BillingEntitlementOfferAppliesFromAnnotation records when the Offer billing
// last moved an account onto applies from, as "<RFC 3339 time>/<Offer>": its
// nextOffer's from. Billing sets it with offerRef. One for another Offer is
// out of date: staff have changed offerRef since.
const BillingEntitlementOfferAppliesFromAnnotation = "billing.miloapis.com/offer-applies-from"

// BillingEntitlementConditionNextOffer is False while the account is due to
// move onto its nextOffer and can't, with the reason. It isn't set
// otherwise.
const BillingEntitlementConditionNextOffer = "NextOffer"

// BillingEntitlementSpec defines the desired state of a BillingEntitlement.
//
// Exactly one active BillingEntitlement exists per billing account. It
// binds the account to a published Offer. Distinct from the per-project
// ServiceEntitlement in service-catalog.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.invoiceDay) || has(self.invoiceDay)",message="invoiceDay can't be removed once set"
type BillingEntitlementSpec struct {
	// BillingAccountRef references the BillingAccount in the same
	// namespace.
	//
	// +kubebuilder:validation:Required
	BillingAccountRef BillingAccountRef `json:"billingAccountRef"`

	// OfferRef references a cluster-scoped published (GA) Offer: the one
	// the account is billed on now. Changing it moves the account onto
	// another straight away.
	//
	// +kubebuilder:validation:Required
	OfferRef OfferReference `json:"offerRef"`

	// NextOffer moves the account onto another Offer from a date. Billing
	// sets offerRef to it then, and clears this. Until it has, it can be
	// changed or removed, and the upcoming invoice already shows what it
	// will bill.
	//
	// +kubebuilder:validation:Optional
	NextOffer *NextOffer `json:"nextOffer,omitempty"`

	// InvoiceDay is the day of the month, 1 to 28, the account is invoiced
	// on once billing builds its invoices. Billing sets it from the first
	// day the account uses anything, committed or usage, moving the 29th
	// to the 31st to the 1st. It stays fixed after that: staff can move it
	// as an exception. The next invoice is then the first time the new day
	// comes round, and covers the days since the last one. Once set, it
	// can't be removed.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	InvoiceDay int32 `json:"invoiceDay,omitempty"`
}

// NextOffer is an Offer an account moves onto, and when.
type NextOffer struct {
	// Name of the Offer. It has to be published (GA).
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// From is when the Offer applies from, at midnight UTC: usage from then
	// is priced on it, and its services start then unless they give their
	// own dates. It can be up to a year ahead. For an account billing
	// invoices it can also be in the past, back to the start of the current
	// billing period or when the account's Offer started applying,
	// whichever is later: usage before that has been invoiced.
	//
	// +kubebuilder:validation:Required
	From metav1.Time `json:"from"`
}

// BillingEntitlementStatus defines the observed state of a BillingEntitlement.
type BillingEntitlementStatus struct {
	// Conditions represent the latest available observations of the
	// entitlement's state.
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

	// Services is where billing has got to with each of the account's
	// recurring services: when it started, the last period billed, the next
	// renewal and when it ends. Written by billing's invoice run. A service
	// that ended more than a year ago is left out.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=key
	Services []ServiceBillingStatus `json:"services,omitempty"`

	// Offers is every Offer the account has been on, oldest first, and when
	// each started applying. Billing adds one whenever offerRef changes.
	// The invoice run reads it for each service's terms over time: a line
	// whose key is on a later Offer is the same service, and a line dropped
	// from a later Offer has ended.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=500
	// +listType=atomic
	Offers []OfferPeriod `json:"offers,omitempty"`

	// InvoiceDays is every invoice day the account has had since billing
	// started building its invoices, oldest first. A service lined up with
	// the invoice date keeps the day it was made under, so moving the day
	// doesn't change periods already billed.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=500
	// +listType=atomic
	InvoiceDays []InvoiceDayChange `json:"invoiceDays,omitempty"`

	// InvoiceSchedule is when billing invoices the account next. Unset until
	// billing builds the account's invoices.
	//
	// +kubebuilder:validation:Optional
	InvoiceSchedule *InvoiceSchedule `json:"invoiceSchedule,omitempty"`
}

// InvoiceSchedule is when an account is invoiced: monthly on one day, for
// what it used since the invoice before.
type InvoiceSchedule struct {
	// Day of the month the account is invoiced on, 1 to 28.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	Day int32 `json:"day"`

	// PeriodStart is when the current billing period started: the date of
	// the last invoice.
	//
	// +kubebuilder:validation:Required
	PeriodStart metav1.Time `json:"periodStart"`

	// NextInvoiceDate is the date of the next invoice, when the current
	// billing period ends. It isn't always on day: one moved too late for
	// the next invoice applies from the one after.
	//
	// +kubebuilder:validation:Required
	NextInvoiceDate metav1.Time `json:"nextInvoiceDate"`
}

// InvoiceDayChange is an invoice day an account was moved to.
type InvoiceDayChange struct {
	// Day of the month, 1 to 28.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	Day int32 `json:"day"`

	// From is when the account was moved to it.
	//
	// +kubebuilder:validation:Required
	From metav1.Time `json:"from"`
}

// OfferPeriod is an Offer an account was on, from when it started
// applying.
type OfferPeriod struct {
	// Name of the Offer.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// From is when the Offer started applying to the account. It can be
	// before MadeAt, for an Offer that applies from a day gone by.
	//
	// +kubebuilder:validation:Required
	From metav1.Time `json:"from"`

	// MadeAt is when offerRef changed to the Offer. A change to a service
	// takes effect from its first renewal on or after both From and
	// MadeAt, so a backdated change never reaches a period that had
	// already started.
	//
	// +kubebuilder:validation:Optional
	MadeAt *metav1.Time `json:"madeAt,omitempty"`
}

// ServiceBillingStatus is where billing has got to with one service.
// Periods start at midnight UTC and end before their end, at whole
// seconds.
type ServiceBillingStatus struct {
	// Key is the service's Offer line key.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key"`

	// StartsAt is when the customer got the service, at midnight UTC.
	//
	// +kubebuilder:validation:Optional
	StartsAt *metav1.Time `json:"startsAt,omitempty"`

	// EndsAt is when the last period the service is billed for ends, once
	// it has an end: it's billed to the end of the period it ends in.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// LastBilledPeriod is the last period billed for the service on an
	// invoice that isn't voided. Unset until its first invoice.
	//
	// +kubebuilder:validation:Optional
	LastBilledPeriod *BilledPeriod `json:"lastBilledPeriod,omitempty"`

	// NextRenewalAt is when the service's next period starts, or its first
	// for one that hasn't started. Unset when it has no more periods.
	//
	// +kubebuilder:validation:Optional
	NextRenewalAt *metav1.Time `json:"nextRenewalAt,omitempty"`
}

// BilledPeriod is a period a service was billed for: from start, up to
// but not including end.
//
// +kubebuilder:validation:XValidation:rule="self.end > self.start",message="a period must end after it starts"
type BilledPeriod struct {
	// Start is when the period starts.
	//
	// +kubebuilder:validation:Required
	Start metav1.Time `json:"start"`

	// End is when the next period starts.
	//
	// +kubebuilder:validation:Required
	End metav1.Time `json:"end"`
}

// BillingEntitlement is the Schema for the billingentitlements API.
// Billing-account-scoped binding of an account to exactly one active Offer.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="BillingAccount",type=string,JSONPath=`.spec.billingAccountRef.name`
// +kubebuilder:printcolumn:name="Offer",type=string,JSONPath=`.spec.offerRef.name`
// +kubebuilder:printcolumn:name="Invoice Day",type=integer,JSONPath=`.spec.invoiceDay`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +genclient
type BillingEntitlement struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BillingEntitlementSpec   `json:"spec,omitempty"`
	Status BillingEntitlementStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// BillingEntitlementList contains a list of BillingEntitlement.
type BillingEntitlementList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BillingEntitlement `json:"items"`
}

func init() {
	SchemeBuilder.Register(&BillingEntitlement{}, &BillingEntitlementList{})
}
