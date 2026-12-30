// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InvoiceDraftPhase is where an invoice draft is on its way to being sent.
//
// +kubebuilder:validation:Enum=Draft;Frozen;Held;Sent;Skipped
type InvoiceDraftPhase string

const (
	// InvoiceDraftPhaseDraft is being built: billing rebuilds its own lines
	// as services and usage change, and staff can change theirs.
	InvoiceDraftPhaseDraft InvoiceDraftPhase = "Draft"
	// InvoiceDraftPhaseFrozen was built a last time on its date and its
	// lines no longer change. It's checked before it's sent.
	InvoiceDraftPhaseFrozen InvoiceDraftPhase = "Frozen"
	// InvoiceDraftPhaseHeld failed a check and waits for staff to release
	// it. status.holds says why. Until then billing keeps an account's
	// invoice up to date, so usage put right is put right on it, and staff
	// can change their lines.
	InvoiceDraftPhaseHeld InvoiceDraftPhase = "Held"
	// InvoiceDraftPhaseSent has been sent: billing created the customer's
	// Invoice from it, named in status.invoiceRef.
	InvoiceDraftPhaseSent InvoiceDraftPhase = "Sent"
	// InvoiceDraftPhaseSkipped had no lines when it was frozen, so no
	// Invoice was made from it.
	InvoiceDraftPhaseSkipped InvoiceDraftPhase = "Skipped"
)

// InvoiceDraftSend is when an invoice draft is sent. Billing's upcoming
// invoice is OnDate; a separate invoice staff make is Manual while they
// prepare it, and Now to send it.
//
// +kubebuilder:validation:Enum=OnDate;Manual;Now
type InvoiceDraftSend string

const (
	// InvoiceDraftSendOnDate sends it on spec.date, the account's invoice
	// date: the upcoming invoice, which only billing makes.
	InvoiceDraftSendOnDate InvoiceDraftSend = "OnDate"
	// InvoiceDraftSendManual keeps a separate invoice as a draft until
	// staff change it to Now.
	InvoiceDraftSendManual InvoiceDraftSend = "Manual"
	// InvoiceDraftSendNow sends it straight away: a separate invoice staff
	// make for a credit concern or a very large order.
	InvoiceDraftSendNow InvoiceDraftSend = "Now"
)

// InvoiceLineSource is where an invoice line comes from.
//
// +kubebuilder:validation:Enum=Service;Usage;Credit;Staff
type InvoiceLineSource string

const (
	// InvoiceLineSourceService bills a service's period. Written by
	// billing.
	InvoiceLineSourceService InvoiceLineSource = "Service"
	// InvoiceLineSourceUsage bills a usage price over a usage period.
	// Written by billing.
	InvoiceLineSourceUsage InvoiceLineSource = "Usage"
	// InvoiceLineSourceCredit gives back part of what was billed for a
	// service or usage period, or applies a credit. Written by billing.
	InvoiceLineSourceCredit InvoiceLineSource = "Credit"
	// InvoiceLineSourceStaff was added by staff.
	InvoiceLineSourceStaff InvoiceLineSource = "Staff"
)

// NontaxableTaxCode is the tax code of a line that's never taxed, wherever
// the customer is.
const NontaxableTaxCode = "txcd_00000000"

// InvoiceDraftSpec is an invoice before it's sent.
//
// +kubebuilder:validation:XValidation:rule="self.billingAccountRef == oldSelf.billingAccountRef",message="billingAccountRef is immutable"
type InvoiceDraftSpec struct {
	// BillingAccountRef is the billing account the invoice is for, in the
	// same namespace.
	//
	// +kubebuilder:validation:Required
	BillingAccountRef BillingAccountRef `json:"billingAccountRef"`

	// Date is the invoice's date, at midnight UTC: the account's invoice
	// date for its upcoming invoice, or the day a separate invoice is made,
	// which is filled in when it's left out. Only billing changes it, for
	// an upcoming invoice it's still building, when the account's invoice
	// day moves.
	//
	// +kubebuilder:validation:Required
	Date metav1.Time `json:"date"`

	// Send is when the draft is sent: OnDate, the default, on spec.date,
	// for the upcoming invoice billing builds; Manual, not until staff
	// change it to Now, for a separate invoice they're preparing; or Now, as
	// soon as it passes its checks. Once it's Now staff can't change it
	// back. Billing does, when what one with services bills changed as it
	// was being sent.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=OnDate
	Send InvoiceDraftSend `json:"send,omitempty"`

	// SendGeneration is the metadata.generation of the draft staff looked at
	// when they sent it, for a separate invoice with services. Billing keeps
	// those lines up to date, so sending it is refused if the draft has
	// changed since: what's sent is what they saw.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	SendGeneration int64 `json:"sendGeneration,omitempty"`

	// Services are services to invoice now, on a separate invoice, instead
	// of on the account's next one: for a credit concern or a very large
	// order. Billing writes their lines: the periods the account's next
	// invoice would bill for the first time, or else the service's next
	// period that hasn't been billed. Once this invoice is sent, the
	// account's invoices skip those periods.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=key
	Services []InvoiceDraftService `json:"services,omitempty"`

	// DaysUntilDue is how many days the customer has to pay a separate
	// invoice, in place of the net days of the account's payment terms. Only
	// for an account on payment terms, whose invoices are sent rather than
	// charged to its payment method.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=365
	DaysUntilDue *int32 `json:"daysUntilDue,omitempty"`

	// Release sends a held draft anyway, once staff have looked at why it
	// was held. Only staff set it, with releaseGeneration, and it can't be
	// taken back.
	//
	// +kubebuilder:validation:Optional
	Release bool `json:"release,omitempty"`

	// ReleaseGeneration is the metadata.generation of the draft staff looked
	// at when they released it. Billing keeps a held draft up to date, so
	// the release is refused if the draft has changed since: what's sent is
	// what they saw.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	ReleaseGeneration int64 `json:"releaseGeneration,omitempty"`

	// Lines are the invoice's lines. Billing rebuilds the lines it writes
	// (Service, Usage and Credit) whenever it updates the draft, and never
	// changes or drops a Staff line. Staff add, change and remove Staff
	// lines. Nothing changes once the draft is frozen, or is held and has
	// been released.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=1000
	// +listType=atomic
	Lines []InvoiceLine `json:"lines,omitempty"`
}

// InvoiceDraftService is a service to invoice on a separate invoice.
type InvoiceDraftService struct {
	// Key is the service's key: its Offer line's. Only recurring and
	// one-time fees can be invoiced this way, not usage.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Key string `json:"key"`
}

// InvoiceLine is one line of an invoice. Amounts are decimal strings in
// the account's currency, rounded to the cent; negative for a credit.
//
// On a Staff line, staff give a quantity, and either a servicePricing from
// the price list or a description and unitAmount of their own. Billing
// fills in what they leave out from the price list when the line is added
// or changed, and always works out amount and discount, and sets sku and
// addedBy, itself.
type InvoiceLine struct {
	// Source is where the line comes from.
	//
	// +kubebuilder:validation:Required
	Source InvoiceLineSource `json:"source"`

	// Description is what the customer sees on the line.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description"`

	// ServiceKey is the key of the Offer line the line bills, or the
	// service its usage was under.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	ServiceKey string `json:"serviceKey,omitempty"`

	// Location is the Milo Location the line's service is supplied at, when
	// it's at one. The description says where that is. A line whose
	// servicePricing is taxed at the facility is taxed there. On a Staff
	// line it's one of those the servicePricing is sold at, and required
	// when it lists any.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	Location string `json:"location,omitempty"`

	// Rate is the rate of a usage line's price, when the price has one per
	// dimension value, as "<dimension>=<value>", such as "region=us-east".
	// Unset for the catch-all rate and a price with one rate.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=200
	Rate string `json:"rate,omitempty"`

	// ParentKey is set on a child service's overage line: the key of its
	// master service, such as the power reservation power overage is
	// measured against. The line follows the master's lines, and portals
	// show it under them. Its period is the master's period.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	ParentKey string `json:"parentKey,omitempty"`

	// Period is what the line bills for: a service's period, or a usage
	// period. Every billing line has one. On a Staff line it's the service
	// period, in whole UTC days, and defaults to the account's current
	// billing period.
	//
	// +kubebuilder:validation:Optional
	Period *BilledPeriod `json:"period,omitempty"`

	// Quantity is how many, or how much was used, as a decimal string.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	// +kubebuilder:validation:MaxLength=32
	Quantity string `json:"quantity,omitempty"`

	// UnitAmount is the price of one unit, when the line has one. On a
	// Staff line it defaults to the servicePricing's amount.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	// +kubebuilder:validation:MaxLength=32
	UnitAmount string `json:"unitAmount,omitempty"`

	// Unit is what the quantity counts, such as "vcpu-hour".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	Unit string `json:"unit,omitempty"`

	// Amount is the line's amount before its discount. On a Staff line it's
	// quantity × unitAmount, which billing works out.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]{1,2})?$`
	// +kubebuilder:validation:MaxLength=32
	Amount string `json:"amount"`

	// DiscountPercent, on a Staff line, is a percentage off it, more than 0
	// and up to 100, with up to two decimal places (e.g. "10"). Billing
	// works out discount from it, which must come to whole cents.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^(100(\.0{1,2})?|[1-9]?[0-9](\.[0-9]{1,2})?)$`
	DiscountPercent string `json:"discountPercent,omitempty"`

	// Discount is what comes off Amount. Unset is none. On a Staff line
	// it's worked out from discountPercent.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]{1,2})?$`
	// +kubebuilder:validation:MaxLength=32
	Discount string `json:"discount,omitempty"`

	// ServicePricing is the name of the ServicePricing the line is priced
	// from, when it is. On a Staff line, a OneTime or Recurring one from the
	// price list; without it the line is a custom item.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=253
	ServicePricing string `json:"servicePricing,omitempty"`

	// SKU is the product's SKU, for reporting. Never shown to the
	// customer.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	SKU string `json:"sku,omitempty"`

	// TaxCode is the line's tax code. On a Staff line it defaults to the
	// servicePricing's, and NontaxableTaxCode, for a line that's never
	// taxed, needs a note saying why unless the servicePricing has it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=64
	TaxCode string `json:"taxCode,omitempty"`

	// Note is for staff only, such as why a Staff line was added. It
	// stays on the draft and isn't copied to the customer's Invoice.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1000
	Note string `json:"note,omitempty"`

	// AddedBy is who added a Staff line, or last changed it. Billing sets
	// it from the request. Like the note, it stays on the draft.
	//
	// +kubebuilder:validation:Optional
	AddedBy string `json:"addedBy,omitempty"`
}

const (
	// InvoiceDraftConditionSent is set on a draft that's ready to send. It's
	// False while something has to happen first.
	InvoiceDraftConditionSent = "Sent"

	// InvoiceDraftReasonSent means the customer's Invoice was created.
	InvoiceDraftReasonSent = "Sent"

	// InvoiceDraftReasonWaitingForCredit means an earlier invoice of the
	// account's may still use the credit this one would. It's sent as soon
	// as the invoicing provider has settled that one.
	InvoiceDraftReasonWaitingForCredit = "WaitingForCredit"

	// InvoiceDraftReasonPutBack means a separate invoice wasn't sent when
	// staff asked: what its services owe had changed, or OpenMeter may still
	// invoice them. It's Manual again, for staff to look at.
	InvoiceDraftReasonPutBack = "PutBack"
)

// InvoiceDraftHold is why a draft was held for staff.
type InvoiceDraftHold struct {
	// Check is the check that failed, such as UsageChange.
	//
	// +kubebuilder:validation:Required
	Check string `json:"check"`

	// Message says what it found.
	//
	// +kubebuilder:validation:Required
	Message string `json:"message"`
}

// InvoiceDraftPreview is what the invoicing provider says a separate
// invoice comes to, with tax. Nothing is created or sent. Amounts are
// decimal strings in the account's currency.
type InvoiceDraftPreview struct {
	// ObservedGeneration is the generation of the draft that was previewed.
	// When it's older than the draft's, the draft has changed and a new
	// preview is on its way.
	//
	// +kubebuilder:validation:Required
	ObservedGeneration int64 `json:"observedGeneration"`

	// Message says why the amounts couldn't be worked out. The rest is
	// unset with it.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`

	// Tax is the invoice's tax, from the customer's address, tax IDs and
	// exemptions and each line's tax code.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	Tax string `json:"tax,omitempty"`

	// LineTaxes is the tax on each of the draft's lines, in their order.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=250
	// +kubebuilder:validation:items:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	// +listType=atomic
	LineTaxes []string `json:"lineTaxes,omitempty"`

	// TotalWithTax is the invoice's total: its lines after their
	// discounts, plus tax.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	TotalWithTax string `json:"totalWithTax,omitempty"`

	// StartingBalance is the account's balance the provider carries onto
	// the invoice: positive for what the customer already owes, negative
	// for credit.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	StartingBalance string `json:"startingBalance,omitempty"`

	// AmountDue is what the customer would be asked to pay: TotalWithTax
	// with StartingBalance applied.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^-?[0-9]+(\.[0-9]+)?$`
	AmountDue string `json:"amountDue,omitempty"`
}

// LocalInvoiceReference names an Invoice in the same namespace.
type LocalInvoiceReference struct {
	// Name of the Invoice.
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`
}

// InvoiceDraftStatus is where a draft is.
type InvoiceDraftStatus struct {
	// Phase is Draft, Frozen, Held, Sent or Skipped.
	//
	// +kubebuilder:validation:Optional
	Phase InvoiceDraftPhase `json:"phase,omitempty"`

	// PeriodStart is when the period an upcoming invoice covers starts: the
	// date of the invoice before it, a month earlier unless the account's
	// invoice day moved. The period ends on spec.date.
	//
	// +kubebuilder:validation:Optional
	PeriodStart *metav1.Time `json:"periodStart,omitempty"`

	// Total is the sum of the lines after their discounts, before tax.
	//
	// +kubebuilder:validation:Optional
	Total string `json:"total,omitempty"`

	// BuiltAt is when billing last built its lines.
	//
	// +kubebuilder:validation:Optional
	BuiltAt *metav1.Time `json:"builtAt,omitempty"`

	// UsageCompleteThrough is how far the usage on the lines was complete
	// when they were built.
	//
	// +kubebuilder:validation:Optional
	UsageCompleteThrough *metav1.Time `json:"usageCompleteThrough,omitempty"`

	// Holds says why a draft is held. A held draft with none has nothing
	// wrong with it any more, and still waits for staff to release it.
	//
	// +kubebuilder:validation:Optional
	// +listType=atomic
	Holds []InvoiceDraftHold `json:"holds,omitempty"`

	// Preview is what a separate invoice would come to with tax, while staff
	// prepare it (spec.send Manual). The invoicing provider writes it, and
	// works it out again when the draft changes.
	//
	// +kubebuilder:validation:Optional
	Preview *InvoiceDraftPreview `json:"preview,omitempty"`

	// InvoiceRef is the Invoice billing created when the draft was sent.
	//
	// +kubebuilder:validation:Optional
	InvoiceRef *LocalInvoiceReference `json:"invoiceRef,omitempty"`

	// Conditions are the latest observations of the draft's state.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation billing last built.
	//
	// +kubebuilder:validation:Optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// InvoiceDraft is an invoice before it's sent, which only staff can see:
// the account's upcoming invoice, which billing keeps up to date until its
// date, or a separate invoice staff are preparing. When it's sent, billing
// creates the customer's Invoice from it.
//
// The account's upcoming invoice is named <billing-account>-<YYYY-MM-DD>,
// after its date, so a run that's repeated finds the draft it made.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Account",type=string,JSONPath=`.spec.billingAccountRef.name`
// +kubebuilder:printcolumn:name="Date",type=date,JSONPath=`.spec.date`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Total",type=string,JSONPath=`.status.total`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:selectablefield:JSONPath=`.status.phase`
// +kubebuilder:metadata:annotations="discovery.miloapis.com/parent-contexts=Organization"
// +genclient
type InvoiceDraft struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InvoiceDraftSpec   `json:"spec,omitempty"`
	Status InvoiceDraftStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// InvoiceDraftList contains a list of InvoiceDraft.
type InvoiceDraftList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InvoiceDraft `json:"items"`
}

func init() {
	SchemeBuilder.Register(&InvoiceDraft{}, &InvoiceDraftList{})
}
