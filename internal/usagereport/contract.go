// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"fmt"
	"strings"
	"time"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// ContractSummary is the contract a billing account is billed under, from
// BillingAccount.status.contract.
type ContractSummary struct {
	// Summary says what the contract is in a sentence or two.
	Summary string `json:"summary"`
	// StartsAt is the day the contract starts: its one-time fees are
	// charged then, and its recurring fees bill from then.
	StartsAt string `json:"startsAt"`
	Started  bool   `json:"started"`
	// Stopped is set once the contract has ended. The account is then
	// billed like one without a contract, and the contract lists no fees.
	Stopped           bool  `json:"stopped,omitempty"`
	BillingDayOfMonth int32 `json:"billingDayOfMonth"`
	// Billing says which day the contract bills on and why.
	Billing string `json:"billing,omitempty"`
	// UsageBilled is true when usage is billed on top of the fees, at the
	// account's rates.
	UsageBilled bool                 `json:"usageBilled"`
	Term        *ContractTermSummary `json:"term,omitempty"`
	// Fees are the contract's fixed fees, before discounts.
	Fees []PriceSummary `json:"fees,omitempty"`
}

// ContractTermSummary is how long a contract runs, what happens when its
// term ends, and where it is now.
type ContractTermSummary struct {
	// Summary reads the term as a sentence, e.g. "36-month term, until 18
	// April 2029. Then it renews for 12 months at a time."
	Summary string `json:"summary"`
	// Phase is InTerm, MonthToMonth (the term ended and the contract
	// carries on a month at a time) or Stopped.
	Phase string `json:"phase"`
	// Months is the first term's length.
	Months int32 `json:"months"`
	// AtEnd is what happens when the term ends: MonthToMonth, Renew or Stop.
	AtEnd       string `json:"atEnd"`
	RenewMonths int32  `json:"renewMonths,omitempty"`
	// Renewals counts the renewals so far.
	Renewals            int32  `json:"renewals,omitempty"`
	CurrentTermStartsAt string `json:"currentTermStartsAt"`
	// EndsAt is when the current term ends; month to month, when the last
	// term ended; stopped, when the contract stopped.
	EndsAt string `json:"endsAt"`
	// StopsAt is when a contract set to stop does.
	StopsAt string `json:"stopsAt,omitempty"`
	// RenewalDueAt is when the end of the term comes up for a decision,
	// 90 days before it, and RenewalDue whether that day has come.
	RenewalDueAt string `json:"renewalDueAt,omitempty"`
	RenewalDue   bool   `json:"renewalDue,omitempty"`
	// Notice is what to tell the customer once RenewalDue is set.
	Notice string `json:"notice,omitempty"`
}

// SummarizeContract describes the account's contract, or returns nil when
// it has none.
func SummarizeContract(a *billingv1alpha1.BillingAccount, now time.Time) *ContractSummary {
	c := a.Status.Contract
	if c == nil {
		return nil
	}
	s := &ContractSummary{
		StartsAt:          dateOf(&c.StartsAt),
		Started:           !now.Before(c.StartsAt.Time),
		Stopped:           c.StoppedBy(now),
		BillingDayOfMonth: c.BillingDayOfMonth,
		UsageBilled:       c.UsageBilled,
	}
	discounts := discountsByPricing(a)
	for _, fee := range c.Fees {
		s.Fees = append(s.Fees, contractFeeSummary(fee, discounts[lineKey(fee.Key, fee.Name)]))
	}
	if c.Term != nil {
		s.Term = summarizeTerm(c.Term, now)
	}

	if s.Stopped {
		s.Summary = fmt.Sprintf("The contract ended on %s. The account is billed at its plan's prices since.", contractEnd(c))
		return s
	}

	day := Ordinal(int(c.BillingDayOfMonth))
	switch {
	case c.BillingDay == billingv1alpha1.ContractBillingDayDayOfMonth:
		s.Billing = fmt.Sprintf("Bills on the %s of each month. The first period runs from the "+
			"start to the next %s, and its recurring fees are charged in part.", day, day)
	case billsOnInvoiceDay(c):
		s.Billing = fmt.Sprintf("Bills on the account's invoice day, the %s of each month. The first period runs from the "+
			"start to the next invoice day, and its recurring fees are charged in part.", day)
	case c.BillingDayOfMonth > 28:
		s.Billing = fmt.Sprintf("Bills on the %s of each month, the day it starts, or the last day of a shorter month.", day)
	default:
		s.Billing = fmt.Sprintf("Bills on the %s of each month, the day it starts.", day)
	}

	verb := "Contract since"
	if !s.Started {
		verb = "Contract starting"
	}
	parts := []string{fmt.Sprintf("%s %s", verb, longDate(c.StartsAt))}
	switch n := len(c.Fees); {
	case n == 1:
		parts = append(parts, "with 1 fixed fee")
	case n > 1:
		parts = append(parts, fmt.Sprintf("with %d fixed fees", n))
	}
	if c.UsageBilled {
		parts = append(parts, "plus usage at the account's rates")
	}
	s.Summary = strings.Join(parts, ", ") + "."
	if s.Term != nil {
		s.Summary += " " + s.Term.Summary
	}
	return s
}

// billsOnInvoiceDay reports whether the contract bills on the account's
// invoice day, not its start's. Billing before v0.11.1 didn't publish
// billingDay, but a contract billed on its start day always has that day as
// its billingDayOfMonth, so a different day means the invoice day.
func billsOnInvoiceDay(c *billingv1alpha1.BillingAccountContract) bool {
	if c.BillingDay != "" {
		return c.BillingDay == billingv1alpha1.ContractBillingDayInvoiceDay
	}
	return int(c.BillingDayOfMonth) != c.StartsAt.UTC().Day()
}

// contractEnd is the day a stopped contract ended.
func contractEnd(c *billingv1alpha1.BillingAccountContract) string {
	term := c.Term
	if term.Phase != billingv1alpha1.ContractTermPhaseStopped && term.StopsAt != nil {
		return longDate(*term.StopsAt)
	}
	return longDate(term.EndsAt)
}

func summarizeTerm(t *billingv1alpha1.BillingAccountContractTerm, now time.Time) *ContractTermSummary {
	s := &ContractTermSummary{
		Phase:               string(t.Phase),
		Months:              t.Months,
		AtEnd:               string(t.AtEnd),
		RenewMonths:         t.RenewMonths,
		Renewals:            t.Renewals,
		CurrentTermStartsAt: dateOf(&t.CurrentTermStartsAt),
		EndsAt:              dateOf(&t.EndsAt),
		StopsAt:             dateOf(t.StopsAt),
		RenewalDueAt:        dateOf(t.RenewalDueAt),
	}
	end := longDate(t.EndsAt)

	switch t.Phase {
	case billingv1alpha1.ContractTermPhaseStopped:
		s.Summary = fmt.Sprintf("The contract ended on %s.", end)
		return s

	case billingv1alpha1.ContractTermPhaseMonthToMonth:
		s.Summary = fmt.Sprintf("The %d-month term ended on %s. The contract carries on month to month at the same prices.",
			currentTermMonths(t), end)
		if stop := longDatePtr(t.StopsAt); stop != "" {
			s.Summary += fmt.Sprintf(" It ends on %s.", stop)
		}

	default:
		s.Summary = fmt.Sprintf("%d-month term, until %s.", currentTermMonths(t), end)
		if t.Renewals > 0 {
			times := "times"
			if t.Renewals == 1 {
				times = "time"
			}
			s.Summary = fmt.Sprintf("%d-month term, until %s, after renewing %d %s.", currentTermMonths(t), end, t.Renewals, times)
		}
		switch t.AtEnd {
		case billingv1alpha1.ContractTermAtEndRenew:
			months := t.RenewMonths
			if months == 0 {
				months = t.Months
			}
			s.Summary += fmt.Sprintf(" Then it renews for %d months at a time, at the same prices.", months)
		case billingv1alpha1.ContractTermAtEndStop:
			s.Summary += " The contract ends then."
		default:
			s.Summary += " Then it carries on month to month at the same prices."
		}
	}

	if reached(t.RenewalDueAt, now) {
		s.RenewalDue = true
		s.Notice = "What happens after the term is agreed with Datum, not changed in the portal: " +
			"contact your account manager to renew, change or end the contract."
	}
	return s
}

// currentTermMonths is the length of the term the contract is in: the first
// term's, or a renewal's once it has renewed.
func currentTermMonths(t *billingv1alpha1.BillingAccountContractTerm) int32 {
	if t.Renewals > 0 && t.RenewMonths > 0 {
		return t.RenewMonths
	}
	return t.Months
}

// Ordinal writes a day of the month as "1st", "22nd" or "18th".
func Ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}
