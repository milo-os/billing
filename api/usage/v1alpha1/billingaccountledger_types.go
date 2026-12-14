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

	// LedgerEntryCredit is prepaid credit applied to an invoice.
	LedgerEntryCredit LedgerEntryType = "Credit"

	// LedgerEntryVoid is an invoice being voided: what was still open on it
	// is no longer owed.
	LedgerEntryVoid LedgerEntryType = "Void"

	// LedgerEntryWriteOff is an invoice being written off as uncollectible:
	// what was still open on it won't be collected.
	LedgerEntryWriteOff LedgerEntryType = "WriteOff"

	// LedgerEntryCreditNote is a credit note: it takes its amount off what
	// its invoice charged.
	LedgerEntryCreditNote LedgerEntryType = "CreditNote"

	// LedgerEntryCreditNoteVoid is a credit note being voided: what it took
	// off is owed again.
	LedgerEntryCreditNoteVoid LedgerEntryType = "CreditNoteVoid"

	// LedgerEntryRefund is money returned to the customer. It adds to what
	// the account owes, since the payment it comes from no longer counts.
	LedgerEntryRefund LedgerEntryType = "Refund"

	// LedgerEntryRefundCredit follows a refund made without a credit note.
	// The provider still has the invoice as paid in full, so the ledger
	// takes the refund off what the invoice charged, as a credit note
	// would have.
	LedgerEntryRefundCredit LedgerEntryType = "RefundCredit"

	// LedgerEntryDispute is a chargeback opening: the customer's bank took
	// the disputed amount back from a payment.
	LedgerEntryDispute LedgerEntryType = "Dispute"

	// LedgerEntryDisputeWon is a chargeback decided for us: the disputed
	// amount was returned.
	LedgerEntryDisputeWon LedgerEntryType = "DisputeWon"

	// LedgerEntryDisputeLost is a chargeback decided for the customer: the
	// disputed amount is written off.
	LedgerEntryDisputeLost LedgerEntryType = "DisputeLost"

	// LedgerEntryBalanceAdjustment is a change staff made to the customer's
	// balance with the provider, not tied to an invoice: a goodwill credit,
	// or a debit to collect on the next invoice.
	LedgerEntryBalanceAdjustment LedgerEntryType = "BalanceAdjustment"

	// LedgerEntryOverpayment is money the customer paid beyond what an
	// invoice asked for, kept as credit on their balance.
	LedgerEntryOverpayment LedgerEntryType = "Overpayment"
)

// +genclient
// +genclient:onlyVerbs=get,list
// +kubebuilder:object:root=true
// +k8s:openapi-gen=true

// BillingAccountLedger lists what changed a BillingAccount's balance, in
// date order, with the balance after each change: invoices issued, payments
// collected, credit applied, credit notes, refunds, chargebacks, changes to
// the customer's balance, and invoices voided or written off.
//
// A BillingAccountLedger is a read-only, non-persisted virtual resource
// served live by the usage aggregated API server
// (usage.billing.miloapis.com/v1alpha1). It is read via GET or LIST in the
// billing account's namespace, using the billing account name as the
// resource name.
//
// It's worked out from the account's Invoices and the changes the provider
// made to the customer's balance, so it can't say something they don't.
// Events that move no money, such as a failed payment or a reminder, aren't
// entries.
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
// places: as many as the most precise amount the ledger is worked out from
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
	// entry's amount. Negative when the account is in credit.
	//
	// +required
	Balance string `json:"balance"`

	// CustomerBalance is the balance the provider holds for the customer
	// outside any invoice, which it carries onto their next invoice:
	// positive for what they owe, negative for credit. Unset when the
	// provider didn't report it.
	//
	// +optional
	CustomerBalance string `json:"customerBalance,omitempty"`

	// Totals add up the entries in Entries by kind.
	//
	// +required
	Totals LedgerTotals `json:"totals"`

	// Aging splits what's owed on the account's Open and PastDue invoices
	// by how long it's been overdue.
	//
	// +required
	Aging LedgerAging `json:"aging"`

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

	// BalanceMismatch is how far Balance is from what the account should
	// owe, as a signed decimal string: Balance less the sum of amountDue
	// over the account's Open and PastDue invoices, the customer balance,
	// and the amounts under open chargebacks. Unset when they agree, which
	// they should. A value here means the provider reported something the
	// ledger can't account for.
	//
	// +optional
	BalanceMismatch string `json:"balanceMismatch,omitempty"`
}

// LedgerTotals add up a ledger's entries by kind. Each is positive except
// Adjusted.
type LedgerTotals struct {
	// Invoiced is the sum of the Invoice entries.
	//
	// +required
	Invoiced string `json:"invoiced"`

	// Paid is the sum of the Payment and Overpayment entries: all the
	// money collected.
	//
	// +required
	Paid string `json:"paid"`

	// Credited is the sum of the Credit entries.
	//
	// +required
	Credited string `json:"credited"`

	// CreditNotes is what credit notes took off invoices: the CreditNote
	// and RefundCredit entries, less the CreditNoteVoid entries.
	//
	// +required
	CreditNotes string `json:"creditNotes"`

	// Refunded is the sum of the Refund entries.
	//
	// +required
	Refunded string `json:"refunded"`

	// Disputed is what chargebacks took back and didn't return: the
	// Dispute entries less the DisputeWon entries. A lost chargeback stays
	// in it, and is also in Voided.
	//
	// +required
	Disputed string `json:"disputed"`

	// Voided is the sum of the Void, WriteOff and DisputeLost entries.
	//
	// +required
	Voided string `json:"voided"`

	// Adjusted is the sum of the BalanceAdjustment entries, signed:
	// positive when staff added more than they credited.
	//
	// +required
	Adjusted string `json:"adjusted"`
}

// LedgerAging splits what's owed on open invoices by how many whole days
// past their due date they are, as of RetrievedAt: an invoice due a few
// hours ago is in Overdue1To30, and one due exactly 30 days and some hours
// ago is too. Each is a decimal string. An invoice with no due date counts
// as Current.
type LedgerAging struct {
	// Current is owed on invoices that aren't due yet.
	//
	// +required
	Current string `json:"current"`

	// Overdue1To30 is owed on invoices 1 to 30 days overdue.
	//
	// +required
	Overdue1To30 string `json:"overdue1To30"`

	// Overdue31To60 is owed on invoices 31 to 60 days overdue.
	//
	// +required
	Overdue31To60 string `json:"overdue31To60"`

	// Overdue61To90 is owed on invoices 61 to 90 days overdue.
	//
	// +required
	Overdue61To90 string `json:"overdue61To90"`

	// OverdueOver90 is owed on invoices more than 90 days overdue.
	//
	// +required
	OverdueOver90 string `json:"overdueOver90"`
}

// LedgerEntry is one change to what a billing account owes.
type LedgerEntry struct {
	// Time is when it happened.
	//
	// +required
	Time metav1.Time `json:"time"`

	// Type is what it records: see LedgerEntryType.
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

	// InvoiceRef names the invoice the entry belongs to. Unset for a
	// change to the customer's balance that isn't tied to one.
	//
	// +optional
	InvoiceRef *LedgerInvoiceRef `json:"invoiceRef,omitempty"`

	// DueDate is when an Invoice entry's invoice is due.
	//
	// +optional
	DueDate *metav1.Time `json:"dueDate,omitempty"`

	// Payment says how a Payment entry was paid.
	//
	// +optional
	Payment *LedgerPayment `json:"payment,omitempty"`

	// Source names the credit note, refund, chargeback or balance change
	// behind the entry.
	//
	// +optional
	Source *LedgerSource `json:"source,omitempty"`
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

	// Reference is what the payer quoted with the payment, such as a bank
	// transfer's remittance reference.
	//
	// +optional
	Reference string `json:"reference,omitempty"`
}

// LedgerSource is the provider's record behind an entry that isn't an
// invoice or a payment.
type LedgerSource struct {
	// ID is the provider's identifier for it: the credit note, refund,
	// dispute or balance change.
	//
	// +optional
	ID string `json:"id,omitempty"`

	// Number is a credit note's number as the customer sees it.
	//
	// +optional
	Number string `json:"number,omitempty"`

	// Reason is why it happened, such as a credit note's or refund's
	// reason, or a chargeback's reason as the provider gives it.
	//
	// +optional
	Reason string `json:"reason,omitempty"`

	// Description is a credit note's memo, which the customer already sees
	// on the credit note. A balance change's own note is staff-only in the
	// provider, so the ledger never carries it.
	//
	// +optional
	Description string `json:"description,omitempty"`

	// PaymentID is the payment a refund or chargeback is against.
	//
	// +optional
	PaymentID string `json:"paymentId,omitempty"`
}
