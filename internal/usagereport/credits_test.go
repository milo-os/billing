// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func grant(name string, reason billingv1alpha1.CreditGrantReason, amount string, phase billingv1alpha1.CreditGrantPhase, created time.Time) billingv1alpha1.CreditGrant {
	g := billingv1alpha1.CreditGrant{}
	g.Name = name
	g.CreationTimestamp = metav1.NewTime(created)
	g.Spec.BillingAccountRef.Name = "acme-main"
	g.Spec.Amount, g.Spec.Currency, g.Spec.Reason = amount, "USD", reason
	g.Spec.Description = "For " + name
	g.Status.Phase = phase
	effective := metav1.NewTime(created)
	g.Status.EffectiveAt = &effective
	return g
}

func sampleBalance() *usagev1alpha1.BillingAccountBalance {
	expires := day(2027, time.January, 1)
	b := &usagev1alpha1.BillingAccountBalance{}
	b.Status = usagev1alpha1.BillingAccountBalanceStatus{
		RetrievedAt: metav1.NewTime(time.Date(2026, time.November, 10, 9, 0, 0, 0, time.UTC)),
		Currency:    "USD",
		Balance:     usagev1alpha1.AccountBalanceSummary{CreditRemaining: "130.00", AmountOwed: "75.00"},
		Forecast: usagev1alpha1.AccountBalanceForecast{
			PeriodStart: day(2026, time.November, 1), PeriodEnd: day(2026, time.December, 1),
			EstimatedSpend: "60.00", EstimatedCreditUsed: "60.00", EstimatedAmountDue: "0.00", EstimatedCreditRemaining: "70.00",
		},
		Grants: []usagev1alpha1.BillingAccountBalanceGrant{
			{Name: "welcome", Amount: "500.00", Used: "420.00", Remaining: "80.00", ExpiresAt: &expires},
			{Name: "goodwill", Amount: "50.00", Used: "0.00", Remaining: "50.00"},
		},
	}
	return b
}

func TestSummarizeBalance(t *testing.T) {
	created := time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC)
	grants := []billingv1alpha1.CreditGrant{
		grant("goodwill", billingv1alpha1.CreditGrantReasonGoodwill, "50.00", billingv1alpha1.CreditGrantPhaseActive, created),
		grant("welcome", billingv1alpha1.CreditGrantReasonPromotional, "500.00", billingv1alpha1.CreditGrantPhaseActive, created),
		grant("old", billingv1alpha1.CreditGrantReasonPromotional, "25.00", billingv1alpha1.CreditGrantPhaseExpired, created.AddDate(0, -6, 0)),
		grant("new", billingv1alpha1.CreditGrantReasonSponsorship, "100.00", "", created.AddDate(0, 1, 0)),
	}

	s := SummarizeBalance(sampleBalance(), grants, false)
	if s.CreditRemaining != "$130.00" || s.AmountOwed != "$75.00" || s.AsOf != "2026-11-10T09:00:00Z" {
		t.Errorf("balance = %+v", s)
	}
	if p := s.CurrentPeriod; p.Period != "1 Nov - 1 Dec 2026" || p.Spend != "$60.00" || p.CreditUsed != "$60.00" || p.AmountDue != "$0" || p.CreditRemaining != "$70.00" {
		t.Errorf("current period = %+v", p)
	}
	want := "$130.00 of credit left; $75.00 owed on invoices already issued. " +
		"This billing period so far (1 Nov - 1 Dec 2026): $60.00 of usage, $60.00 of it covered by credit, $0 due if invoiced now."
	if s.Summary != want {
		t.Errorf("summary = %q", s.Summary)
	}

	// Active grants in the order they're used, then the one not applied
	// yet; the expired one is only counted.
	if len(s.Credits) != 3 || s.EndedCredits != 1 {
		t.Fatalf("credits = %+v, ended = %d", s.Credits, s.EndedCredits)
	}
	welcome := CreditSummary{
		Name: "welcome", Reason: "Promotional", Description: "For welcome", Status: "Active",
		Amount: "$500.00", Used: "$420.00", Remaining: "$80.00", GrantedAt: "2026-10-01", ExpiresAt: "2027-01-01",
	}
	if s.Credits[0] != welcome {
		t.Errorf("welcome = %+v", s.Credits[0])
	}
	if s.Credits[1].Name != "goodwill" || s.Credits[1].ExpiresAt != "" || s.Credits[2].Name != "new" || s.Credits[2].Status != "Pending" || s.Credits[2].Remaining != "" {
		t.Errorf("credits = %+v", s.Credits)
	}

	if s := SummarizeBalance(sampleBalance(), grants, true); len(s.Credits) != 4 || s.EndedCredits != 0 || s.Credits[3].Status != "Expired" {
		t.Errorf("with ended credits = %+v", s.Credits)
	}
}

func TestSummarizeBalanceWithoutCredit(t *testing.T) {
	b := sampleBalance()
	b.Status.Balance = usagev1alpha1.AccountBalanceSummary{CreditRemaining: "0.00", AmountOwed: "0.00"}
	b.Status.Forecast.EstimatedCreditUsed, b.Status.Forecast.EstimatedAmountDue = "0.00", "60.00"
	b.Status.Grants = nil

	s := SummarizeBalance(b, nil, false)
	want := "No credit left; nothing owed on invoices already issued. " +
		"This billing period so far (1 Nov - 1 Dec 2026): $60.00 of usage, $60.00 due if invoiced now."
	if s.Summary != want || len(s.Credits) != 0 {
		t.Errorf("summary = %q, credits = %+v", s.Summary, s.Credits)
	}
}

func TestSummarizeBalanceWithoutTheLiveBalance(t *testing.T) {
	voided := grant("voided", billingv1alpha1.CreditGrantReasonGoodwill, "10.00", billingv1alpha1.CreditGrantPhaseActive, time.Now())
	voided.Spec.Voided = true
	grants := []billingv1alpha1.CreditGrant{
		grant("welcome", billingv1alpha1.CreditGrantReasonPromotional, "500.00", billingv1alpha1.CreditGrantPhaseActive, time.Now()),
		voided,
	}
	s := SummarizeBalance(nil, grants, false)
	if s.CreditRemaining != "" || s.CurrentPeriod != nil || len(s.Credits) != 1 || s.EndedCredits != 1 {
		t.Errorf("summary = %+v", s)
	}
	if c := s.Credits[0]; c.Amount != "$500.00" || c.Remaining != "" || c.Status != "Active" {
		t.Errorf("credit = %+v", c)
	}
}

// Without the live balance, each grant's status says what's left of it.
func TestSummarizeBalanceFromTheGrants(t *testing.T) {
	created := time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC)
	withUse := func(g billingv1alpha1.CreditGrant, used, remaining string) billingv1alpha1.CreditGrant {
		g.Status.Used, g.Status.Remaining = used, remaining
		return g
	}
	grants := []billingv1alpha1.CreditGrant{
		withUse(grant("welcome", billingv1alpha1.CreditGrantReasonPromotional, "500.00", billingv1alpha1.CreditGrantPhaseActive, created), "420.00", "80.00"),
		withUse(grant("goodwill", billingv1alpha1.CreditGrantReasonGoodwill, "50.00", billingv1alpha1.CreditGrantPhaseActive, created), "0.00", "50.00"),
		grant("old", billingv1alpha1.CreditGrantReasonPromotional, "25.00", billingv1alpha1.CreditGrantPhaseExpired, created),
	}
	s := SummarizeBalance(nil, grants, false)
	if s.CreditRemaining != "$130.00" || s.Summary != "$130.00 of credit left, as of the last invoice." {
		t.Errorf("summary = %q, remaining %q", s.Summary, s.CreditRemaining)
	}
	for _, c := range s.Credits {
		if c.Name == "welcome" && (c.Used != "$420.00" || c.Remaining != "$80.00") {
			t.Errorf("welcome = %+v", c)
		}
	}

	// One billing hasn't looked at yet: what's left isn't known.
	grants = append(grants, grant("new", billingv1alpha1.CreditGrantReasonGoodwill, "5.00", "", created))
	if s := SummarizeBalance(nil, grants, false); s.CreditRemaining != "" {
		t.Errorf("remaining = %q with a grant not looked at yet", s.CreditRemaining)
	}
}
