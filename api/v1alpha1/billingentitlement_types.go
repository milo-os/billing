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
// account's Offer and contract can't change between switching and the
// switch date. Billing sets it once, when it switches the account.
const BillingEntitlementInvoiceRunSwitchDateAnnotation = "billing.miloapis.com/invoice-run-switch-date"

// BillingEntitlementInvoiceRunPeriodAnchorAnnotation records the date, as
// YYYY-MM-DD, that OpenMeter counted the periods of the account's
// recurring fees from: the start of a contract that bills on the day it
// starts, else the account's billing day in January 2025. Fees OpenMeter
// was billing keep those periods. Billing sets it once, with the switch
// date, so a contract or payment terms that change later don't move fees
// already running.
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

// BillingEntitlementContractStoppedAtAnnotation records when billing moved
// an account onto its contract's term.offerAfterRef because the contract
// stopped. Billing does it once, so staff may change offerRef after.
const BillingEntitlementContractStoppedAtAnnotation = "billing.miloapis.com/contract-stopped-at"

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
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.contract) || has(self.contract)",message="a contract can't be removed"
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

	// Contract holds the terms of a negotiated contract, such as a bare
	// metal customer's. Without it, the account's charges start when the
	// entitlement is created and bill on the 1st of each month.
	//
	// A contract can be added to an existing entitlement, usually together
	// with offerRef, to move an account onto it. The account is billed as
	// before until the contract starts, and by offerRef from then on. Once
	// set, a contract can't be removed.
	//
	// After a contract starts, changing offerRef amends it: billing
	// providers apply the new Offer from the account's next billing date,
	// so the current month is billed as agreed.
	//
	// +kubebuilder:validation:Optional
	Contract *BillingContract `json:"contract,omitempty"`

	// InvoiceDay is the day of the month, 1 to 28, the account is invoiced
	// on once billing builds its invoices. Billing sets it from the first
	// day the account uses anything, committed or usage, moving the 29th
	// to the 31st to the 1st. It stays fixed after that: staff can move it
	// as an exception. The next invoice is then the first time the new day
	// comes round, and covers the days since the last one. Once set, it
	// can't be removed. It replaces contract.billingDay and
	// billingDayOfMonth, which billing providers read until then.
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

// ContractBillingDay is the day of the month a contract bills on.
//
// +kubebuilder:validation:Enum=StartDate;InvoiceDay;DayOfMonth
type ContractBillingDay string

const (
	// ContractBillingDayStartDate bills on the day the contract starts, so
	// every period is a full one.
	ContractBillingDayStartDate ContractBillingDay = "StartDate"
	// ContractBillingDayInvoiceDay bills on the account's invoice day, so
	// the first period runs from the start to it and is prorated.
	ContractBillingDayInvoiceDay ContractBillingDay = "InvoiceDay"
	// ContractBillingDayDayOfMonth bills on the contract's own
	// billingDayOfMonth, so the first period runs from the start to it and
	// is prorated.
	ContractBillingDayDayOfMonth ContractBillingDay = "DayOfMonth"
)

// MaxContractBillingDayOfMonth is the latest day of the month a contract
// can choose to bill on, so every month has it.
const MaxContractBillingDayOfMonth = 28

// BillingContract holds the terms of a negotiated contract.
//
// +kubebuilder:validation:XValidation:rule="(has(oldSelf.billingDay) ? oldSelf.billingDay : 'StartDate') == (has(self.billingDay) ? self.billingDay : 'StartDate')",message="contract.billingDay is immutable"
// +kubebuilder:validation:XValidation:rule="(has(oldSelf.billingDayOfMonth) ? oldSelf.billingDayOfMonth : 0) == (has(self.billingDayOfMonth) ? self.billingDayOfMonth : 0)",message="contract.billingDayOfMonth is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.billingDayOfMonth) == (has(self.billingDay) && self.billingDay == 'DayOfMonth')",message="contract.billingDayOfMonth is required when billingDay is DayOfMonth, and not allowed otherwise"
type BillingContract struct {
	// StartsAt is when the contract starts, at midnight UTC. The Offer's
	// charges start on this day, so a one-time setup fee is charged then,
	// and, when billingDay is StartDate, monthly charges bill on this day
	// of each month: a contract starting on the 18th bills on the 18th, and
	// one starting on the 29th, 30th or 31st bills on the last day of
	// shorter months.
	//
	// When the contract is set, it may be up to a year ahead, or up to 31
	// days in the past. A contract set after its start moves the account
	// onto its Offer straight away, and its recurring fees are still
	// charged from startsAt: billing providers that can't start charging
	// in the past, such as OpenMeter, charge the days in between on the
	// first invoice, as part of each fee's first period. The account's
	// usage before it's moved stays on its previous Offer. A contract
	// can't start in the past when that Offer charges recurring fees,
	// which would charge the same days twice.
	//
	// Immutable.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="contract.startsAt is immutable"
	StartsAt metav1.Time `json:"startsAt"`

	// BillingDay is the day of the month the contract bills on.
	//
	// StartDate, the default, bills on the day it starts, so every period
	// is a full one: a contract starting on the 15th bills the 15th to the
	// 15th.
	//
	// DayOfMonth bills on billingDayOfMonth, and works as InvoiceDay does,
	// below, on that day instead of the account's invoice day.
	//
	// InvoiceDay bills on the account's invoice day (its payment terms'
	// invoiceDayOfMonth, the 1st under the standard terms), like an account
	// without a contract. The first period runs from the start to the next
	// invoice day, and its recurring fees are prorated: a monthly fee on a
	// contract starting on the 15th is charged for the 15th to the 1st,
	// then for whole months. Quarterly and annual fees bill on the invoice
	// day of January, April, July and October, and of January, so their
	// first period runs to the next of those. A fee with periods runs for
	// that many whole periods after the prorated one.
	//
	// Immutable.
	//
	// +kubebuilder:validation:Optional
	BillingDay ContractBillingDay `json:"billingDay,omitempty"`

	// BillingDayOfMonth is the day of the month, 1 to 28, a contract whose
	// billingDay is DayOfMonth bills on. Required then, and not allowed
	// otherwise. Immutable.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	BillingDayOfMonth int32 `json:"billingDayOfMonth,omitempty"`

	// Term is how long the contract runs and what happens when it ends.
	// Without one, the contract runs until it's changed.
	//
	// +kubebuilder:validation:Optional
	Term *ContractTerm `json:"term,omitempty"`
}

// ContractTermAtEnd is what happens when a contract's term ends.
//
// +kubebuilder:validation:Enum=MonthToMonth;Renew;Stop
type ContractTermAtEnd string

const (
	// ContractTermAtEndMonthToMonth carries the contract on at the same
	// prices, one month at a time, until someone decides otherwise.
	ContractTermAtEndMonthToMonth ContractTermAtEnd = "MonthToMonth"
	// ContractTermAtEndRenew starts another term at the same prices, of
	// renewMonths, and again at the end of that one.
	ContractTermAtEndRenew ContractTermAtEnd = "Renew"
	// ContractTermAtEndStop stops the contract's charges and moves the
	// account onto offerAfterRef.
	ContractTermAtEndStop ContractTermAtEnd = "Stop"
)

// ContractTerm is how long a contract runs and what happens when it ends.
//
// +kubebuilder:validation:XValidation:rule="!has(self.renewMonths) || (has(self.atEnd) && self.atEnd == 'Renew')",message="term.renewMonths is only allowed when atEnd is Renew"
// +kubebuilder:validation:XValidation:rule="has(self.offerAfterRef) == (has(self.atEnd) && self.atEnd == 'Stop')",message="term.offerAfterRef is required when atEnd is Stop, and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="!has(self.stopsAt) || (has(self.atEnd) && self.atEnd == 'Stop')",message="term.stopsAt is only allowed when atEnd is Stop"
type ContractTerm struct {
	// Months is the term's length. It's counted the way a fee's periods
	// are, so the term ends on a billing date: from startsAt, or, for a
	// contract billed on the invoice day, from its first billing date, so
	// the prorated first period isn't counted. It must be a whole number
	// of every recurring fee's interval in the Offer.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=120
	Months int32 `json:"months"`

	// AtEnd is what happens when the term ends. MonthToMonth, the default,
	// carries the contract on at the same prices until someone decides
	// otherwise. Renew starts another term of renewMonths. Stop stops the
	// contract's charges and moves the account onto offerAfterRef.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=MonthToMonth
	AtEnd ContractTermAtEnd `json:"atEnd,omitempty"`

	// RenewMonths is the length of each renewal, when atEnd is Renew.
	// Defaults to months. Renewals are counted from the contract's start,
	// so they end on its billing day.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=120
	RenewMonths int32 `json:"renewMonths,omitempty"`

	// OfferAfterRef is the Offer the account moves onto when the contract
	// stops. Required when atEnd is Stop, and not allowed otherwise. It
	// must be a published Offer with no one-time fees. At the stop, billing
	// sets offerRef to it.
	//
	// +kubebuilder:validation:Optional
	OfferAfterRef *OfferReference `json:"offerAfterRef,omitempty"`

	// StopsAt is when a contract that's already running month to month
	// stops, at midnight UTC. Only allowed once the term has ended, and
	// then required when atEnd is Stop: a contract in its term stops at
	// the term's end. It must be a billing date on or after the contract's
	// next one, and end the period of every quarterly and annual fee billed
	// in advance.
	//
	// +kubebuilder:validation:Optional
	StopsAt *metav1.Time `json:"stopsAt,omitempty"`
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
	// before MadeAt, for a contract that starts in the past.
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
// +kubebuilder:printcolumn:name="Contract Start",type=date,JSONPath=`.spec.contract.startsAt`,priority=1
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
