// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InvoiceRequestMode says whether an InvoiceRequest only works out the
// invoice or also issues it.
//
// +kubebuilder:validation:Enum=Preview;Issue
type InvoiceRequestMode string

const (
	// InvoiceRequestModePreview reports what the account will be invoiced
	// next for its fixed charges, without creating anything. Before a
	// contract starts, that's its first invoice. Nothing reaches the
	// customer.
	InvoiceRequestModePreview InvoiceRequestMode = "Preview"

	// InvoiceRequestModeIssue creates the invoice now and sends it to the
	// customer, the same way as an invoice at the end of a billing cycle.
	// Providers that invoice fixed charges as soon as they're due, as
	// openmeter-provider does, have nothing to issue and fail it as
	// Unsupported.
	InvoiceRequestModeIssue InvoiceRequestMode = "Issue"
)

// InvoiceRequestPhase is where an InvoiceRequest is in its lifecycle.
//
// +kubebuilder:validation:Enum=Pending;Succeeded;Failed
type InvoiceRequestPhase string

const (
	// InvoiceRequestPhasePending means the invoicing provider hasn't
	// finished the request.
	InvoiceRequestPhasePending InvoiceRequestPhase = "Pending"

	// InvoiceRequestPhaseSucceeded means the provider finished the
	// request: status holds the invoice's lines, and for Issue, the
	// Invoice it created.
	InvoiceRequestPhaseSucceeded InvoiceRequestPhase = "Succeeded"

	// InvoiceRequestPhaseFailed means the provider couldn't finish the
	// request. The Completed condition says why.
	InvoiceRequestPhaseFailed InvoiceRequestPhase = "Failed"
)

// InvoiceRequestConditionCompleted is True once the invoicing provider has
// finished an InvoiceRequest, successfully or not. Reasons include
// Succeeded, NothingToInvoice (Issue with no charges waiting), Unsupported
// (the provider can't invoice on request) and Failed.
const InvoiceRequestConditionCompleted = "Completed"

// Reasons for the InvoiceRequest Completed condition.
const (
	InvoiceRequestReasonSucceeded        = "Succeeded"
	InvoiceRequestReasonNothingToInvoice = "NothingToInvoice"
	InvoiceRequestReasonUnsupported      = "Unsupported"
	InvoiceRequestReasonFailed           = "Failed"
)

// InvoiceRequestSpec defines the desired state of an InvoiceRequest.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +kubebuilder:validation:XValidation:rule="!has(self.draft) || !self.draft || self.mode == 'Preview'",message="draft is only for a Preview"
// +kubebuilder:validation:XValidation:rule="!has(self.contractDraft) || self.mode == 'Preview'",message="contractDraft is only for a Preview"
// +kubebuilder:validation:XValidation:rule="!has(self.offerChange) || (self.mode == 'Preview' && !has(self.contractDraft))",message="offerChange is only for a Preview, and not with contractDraft"
type InvoiceRequestSpec struct {
	// BillingAccountRef references the BillingAccount to invoice, in the
	// same namespace.
	//
	// +kubebuilder:validation:Required
	BillingAccountRef BillingAccountRef `json:"billingAccountRef"`

	// Mode is Preview to work out the invoice without creating it, or
	// Issue to create it and send it to the customer.
	//
	// +kubebuilder:validation:Required
	Mode InvoiceRequestMode `json:"mode"`

	// Draft, on a Preview, also leaves the invoice as a draft in the
	// invoicing provider's own system, for staff to open there: with Stripe,
	// a draft invoice in the Stripe dashboard. The draft is never finalized
	// or sent, and the provider deletes it after a day. status.draft links
	// to it. Providers that can't make one complete the Preview without it.
	//
	// +kubebuilder:validation:Optional
	Draft bool `json:"draft,omitempty"`

	// ContractDraft, on a Preview, previews the first invoice of a contract
	// that isn't published yet, instead of what the account is billed
	// for now. Its Offer must be a contract Offer for this billing account,
	// labelled with ContractBillingAccountLabel and
	// ContractOrganizationLabel, usually still at launch stage Draft.
	//
	// +kubebuilder:validation:Optional
	ContractDraft *InvoiceRequestContractDraft `json:"contractDraft,omitempty"`

	// OfferChange, on a Preview, previews the account's next invoice as if
	// it were moved onto another Offer, usually one still at launch stage
	// Draft. Nothing changes for the account. Only for an account billing
	// invoices.
	//
	// +kubebuilder:validation:Optional
	OfferChange *InvoiceRequestOfferChange `json:"offerChange,omitempty"`
}

// InvoiceRequestOfferChange is a move onto another Offer to preview, as
// BillingEntitlement.spec.offerRef or nextOffer would make it.
type InvoiceRequestOfferChange struct {
	// OfferRef names the Offer.
	//
	// +kubebuilder:validation:Required
	OfferRef OfferReference `json:"offerRef"`

	// From is the day it would apply from, at midnight UTC. Unset for
	// straight away.
	//
	// +kubebuilder:validation:Optional
	From *metav1.Time `json:"from,omitempty"`
}

// InvoiceRequestContractDraft is a contract to preview before it's
// published: its Offer, and the terms its BillingEntitlement would get.
//
// +kubebuilder:validation:XValidation:rule="has(self.billingDayOfMonth) == (has(self.billingDay) && self.billingDay == 'DayOfMonth')",message="billingDayOfMonth is required when billingDay is DayOfMonth, and not allowed otherwise"
type InvoiceRequestContractDraft struct {
	// OfferRef names the contract's Offer.
	//
	// +kubebuilder:validation:Required
	OfferRef OfferReference `json:"offerRef"`

	// StartsAt is when the contract would start, at midnight UTC, as
	// BillingContract.StartsAt.
	//
	// +kubebuilder:validation:Required
	StartsAt metav1.Time `json:"startsAt"`

	// BillingDay is the day of the month it would bill on, as
	// BillingContract.BillingDay. Defaults to StartDate.
	//
	// +kubebuilder:validation:Optional
	BillingDay ContractBillingDay `json:"billingDay,omitempty"`

	// BillingDayOfMonth is the day it would bill on when billingDay is
	// DayOfMonth, as BillingContract.BillingDayOfMonth.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=28
	BillingDayOfMonth int32 `json:"billingDayOfMonth,omitempty"`
}

// Labels on a contract's Offer, which the staff portal sets: the billing
// account it's for, and that account's organization.
const (
	ContractBillingAccountLabel = "billing.miloapis.com/contract-billing-account"
	ContractOrganizationLabel   = "billing.miloapis.com/contract-organization"
)

// InvoiceRequestLine is one charge on a requested invoice.
type InvoiceRequestLine struct {
	// Description names the charge, as it appears on the invoice.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=512
	Description string `json:"description"`

	// Period is the service period the charge covers. Unset for a one-time
	// charge.
	//
	// +kubebuilder:validation:Optional
	Period *InvoicePeriod `json:"period,omitempty"`

	// Amount is the charge after discounts and before tax, as a decimal
	// string (e.g. "1500.00").
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// Quantity is how many are charged, as a decimal string. Unset when
	// the provider didn't say.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Quantity string `json:"quantity,omitempty"`

	// UnitAmount is the price of one, before discounts, as a decimal
	// string. Unset when the provider didn't say.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	UnitAmount string `json:"unitAmount,omitempty"`

	// Discount is what discounts take off the charge, as a decimal string.
	// Amount is already after it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Discount string `json:"discount,omitempty"`

	// Tax is the tax on the charge, as a decimal string. Unset when the
	// provider didn't work out tax.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Tax string `json:"tax,omitempty"`
}

// InvoiceRequestDraft is the draft a Preview with draft left in the
// invoicing provider's own system.
type InvoiceRequestDraft struct {
	// URL opens the draft in the provider's dashboard.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url"`

	// ExpiresAt is when the provider deletes the draft.
	//
	// +kubebuilder:validation:Optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// InvoiceRequestInvoiceRef references the Invoice an Issue request created.
type InvoiceRequestInvoiceRef struct {
	// Name is the name of the Invoice in the same namespace.
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`
}

// InvoiceRequestStatus defines the observed state of an InvoiceRequest.
// Written by the invoicing provider, and by billing for an account it
// invoices.
type InvoiceRequestStatus struct {
	// Phase is Pending until the provider finishes the request, then
	// Succeeded or Failed.
	//
	// +kubebuilder:validation:Optional
	Phase InvoiceRequestPhase `json:"phase,omitempty"`

	// CurrencyCode is the ISO 4217 currency of the amounts.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[A-Z]{3}$`
	CurrencyCode string `json:"currencyCode,omitempty"`

	// InvoiceDate is the date of the invoice a Preview shows, for an account
	// billing invoices.
	//
	// +kubebuilder:validation:Optional
	InvoiceDate *metav1.Time `json:"invoiceDate,omitempty"`

	// InvoiceLines are the invoice's lines as billing builds them, staff's
	// included, for an account it invoices. The invoicing provider works out
	// their tax, and completes lines, tax and the totals from them.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=1000
	// +listType=atomic
	InvoiceLines []InvoiceLine `json:"invoiceLines,omitempty"`

	// Lines are the invoice's charges.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=1000
	// +listType=atomic
	Lines []InvoiceRequestLine `json:"lines,omitempty"`

	// Total is the sum of the lines, before tax, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Total string `json:"total,omitempty"`

	// Tax is the invoice's tax, as a decimal string, worked out from the
	// customer's address, tax IDs and exemptions and each charge's tax
	// code. Unset when the provider didn't work out tax.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Tax string `json:"tax,omitempty"`

	// TotalWithTax is what the customer would pay: Total plus Tax. Unset
	// with Tax.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	TotalWithTax string `json:"totalWithTax,omitempty"`

	// StartingBalance is the account's balance the provider carries onto
	// the invoice, as a decimal string: positive for what the customer
	// already owes, such as an earlier invoice too small to charge,
	// negative for credit. Unset when the provider didn't say.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	StartingBalance string `json:"startingBalance,omitempty"`

	// AmountDue is what the customer would be charged: TotalWithTax with
	// StartingBalance applied. Unset when the provider didn't say.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	AmountDue string `json:"amountDue,omitempty"`

	// Draft links to the draft a Preview with spec.draft left in the
	// invoicing provider's own system.
	//
	// +kubebuilder:validation:Optional
	Draft *InvoiceRequestDraft `json:"draft,omitempty"`

	// InvoiceRef references the Invoice an Issue request created, once the
	// provider has recorded it.
	//
	// +kubebuilder:validation:Optional
	InvoiceRef *InvoiceRequestInvoiceRef `json:"invoiceRef,omitempty"`

	// CompletedAt is when the provider finished the request.
	//
	// +kubebuilder:validation:Optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// Conditions represent the latest available observations of the
	// request. See InvoiceRequestConditionCompleted.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the most recent generation observed by the
	// invoicing provider.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// InvoiceRequest is the Schema for the invoicerequests API.
//
// An InvoiceRequest asks the invoicing provider about a billing account's
// fixed charges: the one-time and recurring charges of its Offer, such as
// a contract's setup fee and monthly fee. Usage isn't covered. Staff use a
// Preview to check a new contract's billing before it starts: it reports
// the first invoice's lines without creating anything. An Issue asks the
// provider to invoice the charges now, for providers that wait for the end
// of the billing cycle.
//
// For an account billing invoices, a Preview is its upcoming invoice, usage
// so far included, worked out by the code that builds the invoice itself,
// with any spec.offerChange made.
//
// Invoices themselves stay provider-written: an Issue request leads the
// provider to create one, which status.invoiceRef then names. Each
// request is owned by its billing account and is done once its phase is
// Succeeded or Failed; create a new one to ask again.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Account",type=string,JSONPath=`.spec.billingAccountRef.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Total",type=string,JSONPath=`.status.total`
// +kubebuilder:printcolumn:name="Invoice",type=string,JSONPath=`.status.invoiceRef.name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Organization"
// +genclient
type InvoiceRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InvoiceRequestSpec   `json:"spec,omitempty"`
	Status InvoiceRequestStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// InvoiceRequestList contains a list of InvoiceRequest.
type InvoiceRequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InvoiceRequest `json:"items"`
}

func init() {
	SchemeBuilder.Register(&InvoiceRequest{}, &InvoiceRequestList{})
}
