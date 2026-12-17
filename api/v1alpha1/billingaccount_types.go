// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BillingAccountPhase represents the lifecycle state of a BillingAccount.
// +kubebuilder:validation:Enum=Provisioning;Ready;Suspended;Archived
type BillingAccountPhase string

const (
	// BillingAccountPhaseProvisioning indicates the account is being set up.
	BillingAccountPhaseProvisioning BillingAccountPhase = "Provisioning"

	// BillingAccountPhaseReady indicates the account is active and can accept bindings.
	BillingAccountPhaseReady BillingAccountPhase = "Ready"

	// BillingAccountPhaseSuspended indicates the account has been suspended.
	BillingAccountPhaseSuspended BillingAccountPhase = "Suspended"

	// BillingAccountPhaseArchived indicates the account has been closed and is read-only.
	BillingAccountPhaseArchived BillingAccountPhase = "Archived"
)

// BillingAccountConditionDefaultPaymentMethodReady is set by the billing
// service controller and reflects whether the account has a usable default
// payment instrument. Downstream services (invoicing, charge processing)
// gate on this condition rather than on account phase.
const BillingAccountConditionDefaultPaymentMethodReady = "DefaultPaymentMethodReady"

// BillingAccountConditionPaymentReady is set by the billing service
// controller and reflects whether the account has a way to pay: an
// active default payment method, or payment terms granted by staff
// through an active BillingArrangement. Onboarding gates (milo, the
// portal) read this condition rather than inspecting payment methods
// or arrangements themselves.
//
// Reasons:
//   - InvoiceTerms — an Invoice BillingArrangement is active (True)
//   - PaymentMethodReady — the default payment method is active (True)
//   - Unknown — the default payment method could not be read (Unknown)
//   - ArrangementScheduled — no usable payment yet, but an arrangement is scheduled to start (False)
//   - ApplicationPending — no usable payment yet, and a BillingArrangementApplication is awaiting review (False)
//   - PaymentMethodNotFound, PaymentMethodDegraded — a default payment method is configured but unusable;
//     passed through from DefaultPaymentMethodReady (False)
//   - ArrangementEnded — the most recent arrangement has ended and no payment method is configured (False)
//   - NotConfigured — neither a payment method nor an arrangement (False)
const BillingAccountConditionPaymentReady = "PaymentReady"

// BillingAccountConditionInvoicingReady is set by the billing service
// controller and reflects whether the account's invoices are in a
// healthy payment state. Downstream consumers gate on this condition
// rather than on account phase.
//
// Reasons:
//   - NoInvoicesYet — no Invoice resources exist (True)
//   - Current — readiness is driven by Open/Paid, or only Void invoices remain (True)
//   - PastDue — the newest Open/Paid/PastDue invoice is PastDue (False)
//   - PhasePending — invoices exist but none have a projected phase yet (Unknown)
//
// Void invoices are skipped when evaluating readiness so a newer Void
// cannot mask an older PastDue. status.latestInvoiceRef still points at
// the most recently created Invoice regardless of phase.
const BillingAccountConditionInvoicingReady = "InvoicingReady"

// BillingAccountConditionInvoiceWriterReady is set by the invoicing
// provider and is True once the account's invoices are written to Stripe
// by our own invoice writer, line by line, rather than by the provider's
// built-in Stripe integration. Charges staff add are only accepted on
// accounts where it's True, so none waits for the writer and then bills
// late, and none reaches Stripe without its product, quantity and note.
const BillingAccountConditionInvoiceWriterReady = "InvoiceWriterReady"

// BillingAccountConditionContractRenewalDue is set by the billing service
// controller and is True when the account's contract needs a decision about
// what happens next: its term ends within ContractRenewalNotice, or it has
// ended and the contract carries on month to month. Only an account whose
// contract has a term has it.
//
// Reasons:
//   - TermEndingSoon — the current term ends within the notice (True)
//   - MonthToMonth — the term has ended and the contract carries on month to month (True)
//   - InTerm — the current term ends after the notice (False)
//   - Stopped — the contract has stopped (False)
//   - StopBlocked — the contract is set to stop, but the account can't move
//     onto term.offerAfterRef: from the notice before the stop, and after it
//     until billing has moved the account (True)
const BillingAccountConditionContractRenewalDue = "ContractRenewalDue"

// Reasons for the ContractRenewalDue condition.
const (
	ContractRenewalDueReasonTermEndingSoon = "TermEndingSoon"
	ContractRenewalDueReasonMonthToMonth   = "MonthToMonth"
	ContractRenewalDueReasonInTerm         = "InTerm"
	ContractRenewalDueReasonStopped        = "Stopped"
	ContractRenewalDueReasonStopBlocked    = "StopBlocked"
)

// BillingAccountSpec defines the desired state of a BillingAccount.
type BillingAccountSpec struct {
	// CurrencyCode is the ISO 4217 currency code for this billing account.
	// This field is immutable once the account transitions past Provisioning phase.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[A-Z]{3}$`
	CurrencyCode string `json:"currencyCode"`

	// PaymentTerms defines the invoicing schedule for this billing account.
	// It always holds the standard terms (net 30, invoiced monthly on the
	// 1st): the admission webhook rejects anything else on create, and it
	// can't be changed afterwards. Customers who need different terms get
	// them from staff through a BillingArrangement, published on
	// status.paymentArrangement.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="paymentTerms can't be changed; payment terms are granted by Datum staff through a BillingArrangement"
	PaymentTerms *PaymentTerms `json:"paymentTerms,omitempty"`

	// ContactInfo describes the billing contact and the postal
	// address invoices are issued to.
	//
	// +kubebuilder:validation:Optional
	ContactInfo *BillingContactInfo `json:"contactInfo,omitempty"`

	// TaxIDs are the tax registrations attached to this account. An
	// account can carry multiple entries (e.g. an organisation
	// registered for both GB VAT and EU VAT).
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	TaxIDs []TaxID `json:"taxIds,omitempty"`

	// DefaultPaymentMethodRef references the PaymentMethod to use by
	// default for charge processing. The referenced PaymentMethod must
	// reside in the same namespace and be in the Active phase.
	//
	// +kubebuilder:validation:Optional
	DefaultPaymentMethodRef *DefaultPaymentMethodRef `json:"defaultPaymentMethodRef,omitempty"`

	// DefaultForNewProjects makes this the account the organization's new
	// projects are billed to when it has more than one billing account.
	// With only one, new projects are billed to it either way. At most one
	// account in an organization can set it.
	//
	// +kubebuilder:validation:Optional
	DefaultForNewProjects bool `json:"defaultForNewProjects,omitempty"`
}

// BillingAddress is a postal billing address. Country is required;
// other fields are recommended but optional because postal-address
// conventions differ widely by region.
//
// Name fields are intentionally absent: the recipient name (and
// optional business name) live on BillingContactInfo so we have a
// single source of truth for "who is being billed" and a clean 1:1
// mapping onto provider Customer records (Stripe, Adyen, etc. all
// use a single name field on the customer, not on the address).
type BillingAddress struct {
	// Country is the ISO 3166-1 alpha-2 country code (e.g. "GB",
	// "US"). Required because tax determination and currency
	// restrictions depend on it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[A-Z]{2}$`
	Country string `json:"country"`

	// Line1 is the first line of the street address (typically
	// "number + street").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=256
	Line1 string `json:"line1,omitempty"`

	// Line2 is the second line of the street address (typically
	// apartment / suite / building).
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=256
	Line2 string `json:"line2,omitempty"`

	// City is the locality.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	City string `json:"city,omitempty"`

	// Region is the state, province, or county (free-form).
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	Region string `json:"region,omitempty"`

	// PostalCode is the post / zip code.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=32
	PostalCode string `json:"postalCode,omitempty"`
}

// TaxID is a single tax registration.
//
// Type values follow a vendor-neutral snake-case
// `<jurisdiction>_<scheme>` convention — e.g. "gb_vat", "eu_vat",
// "us_ein", "au_abn", "ca_gst_hst", "ch_vat", "in_gst", "sg_gst".
// The pattern check enforces the shape rather than the exact set of
// values, so new schemes can be added without API changes.
// Translation to any provider-specific identifier (if needed) is the
// responsibility of the provider controller, not this schema.
type TaxID struct {
	// Type identifies the tax registration scheme (e.g. "gb_vat").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[a-z]{2}_[a-z][a-z_]*$`
	// +kubebuilder:validation:MaxLength=32
	Type string `json:"type"`

	// Value is the registration number / identifier
	// (e.g. "GB123456789").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	Value string `json:"value"`
}

// DefaultPaymentMethodRef references a PaymentMethod in the same namespace
// as the BillingAccount.
type DefaultPaymentMethodRef struct {
	// Name is the name of the PaymentMethod.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// LatestInvoiceRef references an Invoice in the same namespace as the
// BillingAccount. Set by the billing service controller to the most
// recently created Invoice for the account.
type LatestInvoiceRef struct {
	// Name is the name of the Invoice.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// Standard payment terms. BillingAccount.spec.paymentTerms is held to
// these; anything else comes from a BillingArrangement.
const (
	StandardPaymentTermsNetDays           int32  = 30
	StandardPaymentTermsInvoiceFrequency  string = "Monthly"
	StandardPaymentTermsInvoiceDayOfMonth int32  = 1
)

// PaymentTerms defines the payment schedule for a billing account.
type PaymentTerms struct {
	// NetDays is the number of days after invoice date that payment is due.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=30
	NetDays int32 `json:"netDays,omitempty"`

	// InvoiceFrequency determines how often invoices are generated.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Monthly;Quarterly;Annual
	// +kubebuilder:default=Monthly
	InvoiceFrequency string `json:"invoiceFrequency,omitempty"`

	// InvoiceDayOfMonth is the day of the month invoices are generated.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	// +kubebuilder:default=1
	InvoiceDayOfMonth int32 `json:"invoiceDayOfMonth,omitempty"`
}

// BillingContactInfo defines contact details for billing notifications,
// the postal address invoices are issued to, and an optional dedicated
// invoice-recipient email.
type BillingContactInfo struct {
	// Email is the primary billing contact email. Receives billing
	// notifications and, when InvoiceEmail is unset, also receives
	// invoices and receipts.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Email string `json:"email"`

	// Name is the display name of the individual billing contact —
	// the human the platform talks to. Surfaces as the "ATTN:" line
	// on invoices when BusinessName is also set.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=256
	Name string `json:"name,omitempty"`

	// BusinessName is the legal entity that pays. Optional; populate
	// it for B2B accounts so invoices print the company name as the
	// top header line and the provider Customer record carries the
	// company name rather than the individual contact.
	//
	// When set, the provider controller maps this onto its
	// Customer.name field (e.g. Stripe Customer.name). When unset,
	// Name is used instead.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=256
	BusinessName string `json:"businessName,omitempty"`

	// InvoiceEmails is where invoices and receipts are emailed. Only the
	// first entry receives them: Stripe emails each invoice to a single
	// address, Customer.email, and the stripe-provider sets that to the
	// first entry, or to Email when the list is empty. No provider sends
	// to later entries, so clients should keep the list to one entry.
	//
	// Duplicate entries are rejected. Maximum 10 entries.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=10
	// +listType=set
	InvoiceEmails []string `json:"invoiceEmails,omitempty"`

	// Address is the postal billing address. Appears on invoices and
	// is surfaced to the configured provider controller (e.g. for
	// tax determination, AVS).
	//
	// +kubebuilder:validation:Optional
	Address *BillingAddress `json:"address,omitempty"`
}

// BillingAccountStatus defines the observed state of a BillingAccount.
type BillingAccountStatus struct {
	// Phase represents the current lifecycle phase of the billing account.
	//
	// +kubebuilder:validation:Optional
	Phase BillingAccountPhase `json:"phase,omitempty"`

	// Conditions represent the latest available observations of the billing
	// account's state.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LinkedProjectsCount is the number of projects currently bound to this
	// billing account.
	//
	// +kubebuilder:validation:Optional
	LinkedProjectsCount int32 `json:"linkedProjectsCount,omitempty"`

	// LatestInvoiceRef references the most recently created Invoice for
	// this billing account. Cleared when no invoices exist.
	//
	// +kubebuilder:validation:Optional
	LatestInvoiceRef *LatestInvoiceRef `json:"latestInvoiceRef,omitempty"`

	// PaymentArrangement summarises the BillingArrangement currently in
	// effect for this account, if any. Cleared when no arrangement is
	// active.
	//
	// +kubebuilder:validation:Optional
	PaymentArrangement *BillingAccountPaymentArrangement `json:"paymentArrangement,omitempty"`

	// InvoiceSchedule is when the account is invoiced, and next will be,
	// copied from its BillingEntitlement so customers can see it. It comes
	// before spec.paymentTerms.invoiceDayOfMonth and a contract's billing
	// day. Unset until billing builds the account's invoices, when those say.
	//
	// +kubebuilder:validation:Optional
	InvoiceSchedule *InvoiceSchedule `json:"invoiceSchedule,omitempty"`

	// Discounts lists the discount on each service pricing in the account's
	// Offer, copied from the Offer's published snapshot so customers can see
	// their discounts without reading the Offer. Set only while at least one
	// pricing has a discount above 0%; the others are listed at 0%. Cleared
	// when the account has no discount.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Discounts []BillingAccountDiscount `json:"discounts,omitempty"`

	// Contract summarises the contract on the account's BillingEntitlement,
	// copied with its fees from the contract's published Offer so customers
	// can see their contract without reading the entitlement or the Offer.
	// Set from when the contract is added, including before it starts.
	// Cleared when the account has no contract, or its Offer isn't
	// published.
	//
	// +kubebuilder:validation:Optional
	Contract *BillingAccountContract `json:"contract,omitempty"`

	// Prices lists every service pricing in the account's Offer, copied from the
	// Offer's published snapshot so customers can see what they're billed at
	// without reading the Offer: usage rates and fixed fees, each before its
	// discount, which is also given. Cleared when the account has no published Offer.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Prices []BillingAccountPrice `json:"prices,omitempty"`

	// Services is what the account has, other than its usage: each Recurring
	// or OneTime fee on its Offer, where it's supplied and when it renews, so
	// customers can see it without reading the entitlement or the Offer. One
	// taken off the Offer stays until the last period it's billed for ends.
	// Cleared when the account has no published Offer.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=key
	Services []BillingAccountService `json:"services,omitempty"`

	// ObservedGeneration is the most recent generation observed by the controller.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// BillingAccountPaymentArrangement is the active BillingArrangement's
// terms, published on the account so the portal, milo and finance read
// them from one place. Internal fields (such as the reason terms were
// granted) are deliberately not copied.
type BillingAccountPaymentArrangement struct {
	// Name is the name of the active BillingArrangement.
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// Type is how the account is billed.
	//
	// +kubebuilder:validation:Required
	Type BillingArrangementType `json:"type"`

	// StartsAt is when the arrangement took effect.
	//
	// +kubebuilder:validation:Optional
	StartsAt *metav1.Time `json:"startsAt,omitempty"`

	// EndsAt is when the arrangement ends, if it has a fixed end. For
	// terms that end with the contract, it's the contract's stop date once
	// the contract is set to stop, and empty while it will carry on.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// EndsWithContract is true when the terms last as long as the
	// account's contract and end when it stops.
	//
	// +kubebuilder:validation:Optional
	EndsWithContract bool `json:"endsWithContract,omitempty"`

	// Invoice carries the invoice terms when type is Invoice.
	//
	// +kubebuilder:validation:Optional
	Invoice *InvoiceArrangementTerms `json:"invoice,omitempty"`
}

// BillingAccountDiscount is one service pricing's resolved discount,
// published on the account from its Offer's snapshot. It deliberately
// doesn't name the Offer or say whether staff set the discount for the
// whole Offer or for this pricing.
type BillingAccountDiscount struct {
	// Name is the metadata.name of the ServicePricing the discount applies
	// to.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the Offer line's key, when it isn't the pricing's name: a fee
	// staff gave a key, or one at a location. The same pricing is listed
	// once for each.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key,omitempty"`

	// Location is the Milo Location the fee is supplied at. Empty for one
	// that isn't at any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Location string `json:"location,omitempty"`

	// ServiceRef is the service the pricing belongs to (e.g.
	// "networking.datumapis.com").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	ServiceRef string `json:"serviceRef,omitempty"`

	// DisplayName is the pricing's human-readable label (e.g. "ALB
	// Requests").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Percentage is a whole number from 0 to 100.
	//
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	Percentage int32 `json:"percentage"`
}

// BillingAccountContract is the contract an account is billed under.
type BillingAccountContract struct {
	// StartsAt is when the contract starts, at midnight UTC: its one-time
	// fees are charged then, and its monthly fees bill from then.
	//
	// +kubebuilder:validation:Required
	StartsAt metav1.Time `json:"startsAt"`

	// BillingDayOfMonth is the day of the month the contract bills on: the
	// day it starts, the account's invoice day for a contract whose
	// billingDay is InvoiceDay, or its own billingDayOfMonth for one whose
	// billingDay is DayOfMonth. Months shorter than it bill on their last
	// day.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=31
	BillingDayOfMonth int32 `json:"billingDayOfMonth"`

	// BillingDay is how the contract chose its billing day, from its
	// contract.billingDay: StartDate bills on the day it starts, so every
	// period is whole; InvoiceDay bills on the account's invoice day, and
	// DayOfMonth on the contract's own billingDayOfMonth, so the first
	// period runs from the start to the next billing date and is prorated,
	// and quarterly and annual fees bill in January, April, July and
	// October, and in January.
	//
	// +kubebuilder:validation:Optional
	BillingDay ContractBillingDay `json:"billingDay,omitempty"`

	// Fees are the contract's fixed fees, before discounts: its one-time
	// fees, such as a setup fee, and its recurring ones, such as a monthly
	// fee. Discounts on them are listed in status.discounts. A contract
	// amended after it started omits the one-time fees already charged.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Fees []BillingAccountContractFee `json:"fees,omitempty"`

	// UsageBilled is true when the contract also bills usage, at the rates
	// in its Offer, on top of its fees.
	//
	// +kubebuilder:validation:Optional
	UsageBilled bool `json:"usageBilled"`

	// Term is how long the contract runs, what happens when it ends, and
	// where it is now. Empty for a contract without a term.
	//
	// +kubebuilder:validation:Optional
	Term *BillingAccountContractTerm `json:"term,omitempty"`
}

// StoppedBy reports whether the contract stopped at or before now, after
// which the account bills on its invoice day again.
func (c *BillingAccountContract) StoppedBy(now time.Time) bool {
	term := c.Term
	if term == nil {
		return false
	}
	if term.Phase == ContractTermPhaseStopped {
		return !now.Before(term.EndsAt.Time)
	}
	return term.StopsAt != nil && !now.Before(term.StopsAt.Time)
}

// ContractTermPhase is where a contract is in its term.
//
// +kubebuilder:validation:Enum=InTerm;MonthToMonth;Stopped
type ContractTermPhase string

const (
	// ContractTermPhaseInTerm is a contract in its first term or a
	// renewal, including before it starts.
	ContractTermPhaseInTerm ContractTermPhase = "InTerm"
	// ContractTermPhaseMonthToMonth is a contract whose term has ended and
	// that carries on month to month.
	ContractTermPhaseMonthToMonth ContractTermPhase = "MonthToMonth"
	// ContractTermPhaseStopped is a contract that has stopped.
	ContractTermPhaseStopped ContractTermPhase = "Stopped"
)

// BillingAccountContractTerm is a contract's term, as agreed and as it
// stands now.
type BillingAccountContractTerm struct {
	// Months is the first term's length.
	//
	// +kubebuilder:validation:Required
	Months int32 `json:"months"`

	// AtEnd is what happens when the term ends: MonthToMonth, Renew or
	// Stop.
	//
	// +kubebuilder:validation:Required
	AtEnd ContractTermAtEnd `json:"atEnd"`

	// RenewMonths is the length of each renewal, when atEnd is Renew.
	//
	// +kubebuilder:validation:Optional
	RenewMonths int32 `json:"renewMonths,omitempty"`

	// Phase is InTerm, MonthToMonth or Stopped.
	//
	// +kubebuilder:validation:Required
	Phase ContractTermPhase `json:"phase"`

	// CurrentTermStartsAt is when the current term started: the contract's
	// start, or the start of its latest renewal. Month to month or
	// stopped, it's when the last term started.
	//
	// +kubebuilder:validation:Required
	CurrentTermStartsAt metav1.Time `json:"currentTermStartsAt"`

	// EndsAt is when the current term ends. Month to month, it's when the
	// last term ended. Stopped, it's when the contract stopped.
	//
	// +kubebuilder:validation:Required
	EndsAt metav1.Time `json:"endsAt"`

	// Renewals counts the renewals so far, when atEnd is Renew.
	//
	// +kubebuilder:validation:Optional
	Renewals int32 `json:"renewals,omitempty"`

	// RenewalDueAt is when the ContractRenewalDue condition turns on for
	// the current term: ContractRenewalNotice before endsAt. Empty once the
	// contract has stopped.
	//
	// +kubebuilder:validation:Optional
	RenewalDueAt *metav1.Time `json:"renewalDueAt,omitempty"`

	// StopsAt is when a contract set to stop stops: the term's end, or the
	// contract's stopsAt once it's month to month.
	//
	// +kubebuilder:validation:Optional
	StopsAt *metav1.Time `json:"stopsAt,omitempty"`
}

// BillingAccountContractFee is one of a contract's fixed fees.
type BillingAccountContractFee struct {
	// Name is the metadata.name of the fee's ServicePricing.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the Offer line's key, when it isn't the pricing's name: a fee
	// staff gave a key, or one at a location. The same pricing is listed
	// once for each.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key,omitempty"`

	// Location is the Milo Location the fee is supplied at. Empty for one
	// that isn't at any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Location string `json:"location,omitempty"`

	// DisplayName is the fee's label, as invoices show it (e.g. "Setup
	// fee").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// SKU is the fee's product code, from its pricing. Empty when it has none.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	SKU string `json:"sku,omitempty"`

	// ServiceRef is the service the fee is for. Empty for a fee that isn't
	// for any one service.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	ServiceRef string `json:"serviceRef,omitempty"`

	// ChargeType is OneTime for a fee charged once, when the contract
	// starts, or Recurring for one charged every interval.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=OneTime;Recurring
	ChargeType ChargeType `json:"chargeType"`

	// Amount is the fee's unit amount as a decimal string in currency (e.g.
	// "2400.00"). The contract charges it quantity times.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Amount string `json:"amount"`

	// Quantity is how many of the fee the contract charges, so the fee
	// charged is amount times quantity (e.g. 3 × "1000.00").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	Quantity int32 `json:"quantity,omitempty"`

	// PricingUnit is what amount is per (e.g. "port"), so the fee reads
	// "4 port × $300.00". Empty when the quantity is a count of the fee.
	//
	// +kubebuilder:validation:Optional
	PricingUnit string `json:"pricingUnit,omitempty"`

	// Currency is the ISO 4217 currency code of amount.
	//
	// +kubebuilder:validation:Required
	Currency string `json:"currency"`

	// Interval is how often a Recurring fee is charged (monthly, quarterly
	// or annual), so amount is per interval. Empty for a OneTime fee.
	//
	// +kubebuilder:validation:Optional
	Interval ChargeInterval `json:"interval,omitempty"`

	// BillingTiming is when a Recurring fee is invoiced: InAdvance at the
	// start of each period, or InArrears at its end, with that period's
	// usage. Empty for a OneTime fee, which is invoiced when it's charged.
	//
	// +kubebuilder:validation:Optional
	BillingTiming BillingTiming `json:"billingTiming,omitempty"`

	// Periods is how many intervals a Recurring fee is charged for,
	// counted from startsAt. Empty when the fee has no end.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	Periods int32 `json:"periods,omitempty"`

	// EndsAt is when a Recurring fee with periods stops: the end of its
	// last period, on the contract's billing day. Empty when the fee has
	// no end.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// Description is the pricing's description of what the fee is for.
	//
	// +kubebuilder:validation:Optional
	Description string `json:"description,omitempty"`

	// ServicePeriod is a OneTime fee's supply date, from the contract.
	// Empty when the fee's period is the day it's charged.
	//
	// +kubebuilder:validation:Optional
	ServicePeriod *ServicePeriod `json:"servicePeriod,omitempty"`

	// Tax is how the fee is taxed, from its pricing: the tax code for what
	// it sells, and whether it's taxable at all. Empty when the pricing
	// doesn't say, so the billing profile's default applies. What a
	// customer is charged in tax is on each invoice.
	//
	// +kubebuilder:validation:Optional
	Tax *PricingTax `json:"tax,omitempty"`
}

// BillingAccountPrice is one service pricing in the account's Offer, as its
// published snapshot bills it: a Usage pricing's rates, or a OneTime or
// Recurring fee's amount. Like BillingAccountDiscount, it doesn't name the
// Offer, and it leaves out how usage is converted into pricingUnit, how the
// pricing is taxed and which list pricing it's based on.
type BillingAccountPrice struct {
	// Name is the metadata.name of the ServicePricing.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key is the Offer line's key, when it isn't the pricing's name: a fee
	// staff gave a key, or one at a location. The same pricing is listed
	// once for each.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key,omitempty"`

	// Location is the Milo Location the fee is supplied at. Empty for one
	// that isn't at any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Location string `json:"location,omitempty"`

	// ServiceRef is the service the pricing belongs to (e.g.
	// "networking.datumapis.com"). Empty for a fee that isn't for any one
	// service.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	ServiceRef string `json:"serviceRef,omitempty"`

	// DisplayName is the pricing's human-readable label (e.g. "ALB
	// Requests").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// SKU is the pricing's product code. Empty when it has none.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	SKU string `json:"sku,omitempty"`

	// ChargeType is Usage for metered consumption billed at rates, OneTime
	// for a fee charged once, or Recurring for one charged every interval.
	//
	// +kubebuilder:validation:Required
	ChargeType ChargeType `json:"chargeType"`

	// Currency is the ISO 4217 currency code of rates and amount.
	//
	// +kubebuilder:validation:Required
	Currency string `json:"currency"`

	// Metric is the meterName of the meter a Usage pricing bills (e.g.
	// "networking.datumapis.com/alb/requests"). Empty for a fee.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	Metric string `json:"metric,omitempty"`

	// PricingUnit is what a Usage pricing's rates are per (e.g. "gib"), or
	// what a fee's amount is per (e.g. "port"). Empty for a fee whose
	// quantity is a count of the fee.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	PricingUnit string `json:"pricingUnit,omitempty"`

	// Rates are a Usage pricing's rates per pricingUnit, before discount,
	// in order: each flat or tiered, optionally for one dimension value,
	// with the last rate without a match applying to the rest. Empty for a
	// fee.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Rates []PricingRate `json:"rates,omitempty"`

	// Amount is a OneTime or Recurring fee's unit amount, before discount,
	// as a decimal string in currency (e.g. "2400.00"). The fee is charged
	// quantity times. Empty for a Usage pricing.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Amount string `json:"amount,omitempty"`

	// Quantity is how many of a fee the Offer charges, so the fee charged
	// is amount times quantity (e.g. 3 × "1000.00"). Empty for a Usage
	// pricing.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	Quantity int32 `json:"quantity,omitempty"`

	// Interval is how often a Recurring fee is charged (monthly, quarterly
	// or annual), so amount is per interval. Empty otherwise.
	//
	// +kubebuilder:validation:Optional
	Interval ChargeInterval `json:"interval,omitempty"`

	// DiscountPercentage is the pricing's resolved discount, a whole number
	// up to 100, off its rates or amount. Empty when it has none.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	DiscountPercentage int32 `json:"discountPercentage,omitempty"`
}

// BillingAccountService is one service the account has. A change to its
// quantity or price shows as soon as it's made, and is billed from its next
// renewal. Its dates are unset until billing builds the account's invoices.
// Like BillingAccountPrice, it doesn't name the Offer.
type BillingAccountService struct {
	// Key tells the service apart from the account's others. A changed
	// service keeps it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key"`

	// DisplayName is what the service is called (e.g. "Colocation Rack"),
	// without its location.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Description says what the service is for.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1000
	Description string `json:"description,omitempty"`

	// ServiceRef is the platform service it belongs to (e.g.
	// "colocation.datumapis.com"). Empty for one that isn't for any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	ServiceRef string `json:"serviceRef,omitempty"`

	// Location is where the service is supplied. Unset for one that isn't
	// at any one place.
	//
	// +kubebuilder:validation:Optional
	Location *ServiceLocation `json:"location,omitempty"`

	// ChargeType is Recurring for a service charged every interval, or
	// OneTime for one charged once.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=OneTime;Recurring
	ChargeType ChargeType `json:"chargeType"`

	// Quantity is how many of the service the account has.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	Quantity int32 `json:"quantity,omitempty"`

	// PricingUnit is what one of the quantity is (e.g. "rack"). Empty when
	// the quantity is a count of the service.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	PricingUnit string `json:"pricingUnit,omitempty"`

	// Currency is the ISO 4217 currency code of amount.
	//
	// +kubebuilder:validation:Required
	Currency string `json:"currency"`

	// Amount is the price of one, before discount, as a decimal string in
	// currency (e.g. "2400.00"). The service is charged quantity times it,
	// every interval for a Recurring one.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(0|[1-9]\d*)(\.\d+)?$`
	Amount string `json:"amount,omitempty"`

	// DiscountPercentage is the discount off amount, a whole number up to
	// 100. Empty when it has none.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	DiscountPercentage int32 `json:"discountPercentage,omitempty"`

	// Interval is how often a Recurring service renews: monthly, quarterly
	// or annual. Empty for a OneTime one.
	//
	// +kubebuilder:validation:Optional
	Interval ChargeInterval `json:"interval,omitempty"`

	// BillingTiming is whether a Recurring service is billed at the start of
	// each period or at its end. Empty for a OneTime one.
	//
	// +kubebuilder:validation:Optional
	BillingTiming BillingTiming `json:"billingTiming,omitempty"`

	// ServicePeriod is when a OneTime service was, or will be, supplied,
	// such as an install date. Unset when it's the day it's charged.
	//
	// +kubebuilder:validation:Optional
	ServicePeriod *ServicePeriod `json:"servicePeriod,omitempty"`

	// StartsAt is when the customer got a Recurring service, at midnight UTC.
	//
	// +kubebuilder:validation:Optional
	StartsAt *metav1.Time `json:"startsAt,omitempty"`

	// NextRenewalAt is when its next period starts, or its first for one
	// that hasn't started. Unset when it has no more.
	//
	// +kubebuilder:validation:Optional
	NextRenewalAt *metav1.Time `json:"nextRenewalAt,omitempty"`

	// EndsAt is when the last period it's billed for ends, once it has an
	// end.
	//
	// +kubebuilder:validation:Optional
	EndsAt *metav1.Time `json:"endsAt,omitempty"`

	// LastBilledPeriod is the last period billed for it. Unset until its
	// first invoice.
	//
	// +kubebuilder:validation:Optional
	LastBilledPeriod *BilledPeriod `json:"lastBilledPeriod,omitempty"`
}

// ServiceLocation is where a service is supplied, as customers know it. The
// facility there, and its address, aren't part of it.
type ServiceLocation struct {
	// Name is the metadata.name of the Milo Location (e.g. "us-central-1").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// DisplayName is its city (e.g. "Dallas"), as invoices show it, or its
	// name when it has none.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	DisplayName string `json:"displayName"`
}

// BillingAccount is the Schema for the billingaccounts API. It represents a
// billing entity within an organization that is responsible for paying for
// service consumption.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Display Name",type=string,JSONPath=`.metadata.annotations.kubernetes\.io/display-name`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Currency",type=string,JSONPath=`.spec.currencyCode`
// +kubebuilder:printcolumn:name="Projects",type=integer,JSONPath=`.status.linkedProjectsCount`
// +kubebuilder:printcolumn:name="Payment Ready",type=string,JSONPath=`.status.conditions[?(@.type=="PaymentReady")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Organization"
// +genclient
type BillingAccount struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BillingAccountSpec   `json:"spec,omitempty"`
	Status BillingAccountStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// BillingAccountList contains a list of BillingAccount.
type BillingAccountList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BillingAccount `json:"items"`
}

func init() {
	SchemeBuilder.Register(&BillingAccount{}, &BillingAccountList{})
}
