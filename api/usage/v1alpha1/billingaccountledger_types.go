// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// LedgerEntryType is what a ledger entry records.
type LedgerEntryType string

const (
	// LedgerEntryInvoice is an invoice being issued. It adds the invoice's
	// total to what the account owes.
	LedgerEntryInvoice LedgerEntryType = "Invoice"

	// LedgerEntryPayment is a payment that was collected.
	LedgerEntryPayment LedgerEntryType = "Payment"

	// LedgerEntryCredit is credit applied to an invoice.
	LedgerEntryCredit LedgerEntryType = "Credit"

	// LedgerEntryVoid is an invoice being voided: what was still open on it
	// is no longer owed.
	LedgerEntryVoid LedgerEntryType = "Void"

	// LedgerEntryWriteOff is an invoice being written off as uncollectible:
	// what was still open on it won't be collected.
	LedgerEntryWriteOff LedgerEntryType = "WriteOff"
)

// +genclient
// +genclient:onlyVerbs=get,list
// +kubebuilder:object:root=true
// +k8s:openapi-gen=true

// BillingAccountLedger lists what changed a BillingAccount's balance, in
// date order, with the balance after each change: invoices issued, payments
// collected, credit applied, and invoices voided or written off.
//
// A BillingAccountLedger is a read-only, non-persisted virtual resource
// served live by the usage aggregated API server
// (usage.billing.miloapis.com/v1alpha1). It is read via GET or LIST in the
// billing account's namespace, using the billing account name as the
// resource name.
//
// It's worked out from the account's Invoices and nothing else, so it can't
// say something they don't. Events that move no money, such as a failed
// payment or a reminder, aren't entries.
type BillingAccountLedger struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Status BillingAccountLedgerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:openapi-gen=true

// BillingAccountLedgerList contains a list of BillingAccountLedger.
type BillingAccountLedgerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BillingAccountLedger `json:"items"`
}

// BillingAccountLedgerStatus carries an account's ledger. Amounts are
// decimal strings in Currency, all written with the same number of decimal
// places: as many as the most precise amount on the account's invoices
// (two for USD, three for KWD, none for JPY). Nothing is rounded, so the
// entries' amounts add up to the balances exactly as written.
type BillingAccountLedgerStatus struct {
	// RetrievedAt is when the ledger was worked out.
	//
	// +required
	RetrievedAt metav1.Time `json:"retrievedAt"`

	// Currency is the ISO 4217 currency code for all amounts. Empty for an
	// account with no invoices.
	//
	// +optional
	Currency string `json:"currency,omitempty"`

	// OpeningBalance is what the account owed before the first entry in
	// Entries: zero unless Truncated, when it's the sum of the entries left
	// out.
	//
	// +required
	OpeningBalance string `json:"openingBalance"`

	// Balance is what the account owes now: OpeningBalance plus every
	// entry's amount.
	//
	// +required
	Balance string `json:"balance"`

	// Totals add up the entries in Entries by kind.
	//
	// +required
	Totals LedgerTotals `json:"totals"`

	// Entries are the changes to the balance, oldest first.
	//
	// +optional
	// +listType=atomic
	Entries []LedgerEntry `json:"entries,omitempty"`

	// Truncated is true when the account has more entries than a ledger
	// returns. Entries then holds the newest, and OpeningBalance carries
	// the rest.
	//
	// +optional
	Truncated bool `json:"truncated,omitempty"`

	// BalanceMismatch is how far Balance is from the sum of amountDue over
	// the account's Open and PastDue invoices, as a signed decimal string:
	// Balance less that sum. Unset when they agree, which they should. A
	// value here means an invoice's amounts don't add up to its amountDue,
	// such as a refund or a credit note the ledger doesn't know about.
	//
	// +optional
	BalanceMismatch string `json:"balanceMismatch,omitempty"`
}

// LedgerTotals add up a ledger's entries by kind. Each is positive.
type LedgerTotals struct {
	// Invoiced is the sum of the Invoice entries.
	//
	// +required
	Invoiced string `json:"invoiced"`

	// Paid is the sum of the Payment entries.
	//
	// +required
	Paid string `json:"paid"`

	// Credited is the sum of the Credit entries.
	//
	// +required
	Credited string `json:"credited"`

	// Voided is the sum of the Void and WriteOff entries.
	//
	// +required
	Voided string `json:"voided"`
}

// LedgerEntry is one change to what a billing account owes.
type LedgerEntry struct {
	// Time is when it happened.
	//
	// +required
	Time metav1.Time `json:"time"`

	// Type is Invoice, Payment, Credit, Void or WriteOff.
	//
	// +required
	Type LedgerEntryType `json:"type"`

	// Amount is the change, as a signed decimal string: positive adds to
	// what the account owes, negative takes from it.
	//
	// +required
	Amount string `json:"amount"`

	// Balance is what the account owed after this entry.
	//
	// +required
	Balance string `json:"balance"`

	// InvoiceRef names the invoice the entry belongs to.
	//
	// +required
	InvoiceRef LedgerInvoiceRef `json:"invoiceRef"`

	// Payment says how a Payment entry was paid.
	//
	// +optional
	Payment *LedgerPayment `json:"payment,omitempty"`
}

// LedgerInvoiceRef names an Invoice in the ledger's namespace.
type LedgerInvoiceRef struct {
	// Name is the Invoice's name.
	//
	// +required
	Name string `json:"name"`

	// Number is the invoice's number as the customer sees it. Empty when
	// the invoice has none.
	//
	// +optional
	Number string `json:"number,omitempty"`
}

// LedgerPayment is the payment behind a Payment entry, from the Invoice's
// status.payments.
type LedgerPayment struct {
	// ID is the provider's identifier for the payment. Empty for a payment
	// worked out from an invoice that doesn't list its payments.
	//
	// +optional
	ID string `json:"id,omitempty"`

	// MethodType is how it was paid: Card, BankAccount, BankTransfer,
	// OutOfBand or Other. Empty when the provider doesn't know.
	//
	// +optional
	MethodType string `json:"methodType,omitempty"`

	// Brand is a card's network (e.g. "visa").
	//
	// +optional
	Brand string `json:"brand,omitempty"`

	// Last4 is the last four digits of the card or bank account.
	//
	// +optional
	Last4 string `json:"last4,omitempty"`

	// BankName is the bank a bank account is with.
	//
	// +optional
	BankName string `json:"bankName,omitempty"`
}
