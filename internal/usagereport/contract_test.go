// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func day(y int, m time.Month, d int) metav1.Time {
	return metav1.NewTime(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

func term(months int32, atEnd billingv1alpha1.ContractTermAtEnd, phase billingv1alpha1.ContractTermPhase, start, end metav1.Time) *billingv1alpha1.BillingAccountContractTerm {
	due := metav1.NewTime(end.AddDate(0, 0, -90))
	return &billingv1alpha1.BillingAccountContractTerm{
		Months: months, AtEnd: atEnd, Phase: phase, CurrentTermStartsAt: start, EndsAt: end, RenewalDueAt: &due,
	}
}

func TestSummarizeContract(t *testing.T) {
	if SummarizeContract(accountWithPrices(), accountNow) != nil {
		t.Error("an account without a contract has no summary")
	}

	a := contractAccount()
	now := time.Date(2026, time.November, 20, 0, 0, 0, 0, time.UTC)
	c := SummarizeContract(a, now)
	if c.StartsAt != "2026-11-12" || !c.Started || c.Stopped || c.BillingDayOfMonth != 12 || !c.UsageBilled || c.Term != nil {
		t.Errorf("contract = %+v", c)
	}
	if c.Summary != "Contract since 12 November 2026, with 2 fixed fees, plus usage at the account's rates." {
		t.Errorf("summary = %q", c.Summary)
	}
	if c.Billing != "Bills on the 12th of each month, the day it starts." {
		t.Errorf("billing = %q", c.Billing)
	}
	// Fees keep billing's order, with the discount from the matching price.
	if len(c.Fees) != 2 || c.Fees[0].Price != "$4,000 / month" || c.Fees[0].DiscountPercent != 10 || c.Fees[0].InContract || c.Fees[1].Name != "Setup" {
		t.Errorf("fees = %+v", c.Fees)
	}
	data, _ := json.Marshal(c)
	if strings.Contains(string(data), "SKU") {
		t.Errorf("the contract summary leaks a SKU: %s", data)
	}

	// Before it starts, and billed on the account's invoice day.
	a.Status.Contract.BillingDay = billingv1alpha1.ContractBillingDayInvoiceDay
	a.Status.Contract.BillingDayOfMonth = 1
	c = SummarizeContract(a, time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
	if c.Started || !strings.HasPrefix(c.Summary, "Contract starting 12 November 2026") || !strings.Contains(c.Billing, "invoice day, the 1st") {
		t.Errorf("before the start: %+v", c)
	}

	// Billed on a day of its own.
	a.Status.Contract.BillingDay = billingv1alpha1.ContractBillingDayDayOfMonth
	a.Status.Contract.BillingDayOfMonth = 15
	c = SummarizeContract(a, time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
	if want := "Bills on the 15th of each month. The first period runs from the start to the next 15th, and its recurring fees are charged in part."; c.Billing != want {
		t.Errorf("billed on the 15th: billing = %q, want %q", c.Billing, want)
	}
}

func TestSummarizeContractTerm(t *testing.T) {
	start, end := day(2026, time.April, 18), day(2029, time.April, 18)
	early := time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC)
	late := time.Date(2029, time.March, 1, 0, 0, 0, 0, time.UTC)

	summarize := func(tm *billingv1alpha1.BillingAccountContractTerm, now time.Time) *ContractSummary {
		a := contractAccount()
		a.Status.Contract.StartsAt = start
		a.Status.Contract.Term = tm
		return SummarizeContract(a, now)
	}

	for atEnd, want := range map[billingv1alpha1.ContractTermAtEnd]string{
		billingv1alpha1.ContractTermAtEndMonthToMonth: "36-month term, until 18 April 2029. Then it carries on month to month at the same prices.",
		billingv1alpha1.ContractTermAtEndStop:         "36-month term, until 18 April 2029. The contract ends then.",
	} {
		c := summarize(term(36, atEnd, billingv1alpha1.ContractTermPhaseInTerm, start, end), early)
		if c.Term.Summary != want || c.Term.RenewalDue || c.Term.Notice != "" || c.Term.EndsAt != "2029-04-18" || c.Term.RenewalDueAt != "2029-01-18" {
			t.Errorf("%s: term = %+v", atEnd, c.Term)
		}
		if !strings.HasSuffix(c.Summary, want) {
			t.Errorf("%s: the contract's summary should end with its term: %q", atEnd, c.Summary)
		}
	}

	// From 90 days before the end, the decision is due.
	renew := term(36, billingv1alpha1.ContractTermAtEndRenew, billingv1alpha1.ContractTermPhaseInTerm, start, end)
	renew.RenewMonths = 12
	c := summarize(renew, late)
	if c.Term.Summary != "36-month term, until 18 April 2029. Then it renews for 12 months at a time, at the same prices." ||
		!c.Term.RenewalDue || !strings.Contains(c.Term.Notice, "account manager") {
		t.Errorf("renewing term = %+v", c.Term)
	}

	// After a renewal, the current term is the renewal's length.
	renewed := term(36, billingv1alpha1.ContractTermAtEndRenew, billingv1alpha1.ContractTermPhaseInTerm, end, day(2030, time.April, 18))
	renewed.RenewMonths, renewed.Renewals = 12, 1
	c = summarize(renewed, time.Date(2029, time.June, 1, 0, 0, 0, 0, time.UTC))
	if want := "12-month term, until 18 April 2030, after renewing 1 time. Then it renews for 12 months at a time, at the same prices."; c.Term.Summary != want {
		t.Errorf("renewed term = %q", c.Term.Summary)
	}

	// Month to month, set to stop.
	monthly := term(36, billingv1alpha1.ContractTermAtEndStop, billingv1alpha1.ContractTermPhaseMonthToMonth, start, end)
	stop := day(2029, time.July, 18)
	monthly.StopsAt = &stop
	c = summarize(monthly, time.Date(2029, time.May, 1, 0, 0, 0, 0, time.UTC))
	if want := "The 36-month term ended on 18 April 2029. The contract carries on month to month at the same prices. It ends on 18 July 2029."; c.Term.Summary != want || c.Stopped {
		t.Errorf("month to month = %q (stopped %v)", c.Term.Summary, c.Stopped)
	}

	// Stopped: no fees, and the account is billed like any other.
	stopped := term(36, billingv1alpha1.ContractTermAtEndStop, billingv1alpha1.ContractTermPhaseStopped, start, end)
	stopped.RenewalDueAt = nil
	a := contractAccount()
	a.Status.Contract.Fees = nil
	a.Status.Contract.Term = stopped
	c = SummarizeContract(a, time.Date(2029, time.May, 1, 0, 0, 0, 0, time.UTC))
	if !c.Stopped || c.Billing != "" || c.Term.Summary != "The contract ended on 18 April 2029." ||
		c.Summary != "The contract ended on 18 April 2029. The account is billed at its plan's prices since." {
		t.Errorf("stopped = %+v, term = %+v", c, c.Term)
	}
}

func TestSummarizeAccountWithAContract(t *testing.T) {
	a := contractAccount()
	a.Status.Contract.Term = term(36, billingv1alpha1.ContractTermAtEndRenew, billingv1alpha1.ContractTermPhaseInTerm, day(2026, time.November, 12), day(2029, time.November, 12))
	a.Status.Discounts = []billingv1alpha1.BillingAccountDiscount{{Name: "server-v1", DisplayName: "Dedicated server", Percentage: 10}, {Name: "requests", Percentage: 0}}
	a.Status.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{
		Name: "terms", Type: billingv1alpha1.BillingArrangementTypeInvoice, EndsWithContract: true,
	}
	a.Status.Conditions = []metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionTrue, Message: "Billing account is active."},
		// False here means nothing is due: not an issue.
		{Type: billingv1alpha1.BillingAccountConditionContractRenewalDue, Status: metav1.ConditionFalse, Reason: "InTerm", Message: "The term ends on 2029-11-12."},
	}

	s := SummarizeAccount(a, nil, time.Date(2026, time.November, 20, 0, 0, 0, 0, time.UTC))
	if s.Contract == nil || s.Contract.Term == nil || len(s.Contract.Fees) != 2 {
		t.Fatalf("contract = %+v", s.Contract)
	}
	if s.Discounts == nil || len(s.Discounts.Items) != 1 || s.Discounts.Items[0].Percent != 10 {
		t.Errorf("discounts = %+v", s.Discounts)
	}
	if !s.Arrangement.EndsWithContract {
		t.Errorf("arrangement = %+v", s.Arrangement)
	}
	if len(s.Issues) != 0 {
		t.Errorf("issues = %v, want none", s.Issues)
	}
	// A started contract bills on its own day.
	if s.CurrentCycle.Label != "12 Nov - 12 Dec 2026" {
		t.Errorf("cycle = %+v", s.CurrentCycle)
	}
}
