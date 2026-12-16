// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InvoicePhase represents the payment lifecycle state of an Invoice.
// +kubebuilder:validation:Enum=Open;Paid;PastDue;Void
type InvoicePhase string

const (
	// InvoicePhaseOpen indicates the invoice has been issued and payment
	// is outstanding but not yet past due.
	InvoicePhaseOpen InvoicePhase = "Open"

	// InvoicePhasePaid indicates the invoice has been paid in full
	// (amountDue has reached zero).
	InvoicePhasePaid InvoicePhase = "Paid"

	// InvoicePhasePastDue indicates the invoice remains unpaid past its
	// due date.
	InvoicePhasePastDue InvoicePhase = "PastDue"

	// InvoicePhaseVoid indicates the invoice has been voided and is no
	// longer collectible.
	InvoicePhaseVoid InvoicePhase = "Void"
)

// InvoiceConditionReady is set on Invoice by the owning invoicing
// provider once status has been fully projected. Reason values include
// Paid and CurrencyMismatch.
const InvoiceConditionReady = "Ready"

// InvoiceSpec defines the desired state of an Invoice.
//
// An Invoice is created by an invoicing provider, from an invoice in its
// own system, or by billing, when it sends an InvoiceDraft. Never by a
// consumer or the portal. Spec fields are immutable once set.
//
// +kubebuilder:validation:XValidation:rule="has(self.daysUntilDue) == has(oldSelf.daysUntilDue) && (!has(self.daysUntilDue) || self.daysUntilDue == oldSelf.daysUntilDue)",message="daysUntilDue is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.credits) == has(oldSelf.credits) && (!has(self.credits) || self.credits == oldSelf.credits)",message="credits are immutable"
// +kubebuilder:validation:XValidation:rule="has(self.lines) == has(oldSelf.lines) && (!has(self.lines) || self.lines == oldSelf.lines)",message="lines are immutable"
type InvoiceSpec struct {
	// BillingAccountRef references the BillingAccount this invoice
	// belongs to. The BillingAccount must reside in the same namespace.
	// Immutable once set.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="billingAccountRef is immutable"
	BillingAccountRef BillingAccountRef `json:"billingAccountRef"`

	// Period is the billing period this invoice covers. Immutable once set.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="period is immutable"
	Period InvoicePeriod `json:"period"`

	// DaysUntilDue, on an invoice billing built, is how many days the
	// customer has to pay it, in place of the net days of the account's
	// payment terms. Immutable once set.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=365
	DaysUntilDue *int32 `json:"daysUntilDue,omitempty"`

	// Lines, on an invoice billing built, are what it bills: the lines of
	// the InvoiceDraft it was sent from, without their staff notes or who
	// added them. The
	// invoicing provider writes them to its system and reports back in
	// status. An invoice a provider made from its own system has none.
	// Immutable once set. At most 250, the most a Stripe invoice takes.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=250
	// +kubebuilder:validation:XValidation:rule="self.all(l, !has(l.note))",message="an invoice's lines have no staff notes"
	// +kubebuilder:validation:XValidation:rule="self.all(l, !has(l.addedBy))",message="an invoice's lines don't say which staff added them"
	// +listType=atomic
	Lines []InvoiceLine `json:"lines,omitempty"`

	// Credits, on an invoice billing built, are the account's credits it may
	// use, in the order to use them, each with what was left of it when the
	// invoice was sent. Only the invoicing provider knows the tax, so it
	// works out what the invoice uses, with billing's pkg/credits, takes it
	// off what's due, and reports it in status.credits and
	// status.creditsApplied. Immutable once set.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=atomic
	Credits []InvoiceCredit `json:"credits,omitempty"`
}

// InvoiceCredit is a credit an invoice may use.
type InvoiceCredit struct {
	// Grant is the CreditGrant's name, in the invoice's namespace.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Grant string `json:"grant"`

	// Amount is the most the invoice may use of it, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]{1,2})?$`
	// +kubebuilder:validation:MaxLength=32
	Amount string `json:"amount"`

	// Services limits it to the lines with these service keys. Unset, it
	// pays for any line.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=atomic
	Services []string `json:"services,omitempty"`
}

// AppliedCredit is what an invoice used of a credit.
type AppliedCredit struct {
	// Grant is the CreditGrant's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Grant string `json:"grant"`

	// Amount is how much of it paid for the invoice, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]{1,2})?$`
	Amount string `json:"amount"`
}

// InvoicePeriod is the closed billing window covered by an Invoice.
//
// +kubebuilder:validation:XValidation:rule="self.start <= self.end",message="period.start must be less than or equal to period.end"
type InvoicePeriod struct {
	// Start is the inclusive start of the billing period.
	//
	// +kubebuilder:validation:Required
	Start metav1.Time `json:"start"`

	// End is the inclusive end of the billing period.
	//
	// +kubebuilder:validation:Required
	End metav1.Time `json:"end"`
}

// InvoiceStatus defines the observed state of an Invoice. Populated
// exclusively by the invoicing provider.
type InvoiceStatus struct {
	// Phase represents the current payment lifecycle phase.
	//
	// +kubebuilder:validation:Optional
	Phase InvoicePhase `json:"phase,omitempty"`

	// CurrencyCode is the ISO 4217 currency code for the invoice totals.
	// Must match BillingAccount.spec.currencyCode; providers that detect
	// a mismatch surface Ready=False with reason CurrencyMismatch.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[A-Z]{3}$`
	CurrencyCode string `json:"currencyCode,omitempty"`

	// Total is the invoice total as computed by the provider, expressed
	// as a decimal string (e.g. "482.19").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Total string `json:"total,omitempty"`

	// AmountPaid is the amount collected so far, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	AmountPaid string `json:"amountPaid,omitempty"`

	// AmountDue is the remaining balance. Provider-authoritative — not
	// derived client-side from total and amountPaid.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	AmountDue string `json:"amountDue,omitempty"`

	// CreditsApplied is the total amount of credits applied to this invoice,
	// expressed as a decimal string (e.g. "50.00"). Credit comes off after
	// tax: total is before it, and amountDue after.
	//
	// On an invoice with spec.credits, the provider sets it once it has
	// settled what the invoice uses: "0.00" for one that uses none, that will
	// never be issued, or that was voided, which gives its credit back.
	// Until then billing sends the account no other invoice, since that one
	// may use the same credit.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	CreditsApplied string `json:"creditsApplied,omitempty"`

	// Credits are what the invoice used of each credit in spec.credits. They
	// add up to creditsApplied.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=grant
	Credits []AppliedCredit `json:"credits,omitempty"`

	// DueDate is when payment is due.
	//
	// +kubebuilder:validation:Optional
	DueDate *metav1.Time `json:"dueDate,omitempty"`

	// PaidAt is set once amountDue reaches zero.
	//
	// +kubebuilder:validation:Optional
	PaidAt *metav1.Time `json:"paidAt,omitempty"`

	// Number is the invoice's number as the customer sees it, on the
	// invoice document and for their accounting, such as "1042-0003".
	// The provider assigns it when the invoice is issued, so a draft has
	// none, and its format is the provider's: treat it as an opaque display
	// string. It's not the object's name, which is internal.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	Number string `json:"number,omitempty"`

	// DocumentUri is a provider-hosted link to the human-readable
	// invoice document (PDF or HTML).
	//
	// +kubebuilder:validation:Optional
	DocumentURI string `json:"documentUri,omitempty"`

	// Conditions represent the latest available observations of the
	// invoice's state. See InvoiceConditionReady.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the most recent generation observed by the
	// reconciling provider controller.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// Invoice is the Schema for the invoices API.
//
// Invoice is the vendor-agnostic record of a billing account's invoice
// for a period. A provider writes the ones it made from its own system,
// named `<billing-account>-<year>-<month>`. Billing writes the ones it
// built, with their lines, when it sends an InvoiceDraft, under the
// draft's name. Either way the name is deterministic, so creation is
// idempotent. Vendor identifiers live as provider-prefixed annotations,
// not typed fields, and the invoicing provider writes status.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Account",type=string,JSONPath=`.spec.billingAccountRef.name`
// +kubebuilder:printcolumn:name="Number",type=string,JSONPath=`.status.number`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Total",type=string,JSONPath=`.status.total`
// +kubebuilder:printcolumn:name="Amount Due",type=string,JSONPath=`.status.amountDue`
// +kubebuilder:printcolumn:name="Due",type=string,JSONPath=`.status.dueDate`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Organization"
// +genclient
type Invoice struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InvoiceSpec   `json:"spec,omitempty"`
	Status InvoiceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// InvoiceList contains a list of Invoice.
type InvoiceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Invoice `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Invoice{}, &InvoiceList{})
}
