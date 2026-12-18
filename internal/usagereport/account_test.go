// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"strconv"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

var accountNow = time.Date(2026, time.October, 21, 12, 0, 0, 0, time.UTC)

func card(name string, month, year int32, phase billingv1alpha1.PaymentMethodPhase) billingv1alpha1.PaymentMethod {
	pm := billingv1alpha1.PaymentMethod{}
	pm.Name = name
	pm.Spec.DisplayName = "Company card"
	pm.Status.Phase = phase
	pm.Status.Details = &billingv1alpha1.PaymentMethodDetails{
		Type: billingv1alpha1.PaymentMethodInstrumentTypeCard,
		Card: &billingv1alpha1.PaymentMethodCardDetails{
			Brand: "visa", Last4: "4242", ExpiryMonth: month, ExpiryYear: year,
			IssuerIdentificationNumber: "424242", Country: "US",
		},
	}
	return pm
}

func TestSummarizePaymentMethod(t *testing.T) {
	s := SummarizePaymentMethod(card("pm-1", 10, 2026, billingv1alpha1.PaymentMethodPhaseActive), "pm-1", accountNow)
	if !s.Default || s.Card.Expiry != "10/2026" || s.Card.Expired || s.Card.Brand != "visa" {
		t.Errorf("summary = %+v %+v", s, s.Card)
	}
	// Good through the last day of its expiry month.
	if s := SummarizePaymentMethod(card("pm-2", 9, 2026, billingv1alpha1.PaymentMethodPhaseActive), "pm-1", accountNow); !s.Card.Expired || s.Default {
		t.Errorf("a card that expired in September should be expired and not default: %+v %+v", s, s.Card)
	}

	failed := card("pm-3", 1, 2030, billingv1alpha1.PaymentMethodPhaseFailed)
	failed.Status.FailureReason = "card_declined"
	failed.Status.FailureMessage = "Your card was declined."
	if s := SummarizePaymentMethod(failed, "", accountNow); s.Problem != "Your card was declined." {
		t.Errorf("problem = %q", s.Problem)
	}
}

func invoice(name, provider string, start time.Time, phase billingv1alpha1.InvoicePhase, due *time.Time) billingv1alpha1.Invoice {
	inv := billingv1alpha1.Invoice{}
	inv.Name = name
	if provider != "" {
		inv.Annotations = map[string]string{openMeterInvoiceAnnotation: provider}
	}
	inv.Spec.Period.Start = metav1.NewTime(start)
	inv.Spec.Period.End = metav1.NewTime(start.AddDate(0, 1, 0))
	inv.Status.Phase = phase
	inv.Status.CurrencyCode = "USD"
	inv.Status.Total = "12.50"
	inv.Status.AmountDue = "12.50"
	inv.Status.AmountPaid = "0"
	inv.Status.DocumentURI = "https://invoice.stripe.com/i/acct_1/test_" + name
	if due != nil {
		d := metav1.NewTime(*due)
		inv.Status.DueDate = &d
	}
	return inv
}

func TestSummarizeInvoices(t *testing.T) {
	month := func(m time.Month) time.Time { return time.Date(2026, m, 1, 0, 0, 0, 0, time.UTC) }
	pastDue := time.Date(2026, time.October, 15, 0, 0, 0, 0, time.UTC)
	invoices := []billingv1alpha1.Invoice{
		invoice("acme-2026-08", "", month(time.August), billingv1alpha1.InvoicePhasePastDue, nil), // before OpenMeter
		invoice("acme-2026-09", "inv_9", month(time.September), billingv1alpha1.InvoicePhaseOpen, &pastDue),
		invoice("acme-2026-10", "inv_10", month(time.October), billingv1alpha1.InvoicePhaseOpen, nil),
	}
	mismatch := invoice("acme-2026-07", "inv_7", month(time.July), billingv1alpha1.InvoicePhaseOpen, nil)
	mismatch.Status.Conditions = []metav1.Condition{{
		Type: "Ready", Status: metav1.ConditionTrue, Reason: "CurrencyMismatch",
		Message: "Invoice currency EUR does not match the billing account's USD.",
	}}
	invoices = append(invoices, mismatch)
	invoices[2].Status.Number = "1042-0003"

	got := SummarizeInvoices(invoices, "", 0, accountNow)
	if len(got) != 3 || got[0].Name != "acme-2026-10" || got[1].Name != "acme-2026-09" || got[2].Name != "acme-2026-07" {
		t.Fatalf("invoices = %+v, want the OpenMeter ones newest first", got)
	}
	if !got[1].Overdue || got[0].Overdue {
		t.Errorf("only the September invoice is past its due date: %+v", got)
	}
	if got[0].Total != "$12.50" || got[0].Number != "1042-0003" || got[0].Link != "https://invoice.stripe.com/i/acct_1/test_acme-2026-10" {
		t.Errorf("invoice = %+v", got[0])
	}
	if got[2].Problem == "" {
		t.Errorf("a currency mismatch should be reported: %+v", got[2])
	}

	if got := SummarizeInvoices(invoices, "open", 1, accountNow); len(got) != 1 || got[0].Name != "acme-2026-10" {
		t.Errorf("status and limit: %+v", got)
	}
}

func TestSummarizeAccount(t *testing.T) {
	a := &billingv1alpha1.BillingAccount{}
	a.Name = "acme-main"
	a.Annotations = map[string]string{displayNameAnnotation: "Acme"}
	a.Spec.CurrencyCode = "USD"
	a.Spec.PaymentTerms = &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 15, NetDays: 30}
	a.Status.Phase = billingv1alpha1.BillingAccountPhaseSuspended
	a.Status.Conditions = []metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionFalse, Message: "Billing account is suspended."},
		{Type: "DefaultPaymentMethodReady", Status: metav1.ConditionFalse, Message: "Default payment method failed."},
		{Type: "InvoicingReady", Status: metav1.ConditionTrue, Message: "Invoices are current."},
	}
	pm := card("pm-1", 10, 2030, billingv1alpha1.PaymentMethodPhaseFailed)

	s := SummarizeAccount(a, &pm, accountNow)
	if s.DisplayName != "Acme" || s.Phase != "Suspended" || s.Status != "Billing account is suspended." {
		t.Errorf("summary = %+v", s)
	}
	if len(s.Issues) != 2 {
		t.Errorf("issues = %v, want the two failing conditions", s.Issues)
	}
	if s.PaymentTerms.NetDays != 30 || s.CurrentCycle.Label != "15 Oct - 15 Nov 2026" {
		t.Errorf("terms = %+v, cycle = %+v", s.PaymentTerms, s.CurrentCycle)
	}
	if s.DefaultPaymentMethod == nil || !s.DefaultPaymentMethod.Default || s.DefaultPaymentMethod.Card.Last4 != "4242" {
		t.Errorf("default payment method = %+v", s.DefaultPaymentMethod)
	}
}

// The number is whatever the provider assigned, so every format must reach
// the assistant and the CLI exactly as it was.
func TestSummarizeInvoicesKeepsTheNumberAsAssigned(t *testing.T) {
	numbers := []string{"1042-0003", "DATUM-0042", "inv_00042", " 7a/B-0001 ", "000123"}
	var invoices []billingv1alpha1.Invoice
	for i, number := range numbers {
		inv := invoice("acme-"+strconv.Itoa(i), "inv_"+strconv.Itoa(i), accountNow.AddDate(0, -i, 0), billingv1alpha1.InvoicePhaseOpen, nil)
		inv.Status.Number = number
		invoices = append(invoices, inv)
	}
	got := SummarizeInvoices(invoices, "", 0, accountNow)
	if len(got) != len(numbers) {
		t.Fatalf("got %d invoices, want %d", len(got), len(numbers))
	}
	for i, number := range numbers {
		if got[i].Number != number {
			t.Errorf("invoice %d number = %q, want %q unchanged", i, got[i].Number, number)
		}
	}
}

func day(y int, m time.Month, d int) metav1.Time {
	return metav1.NewTime(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

func TestSummarizeAccountRenewalDueIsNoIssue(t *testing.T) {
	a := &billingv1alpha1.BillingAccount{}
	a.Status.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{
		Name: "terms", Type: billingv1alpha1.BillingArrangementTypeInvoice, EndsWithContract: true,
	}
	a.Status.Conditions = []metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionTrue, Message: "Billing account is active."},
		// False here means nothing is due: not an issue.
		{Type: billingv1alpha1.BillingAccountConditionContractRenewalDue, Status: metav1.ConditionFalse, Reason: "InTerm", Message: "The term ends on 2029-11-12."},
	}

	s := SummarizeAccount(a, nil, time.Date(2026, time.November, 20, 0, 0, 0, 0, time.UTC))
	if !s.Arrangement.EndsWithContract {
		t.Errorf("arrangement = %+v", s.Arrangement)
	}
	if len(s.Issues) != 0 {
		t.Errorf("issues = %v, want none", s.Issues)
	}
}
