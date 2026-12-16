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

	// IssuedAt is when the provider issued the invoice: finalized it, gave
	// it its number, and charged or sent it. Unset on an invoice projected
	// before the provider reported it.
	//
	// +kubebuilder:validation:Optional
	IssuedAt *metav1.Time `json:"issuedAt,omitempty"`

	// VoidedAt is when the invoice was voided or written off. Set with
	// voidReason, on an invoice whose phase is Void.
	//
	// +kubebuilder:validation:Optional
	VoidedAt *metav1.Time `json:"voidedAt,omitempty"`

	// VoidReason says why a Void invoice is no longer collectible: Voided
	// for one that was cancelled, Uncollectible for one written off as bad
	// debt.
	//
	// +kubebuilder:validation:Optional
	VoidReason InvoiceVoidReason `json:"voidReason,omitempty"`

	// Subtotal is the sum of the lines before discounts and tax, as a
	// decimal string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Subtotal string `json:"subtotal,omitempty"`

	// Discount is the sum of the discounts on the lines, as a decimal
	// string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Discount string `json:"discount,omitempty"`

	// Tax is the tax charged on the invoice, as a decimal string: total is
	// subtotal, less discount, plus tax. Unset when the provider didn't
	// work out tax. Taxes breaks it down.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Tax string `json:"tax,omitempty"`

	// StartingBalance is the account's balance the provider carried onto
	// the invoice, as a decimal string: positive for what the customer
	// already owed, negative for credit. Unset when there was none.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	StartingBalance string `json:"startingBalance,omitempty"`

	// Lines are the charges on the invoice, in the invoice's order. Empty
	// when the provider didn't report them.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=500
	// +listType=map
	// +listMapKey=key
	Lines []InvoiceStatusLine `json:"lines,omitempty"`

	// Taxes break tax down by what was charged and where. An entry with a
	// zero amount says why nothing was charged.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=atomic
	Taxes []InvoiceTax `json:"taxes,omitempty"`

	// Payments are the payments of the invoice, oldest first: the ones
	// that succeeded, failed, are pending or were canceled. A payment is
	// one entry however many times it's tried, so one that's declined and
	// later succeeds goes from Failed to Succeeded. AmountPaid is the
	// provider's total of the ones that succeeded.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=id
	Payments []InvoicePayment `json:"payments,omitempty"`

	// CreditNotes are the credit notes issued against the invoice, oldest
	// first. A credit note reduces what the invoice charged: before it's
	// paid, by lowering amountDue; after, by refunding the customer or
	// crediting their balance.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=id
	CreditNotes []InvoiceCreditNote `json:"creditNotes,omitempty"`

	// Refunds are the money returned to the customer from the invoice's
	// payments, oldest first, whether or not a credit note was issued with
	// them.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=id
	Refunds []InvoiceRefund `json:"refunds,omitempty"`

	// Disputes are the chargebacks and inquiries the customer's bank opened
	// against the invoice's payments, oldest first.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=20
	// +listType=map
	// +listMapKey=id
	Disputes []InvoiceDispute `json:"disputes,omitempty"`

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

// InvoiceVoidReason is why a Void invoice is no longer collectible.
//
// +kubebuilder:validation:Enum=Voided;Uncollectible
type InvoiceVoidReason string

const (
	// InvoiceVoidReasonVoided is an invoice that was cancelled: it's no
	// longer owed.
	InvoiceVoidReasonVoided InvoiceVoidReason = "Voided"
	// InvoiceVoidReasonUncollectible is an invoice written off as bad debt:
	// it was owed and won't be collected.
	InvoiceVoidReasonUncollectible InvoiceVoidReason = "Uncollectible"
)

// InvoiceStatusLineSourceType is what an invoice line bills.
//
// +kubebuilder:validation:Enum=Usage;Fee;Staff
type InvoiceStatusLineSourceType string

const (
	// InvoiceStatusLineSourceUsage is metered usage, at a Usage pricing's rates.
	InvoiceStatusLineSourceUsage InvoiceStatusLineSourceType = "Usage"
	// InvoiceStatusLineSourceFee is a fixed fee from the account's Offer or
	// contract: one-time or recurring.
	InvoiceStatusLineSourceFee InvoiceStatusLineSourceType = "Fee"
	// InvoiceStatusLineSourceStaff is a line that staff added.
	InvoiceStatusLineSourceStaff InvoiceStatusLineSourceType = "Staff"
)

// InvoiceStatusLine is one line of an issued invoice, as the provider
// reports it: what a previewed line has, plus what it bills and how it was
// taxed. InvoiceLine, in spec, is a line billing asked for.
type InvoiceStatusLine struct {
	// Key identifies the line within the invoice. It's the provider's, and
	// stays the same for as long as the line is on the invoice.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`

	InvoiceRequestLine `json:",inline"`

	// Source is what the line bills. Unset when the provider can't say,
	// such as on an invoice it didn't write.
	//
	// +kubebuilder:validation:Optional
	Source *InvoiceStatusLineSource `json:"source,omitempty"`

	// TaxCode is the tax engine's code the line was taxed under: its
	// pricing's, the line's own, or the billing profile's default.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	TaxCode string `json:"taxCode,omitempty"`
}

// InvoiceStatusLineSource is what an invoice line bills.
type InvoiceStatusLineSource struct {
	// Type is Usage, Fee or Staff.
	//
	// +kubebuilder:validation:Required
	Type InvoiceStatusLineSourceType `json:"type"`

	// ServicePricingRef names the pricing the line was billed at. Unset for
	// a custom item staff added, which has no pricing of its own.
	//
	// +kubebuilder:validation:Optional
	ServicePricingRef *InvoiceServicePricingRef `json:"servicePricingRef,omitempty"`
}

// InvoiceServicePricingRef names the ServicePricing an invoice line was
// billed at.
type InvoiceServicePricingRef struct {
	// Name of the ServicePricing.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace of the ServicePricing.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=milo-system
	Namespace string `json:"namespace,omitempty"`
}

// InvoiceTaxReason is why an invoice's tax entry has the amount it has.
// Providers map their tax engine's reasons to these; one they can't map is
// Unknown.
//
// +kubebuilder:validation:Enum=Taxed;ReducedRate;ZeroRated;ReverseCharge;CustomerExempt;ProductExempt;NotCollecting;NotSubjectToTax;Unknown
type InvoiceTaxReason string

const (
	// InvoiceTaxReasonTaxed is tax charged at the standard rate.
	InvoiceTaxReasonTaxed InvoiceTaxReason = "Taxed"
	// InvoiceTaxReasonReducedRate is tax charged at a reduced rate, or on
	// part of the amount.
	InvoiceTaxReasonReducedRate InvoiceTaxReason = "ReducedRate"
	// InvoiceTaxReasonZeroRated is a sale that's taxable at a rate of zero.
	InvoiceTaxReasonZeroRated InvoiceTaxReason = "ZeroRated"
	// InvoiceTaxReasonReverseCharge is tax the customer accounts for
	// themselves, such as a business customer in another country.
	InvoiceTaxReasonReverseCharge InvoiceTaxReason = "ReverseCharge"
	// InvoiceTaxReasonCustomerExempt is a customer that's exempt from tax.
	InvoiceTaxReasonCustomerExempt InvoiceTaxReason = "CustomerExempt"
	// InvoiceTaxReasonProductExempt is a product that isn't taxed where
	// the customer is.
	InvoiceTaxReasonProductExempt InvoiceTaxReason = "ProductExempt"
	// InvoiceTaxReasonNotCollecting is a place where we aren't registered
	// to collect tax.
	InvoiceTaxReasonNotCollecting InvoiceTaxReason = "NotCollecting"
	// InvoiceTaxReasonNotSubjectToTax is a sale outside the scope of tax
	// where the customer is.
	InvoiceTaxReasonNotSubjectToTax InvoiceTaxReason = "NotSubjectToTax"
	// InvoiceTaxReasonUnknown is a reason the provider couldn't map.
	InvoiceTaxReasonUnknown InvoiceTaxReason = "Unknown"
)

// InvoiceTax is one tax on an invoice: what was charged, where, and why.
type InvoiceTax struct {
	// Name is what the invoice calls the tax, such as "Sales Tax" or
	// "VAT".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name,omitempty"`

	// Jurisdiction is where the tax is charged, as the invoice shows it,
	// such as "California" or "United Kingdom".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	Jurisdiction string `json:"jurisdiction,omitempty"`

	// Country is the jurisdiction's ISO 3166-1 alpha-2 country code.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[A-Z]{2}$`
	Country string `json:"country,omitempty"`

	// State is the jurisdiction's ISO 3166-2 subdivision code, without the
	// country, such as "CA".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=8
	State string `json:"state,omitempty"`

	// Rate is the percentage charged, as a decimal string (e.g. "8.25").
	// Unset when no rate applied.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Rate string `json:"rate,omitempty"`

	// TaxableAmount is what the rate was applied to, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	TaxableAmount string `json:"taxableAmount,omitempty"`

	// Amount is the tax, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// Reason is why the amount is what it is.
	//
	// +kubebuilder:validation:Optional
	Reason InvoiceTaxReason `json:"reason,omitempty"`
}

// InvoicePaymentStatus is where one payment of an invoice stands.
//
// +kubebuilder:validation:Enum=Succeeded;Failed;Pending;Canceled
type InvoicePaymentStatus string

const (
	// InvoicePaymentStatusSucceeded is a payment that was collected.
	InvoicePaymentStatusSucceeded InvoicePaymentStatus = "Succeeded"
	// InvoicePaymentStatusFailed is a payment whose latest try was declined
	// or errored. It may be tried again.
	InvoicePaymentStatusFailed InvoicePaymentStatus = "Failed"
	// InvoicePaymentStatusPending is a payment that's started and hasn't
	// settled, such as a bank debit, or one waiting on the customer.
	InvoicePaymentStatusPending InvoicePaymentStatus = "Pending"
	// InvoicePaymentStatusCanceled is a payment that was abandoned before
	// it was collected.
	InvoicePaymentStatusCanceled InvoicePaymentStatus = "Canceled"
)

// InvoicePaymentMethodType is the means of one payment.
//
// +kubebuilder:validation:Enum=Card;BankAccount;BankTransfer;OutOfBand;Other
type InvoicePaymentMethodType string

const (
	// InvoicePaymentMethodCard is a card.
	InvoicePaymentMethodCard InvoicePaymentMethodType = "Card"
	// InvoicePaymentMethodBankAccount is a debit from a bank account.
	InvoicePaymentMethodBankAccount InvoicePaymentMethodType = "BankAccount"
	// InvoicePaymentMethodBankTransfer is money the customer sent, such as
	// a wire.
	InvoicePaymentMethodBankTransfer InvoicePaymentMethodType = "BankTransfer"
	// InvoicePaymentMethodOutOfBand is a payment made outside the provider
	// and recorded by hand.
	InvoicePaymentMethodOutOfBand InvoicePaymentMethodType = "OutOfBand"
	// InvoicePaymentMethodOther is any other means.
	InvoicePaymentMethodOther InvoicePaymentMethodType = "Other"
)

// InvoicePayment is one payment of an invoice, as it stands now. It isn't a
// history of tries: a payment that fails and is tried again stays one
// entry.
type InvoicePayment struct {
	// ID is the provider's identifier for the payment. Treat it as opaque:
	// it keys the list and is what support quotes to the provider.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`

	// Status is Succeeded, Failed, Pending or Canceled.
	//
	// +kubebuilder:validation:Required
	Status InvoicePaymentStatus `json:"status"`

	// Amount is what was paid, or what the payment is for while it hasn't
	// succeeded, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// Time is when the payment reached its status: when it was collected,
	// when it failed, or when it started.
	//
	// +kubebuilder:validation:Required
	Time metav1.Time `json:"time"`

	// Method is how the customer paid. Unset when the provider doesn't
	// know.
	//
	// +kubebuilder:validation:Optional
	Method *InvoicePaymentMethod `json:"method,omitempty"`

	// FailureReason is why a Failed payment failed, as a DeclineReason
	// (e.g. "InsufficientFunds").
	//
	// +kubebuilder:validation:Optional
	FailureReason DeclineReason `json:"failureReason,omitempty"`

	// Reference is what the payer quoted with the payment, so it can be
	// matched to a bank statement: a bank transfer's remittance reference,
	// or the reference given when a payment made outside the provider was
	// recorded. Unset for a card or debit, or when none was given.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	Reference string `json:"reference,omitempty"`
}

// InvoiceCreditNoteStatus is where a credit note stands.
//
// +kubebuilder:validation:Enum=Issued;Void
type InvoiceCreditNoteStatus string

const (
	// InvoiceCreditNoteStatusIssued is a credit note in effect.
	InvoiceCreditNoteStatusIssued InvoiceCreditNoteStatus = "Issued"
	// InvoiceCreditNoteStatusVoid is a credit note that was cancelled: what
	// it credited is owed again.
	InvoiceCreditNoteStatusVoid InvoiceCreditNoteStatus = "Void"
)

// InvoiceCreditReason is why a credit note was issued or a refund made.
//
// +kubebuilder:validation:Enum=Duplicate;Fraudulent;OrderChange;ProductUnsatisfactory;RequestedByCustomer;Other
type InvoiceCreditReason string

const (
	// InvoiceCreditReasonDuplicate is a charge made twice.
	InvoiceCreditReasonDuplicate InvoiceCreditReason = "Duplicate"
	// InvoiceCreditReasonFraudulent is a charge the customer didn't make.
	InvoiceCreditReasonFraudulent InvoiceCreditReason = "Fraudulent"
	// InvoiceCreditReasonOrderChange is a change to what was ordered.
	InvoiceCreditReasonOrderChange InvoiceCreditReason = "OrderChange"
	// InvoiceCreditReasonProductUnsatisfactory is a service that fell short.
	InvoiceCreditReasonProductUnsatisfactory InvoiceCreditReason = "ProductUnsatisfactory"
	// InvoiceCreditReasonRequestedByCustomer is a refund the customer
	// asked for.
	InvoiceCreditReasonRequestedByCustomer InvoiceCreditReason = "RequestedByCustomer"
	// InvoiceCreditReasonOther is any other reason, or none given.
	InvoiceCreditReasonOther InvoiceCreditReason = "Other"
)

// InvoiceCreditNote is a credit note against an invoice: a document that
// reduces what the invoice charged.
type InvoiceCreditNote struct {
	// ID is the provider's identifier for the credit note.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`

	// Number is the credit note's number as the customer sees it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	Number string `json:"number,omitempty"`

	// Status is Issued or Void.
	//
	// +kubebuilder:validation:Required
	Status InvoiceCreditNoteStatus `json:"status"`

	// Amount is what the credit note takes off the invoice, tax included,
	// as a decimal string.
	//
	// Where the money went is reported separately: as a refund in refunds,
	// as credit on the customer's balance, or as less due on an unpaid
	// invoice. A part settled outside the provider, such as a refund made
	// by bank transfer, is reported as a Succeeded refund with this credit
	// note's ID as its CreditNoteID and no PaymentID. Without that refund
	// the account would show credit it doesn't hold.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// IssuedAt is when it was issued.
	//
	// +kubebuilder:validation:Required
	IssuedAt metav1.Time `json:"issuedAt"`

	// VoidedAt is when a Void credit note was voided.
	//
	// +kubebuilder:validation:Optional
	VoidedAt *metav1.Time `json:"voidedAt,omitempty"`

	// Reason is why it was issued.
	//
	// +kubebuilder:validation:Optional
	Reason InvoiceCreditReason `json:"reason,omitempty"`

	// Memo is the note shown to the customer on the credit note.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=500
	Memo string `json:"memo,omitempty"`
}

// InvoiceRefundStatus is where a refund stands.
//
// +kubebuilder:validation:Enum=Succeeded;Pending;Failed;Canceled
type InvoiceRefundStatus string

const (
	// InvoiceRefundStatusSucceeded is money that reached the customer.
	InvoiceRefundStatusSucceeded InvoiceRefundStatus = "Succeeded"
	// InvoiceRefundStatusPending is a refund on its way.
	InvoiceRefundStatusPending InvoiceRefundStatus = "Pending"
	// InvoiceRefundStatusFailed is a refund the customer's bank or card
	// turned back.
	InvoiceRefundStatusFailed InvoiceRefundStatus = "Failed"
	// InvoiceRefundStatusCanceled is a refund called off before it was
	// sent.
	InvoiceRefundStatusCanceled InvoiceRefundStatus = "Canceled"
)

// InvoiceRefund is money returned to the customer from one of the
// invoice's payments.
type InvoiceRefund struct {
	// ID is the provider's identifier for the refund.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`

	// Status is Succeeded, Pending, Failed or Canceled.
	//
	// +kubebuilder:validation:Required
	Status InvoiceRefundStatus `json:"status"`

	// Amount is what was returned, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// Time is when the refund reached its status.
	//
	// +kubebuilder:validation:Required
	Time metav1.Time `json:"time"`

	// PaymentID is the id, in payments, of the payment it returns money
	// from. Unset for a refund made outside the provider.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	PaymentID string `json:"paymentId,omitempty"`

	// CreditNoteID is the id, in creditNotes, of the credit note the refund
	// was issued with. Unset for a refund made on its own, which leaves the
	// invoice as charged: the ledger then takes the refund off what the
	// invoice charged, as a credit note would have.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	CreditNoteID string `json:"creditNoteId,omitempty"`

	// Reason is why the money was returned.
	//
	// +kubebuilder:validation:Optional
	Reason InvoiceCreditReason `json:"reason,omitempty"`
}

// InvoiceDisputeStatus is where a dispute stands.
//
// +kubebuilder:validation:Enum=Inquiry;Open;Won;Lost
type InvoiceDisputeStatus string

const (
	// InvoiceDisputeStatusInquiry is a question from the customer's bank
	// before a chargeback. No money has moved.
	InvoiceDisputeStatusInquiry InvoiceDisputeStatus = "Inquiry"
	// InvoiceDisputeStatusOpen is a chargeback being decided. The disputed
	// amount was taken back from the payment when it opened.
	InvoiceDisputeStatusOpen InvoiceDisputeStatus = "Open"
	// InvoiceDisputeStatusWon is a chargeback decided for us: the disputed
	// amount was returned.
	InvoiceDisputeStatusWon InvoiceDisputeStatus = "Won"
	// InvoiceDisputeStatusLost is a chargeback decided for the customer:
	// the disputed amount is gone.
	InvoiceDisputeStatusLost InvoiceDisputeStatus = "Lost"
)

// InvoiceDispute is a chargeback, or an inquiry that may become one,
// against one of the invoice's payments.
type InvoiceDispute struct {
	// ID is the provider's identifier for the dispute.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ID string `json:"id"`

	// Status is Inquiry, Open, Won or Lost. An inquiry that's closed
	// without a chargeback stays Inquiry with closedAt set.
	//
	// +kubebuilder:validation:Required
	Status InvoiceDisputeStatus `json:"status"`

	// Amount is what's disputed, as a decimal string.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	Amount string `json:"amount"`

	// OpenedAt is when the customer's bank opened it.
	//
	// +kubebuilder:validation:Required
	OpenedAt metav1.Time `json:"openedAt"`

	// ClosedAt is when it was decided or closed.
	//
	// +kubebuilder:validation:Optional
	ClosedAt *metav1.Time `json:"closedAt,omitempty"`

	// PaymentID is the id, in payments, of the disputed payment.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	PaymentID string `json:"paymentId,omitempty"`

	// Reason is the bank's reason, as the provider gives it (e.g.
	// "fraudulent", "product_not_received"). Treat it as a display string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	Reason string `json:"reason,omitempty"`
}

// InvoicePaymentMethod is how one payment was made. Like a PaymentMethod's
// details, it holds only what's safe to show.
type InvoicePaymentMethod struct {
	// Type is Card, BankAccount, BankTransfer, OutOfBand or Other.
	//
	// +kubebuilder:validation:Required
	Type InvoicePaymentMethodType `json:"type"`

	// PaymentMethodRef names the account's PaymentMethod that was charged,
	// in the invoice's namespace. Unset when the payment wasn't made with
	// one, such as a bank transfer.
	//
	// +kubebuilder:validation:Optional
	PaymentMethodRef *InvoicePaymentMethodRef `json:"paymentMethodRef,omitempty"`

	// Brand is a card's network (e.g. "visa").
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	Brand string `json:"brand,omitempty"`

	// Last4 is the last four digits of the card or bank account.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=4
	Last4 string `json:"last4,omitempty"`

	// BankName is the bank a bank account is with.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	BankName string `json:"bankName,omitempty"`
}

// InvoicePaymentMethodRef names a PaymentMethod in the invoice's
// namespace.
type InvoicePaymentMethodRef struct {
	// Name of the PaymentMethod.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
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
