// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestBillingCyclesDefaultToCalendarMonths(t *testing.T) {
	now := time.Date(2026, time.October, 21, 9, 30, 0, 0, time.UTC)
	current, previous := BillingCycles(nil, now)

	if !current.Start.Equal(date(2026, time.October, 1)) || !current.PeriodEnd.Equal(date(2026, time.November, 1)) {
		t.Errorf("current = %v - %v", current.Start, current.PeriodEnd)
	}
	if !current.End.Equal(now) {
		t.Errorf("current cycle should end now, got %v", current.End)
	}
	if !previous.Start.Equal(date(2026, time.September, 1)) || !previous.End.Equal(date(2026, time.October, 1)) {
		t.Errorf("previous = %v - %v", previous.Start, previous.End)
	}
}

func TestBillingCyclesFollowInvoiceDay(t *testing.T) {
	terms := &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 15}

	current, _ := BillingCycles(terms, date(2026, time.October, 10))
	if !current.Start.Equal(date(2026, time.September, 15)) || !current.PeriodEnd.Equal(date(2026, time.October, 15)) {
		t.Errorf("before the invoice day: %v - %v", current.Start, current.PeriodEnd)
	}

	current, _ = BillingCycles(terms, date(2026, time.October, 20))
	if !current.Start.Equal(date(2026, time.October, 15)) {
		t.Errorf("after the invoice day: %v", current.Start)
	}
}

func TestBillingCyclesQuarterly(t *testing.T) {
	terms := &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Quarterly", InvoiceDayOfMonth: 1}
	current, previous := BillingCycles(terms, date(2026, time.October, 21))
	if !current.Start.Equal(date(2026, time.October, 1)) || !current.PeriodEnd.Equal(date(2027, time.January, 1)) {
		t.Errorf("current = %v - %v", current.Start, current.PeriodEnd)
	}
	if !previous.Start.Equal(date(2026, time.July, 1)) {
		t.Errorf("previous starts %v", previous.Start)
	}
}

func TestCycleTermsFollowAStartedContract(t *testing.T) {
	account := &billingv1alpha1.BillingAccount{
		Spec: billingv1alpha1.BillingAccountSpec{
			PaymentTerms: &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 1, NetDays: 30},
		},
		Status: billingv1alpha1.BillingAccountStatus{
			Contract: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(date(2026, time.March, 31)),
				BillingDayOfMonth: 31,
			},
		},
	}

	// Before the contract starts, the payment terms decide.
	if got := CycleTerms(account, date(2026, time.March, 30)); got.InvoiceDayOfMonth != 1 {
		t.Errorf("before the start, day = %d, want 1", got.InvoiceDayOfMonth)
	}

	// Once it has, the contract's day does, clamped in shorter months.
	terms := CycleTerms(account, date(2026, time.April, 10))
	if terms.InvoiceDayOfMonth != 31 || terms.NetDays != 30 {
		t.Errorf("terms = %+v, want the contract's day and the account's net days", terms)
	}
	if account.Spec.PaymentTerms.InvoiceDayOfMonth != 1 {
		t.Error("CycleTerms changed the account's own terms")
	}
	current, previous := BillingCycles(terms, date(2026, time.April, 10))
	if !current.Start.Equal(date(2026, time.March, 31)) || !current.PeriodEnd.Equal(date(2026, time.April, 30)) {
		t.Errorf("current = %v - %v, want 31 Mar - 30 Apr", current.Start, current.PeriodEnd)
	}
	if !previous.Start.Equal(date(2026, time.February, 28)) {
		t.Errorf("previous starts %v, want 28 Feb", previous.Start)
	}

	// A contract account without payment terms still bills monthly on its day.
	account.Spec.PaymentTerms = nil
	if got := CycleTerms(account, date(2026, time.April, 10)); got.InvoiceFrequency != "Monthly" || got.InvoiceDayOfMonth != 31 {
		t.Errorf("without payment terms = %+v", got)
	}
	if got := CycleTerms(nil, date(2026, time.April, 10)); got != nil {
		t.Errorf("no account = %+v, want nil", got)
	}
}

func TestCycleTermsAfterAContractStops(t *testing.T) {
	stopsAt := metav1.NewTime(date(2029, time.April, 18))
	account := &billingv1alpha1.BillingAccount{
		Spec: billingv1alpha1.BillingAccountSpec{
			PaymentTerms: &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 1, NetDays: 30},
		},
		Status: billingv1alpha1.BillingAccountStatus{
			Contract: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(date(2026, time.April, 18)),
				BillingDayOfMonth: 18,
				Term: &billingv1alpha1.BillingAccountContractTerm{
					Months: 36, AtEnd: billingv1alpha1.ContractTermAtEndStop, Phase: billingv1alpha1.ContractTermPhaseInTerm,
					EndsAt: stopsAt, StopsAt: &stopsAt,
				},
			},
		},
	}
	if got := CycleTerms(account, date(2029, time.April, 17)); got.InvoiceDayOfMonth != 18 {
		t.Errorf("before the stop, day = %d, want the contract's 18", got.InvoiceDayOfMonth)
	}
	// From the stop the invoice day decides again, even before status
	// catches up with it.
	if got := CycleTerms(account, date(2029, time.April, 18)); got.InvoiceDayOfMonth != 1 {
		t.Errorf("at the stop, day = %d, want the invoice day", got.InvoiceDayOfMonth)
	}
	account.Status.Contract.Term.Phase = billingv1alpha1.ContractTermPhaseStopped
	account.Status.Contract.Term.StopsAt = nil
	if got := CycleTerms(account, date(2029, time.May, 2)); got.InvoiceDayOfMonth != 1 {
		t.Errorf("stopped, day = %d, want the invoice day", got.InvoiceDayOfMonth)
	}
}

func TestRangeLabel(t *testing.T) {
	if got := RangeLabel(date(2026, time.September, 30), date(2026, time.October, 30)); got != "30 Sep - 30 Oct 2026" {
		t.Errorf("got %q", got)
	}
	if got := RangeLabel(date(2026, time.December, 15), date(2027, time.January, 15)); got != "15 Dec 2026 - 15 Jan 2027" {
		t.Errorf("got %q", got)
	}
}

// Once billing builds its invoices, an account's cycles run from its last
// invoice to its next, whatever its payment terms or contract say.
func TestAccountCyclesFollowTheInvoiceSchedule(t *testing.T) {
	account := &billingv1alpha1.BillingAccount{
		Spec: billingv1alpha1.BillingAccountSpec{PaymentTerms: &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 1}},
		Status: billingv1alpha1.BillingAccountStatus{InvoiceSchedule: &billingv1alpha1.InvoiceSchedule{
			// Moved from the 1st to the 15th after the 1 January invoice.
			Day: 15, PeriodStart: metav1.NewTime(date(2027, time.January, 1)), NextInvoiceDate: metav1.NewTime(date(2027, time.January, 15)),
		}},
	}
	for _, tt := range []struct {
		now                      time.Time
		previous, start, periods time.Time
	}{
		{date(2027, time.January, 10), date(2026, time.December, 1), date(2027, time.January, 1), date(2027, time.January, 15)},
		// The invoice waits for its usage, and the next cycle has started.
		{date(2027, time.January, 15), date(2027, time.January, 1), date(2027, time.January, 15), date(2027, time.February, 15)},
	} {
		current, previous := AccountCycles(account, tt.now)
		if !current.Start.Equal(tt.start) || !current.PeriodEnd.Equal(tt.periods) || current.End.After(tt.now) {
			t.Errorf("%s: current = %s to %s (read to %s), want %s to %s", tt.now, current.Start, current.PeriodEnd, current.End, tt.start, tt.periods)
		}
		if !previous.Start.Equal(tt.previous) || !previous.PeriodEnd.Equal(tt.start) {
			t.Errorf("%s: previous = %s to %s, want %s to %s", tt.now, previous.Start, previous.PeriodEnd, tt.previous, tt.start)
		}
	}
	s := SummarizeAccount(account, nil, date(2027, time.January, 10))
	if s.PaymentTerms.InvoiceDayOfMonth != 15 || s.PaymentTerms.NextInvoice != "2027-01-15" {
		t.Errorf("terms = %+v, want the 15th, next on 15 January", s.PaymentTerms)
	}
}
