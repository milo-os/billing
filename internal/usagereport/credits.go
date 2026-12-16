// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/pkg/credits"
)

// ListCreditGrants returns a billing account's credit grants.
func (c *Client) ListCreditGrants(ctx context.Context, org, account string) ([]billingv1alpha1.CreditGrant, error) {
	var list billingv1alpha1.CreditGrantList
	if err := c.Do(ctx, http.MethodGet, orgBillingPath(org)+"/creditgrants", nil, &list); err != nil {
		return nil, err
	}
	var out []billingv1alpha1.CreditGrant
	for _, g := range list.Items {
		if g.Spec.BillingAccountRef.Name == account {
			out = append(out, g)
		}
	}
	return out, nil
}

// Balance reads a billing account's live balance: its credit, what it owes
// and the current period so far. Nothing is stored; the usage provider
// works it out on every read.
func (c *Client) Balance(ctx context.Context, org, account string) (*usagev1alpha1.BillingAccountBalance, error) {
	var out usagev1alpha1.BillingAccountBalance
	path := Scope{Org: org}.ControlPlane() + "/apis/usage.billing.miloapis.com/v1alpha1/namespaces/organization-" +
		org + "/billingaccountbalances/" + account
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BalanceSummary is a billing account's credits and balance.
type BalanceSummary struct {
	// Summary reads the balance as a sentence or two.
	Summary string `json:"summary"`
	// AsOf is when the balance was worked out. Between invoices it is an
	// estimate: what credit actually pays is fixed when an invoice is issued.
	AsOf     string `json:"asOf,omitempty"`
	Currency string `json:"currency,omitempty"`
	// CreditRemaining is the credit left across every grant, after the
	// invoices issued so far.
	CreditRemaining string `json:"creditRemaining,omitempty"`
	// AmountOwed is what is unpaid on invoices already issued.
	AmountOwed string `json:"amountOwed,omitempty"`
	// CurrentPeriod is the billing period in progress, not yet invoiced.
	CurrentPeriod *PeriodForecast `json:"currentPeriod,omitempty"`
	// Credits are the account's credit grants, the one expiring first
	// first, which is the order they're used in.
	Credits []CreditSummary `json:"credits"`
	// EndedCredits counts expired, voided and failed grants left out.
	EndedCredits int `json:"endedCredits,omitempty"`
}

// PeriodForecast is the current billing period so far: an estimate of the
// invoice it will produce.
type PeriodForecast struct {
	// Period is the billing period, e.g. "1 Nov - 1 Dec 2026".
	Period      string `json:"period"`
	PeriodStart string `json:"periodStart"`
	PeriodEnd   string `json:"periodEnd"`
	// Spend is usage so far, priced as the invoice will price it.
	Spend string `json:"spend"`
	// CreditUsed is how much of it credit is expected to pay.
	CreditUsed string `json:"creditUsed"`
	// AmountDue is what would be due if it were invoiced now.
	AmountDue string `json:"amountDue"`
	// CreditRemaining is the credit expected to be left after it.
	CreditRemaining string `json:"creditRemaining"`
}

// CreditSummary is one credit grant.
type CreditSummary struct {
	Name string `json:"name"`
	// Reason is Promotional, Sponsorship or Goodwill.
	Reason      string `json:"reason,omitempty"`
	Description string `json:"description,omitempty"`
	// Status is Pending (not applied yet), Active, Expired, Voided or
	// Failed.
	Status string `json:"status,omitempty"`
	Amount string `json:"amount"`
	// Used and Remaining are as of the last invoice.
	Used      string `json:"used,omitempty"`
	Remaining string `json:"remaining,omitempty"`
	GrantedAt string `json:"grantedAt,omitempty"`
	// ExpiresAt is unset for a grant that doesn't expire.
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// SummarizeBalance describes an account's credits and balance. balance is
// nil when it couldn't be read, and then only the grants are described.
// Expired, voided and failed grants are counted, and listed only with
// includeEnded.
func SummarizeBalance(balance *usagev1alpha1.BillingAccountBalance, grants []billingv1alpha1.CreditGrant, includeEnded bool) BalanceSummary {
	out := BalanceSummary{Credits: []CreditSummary{}}
	byName := make(map[string]billingv1alpha1.CreditGrant, len(grants))
	for _, g := range grants {
		byName[g.Name] = g
	}
	listed := map[string]bool{}

	currency := ""
	if balance != nil {
		st := balance.Status
		currency = st.Currency
		out.Currency = currency
		out.AsOf = st.RetrievedAt.UTC().Format(time.RFC3339)
		out.CreditRemaining = FormatMoney(st.Balance.CreditRemaining, currency)
		out.AmountOwed = FormatMoney(st.Balance.AmountOwed, currency)
		f := st.Forecast
		out.CurrentPeriod = &PeriodForecast{
			Period:          RangeLabel(f.PeriodStart.UTC(), f.PeriodEnd.UTC()),
			PeriodStart:     dateOf(&f.PeriodStart),
			PeriodEnd:       dateOf(&f.PeriodEnd),
			Spend:           FormatMoney(f.EstimatedSpend, currency),
			CreditUsed:      FormatMoney(f.EstimatedCreditUsed, currency),
			AmountDue:       FormatMoney(f.EstimatedAmountDue, currency),
			CreditRemaining: FormatMoney(f.EstimatedCreditRemaining, currency),
		}
		// The provider lists active grants soonest-expiring first, the
		// order they are used in.
		for _, bg := range st.Grants {
			c := CreditSummary{
				Name:      bg.Name,
				Status:    string(billingv1alpha1.CreditGrantPhaseActive),
				Amount:    FormatMoney(bg.Amount, currency),
				Used:      FormatMoney(bg.Used, currency),
				Remaining: FormatMoney(bg.Remaining, currency),
				ExpiresAt: dateOf(bg.ExpiresAt),
			}
			if g, ok := byName[bg.Name]; ok {
				describeGrant(&c, g)
			}
			listed[bg.Name] = true
			out.Credits = append(out.Credits, c)
		}
	}

	// Grants without a balance: not applied yet, or ended. Newest first.
	rest := make([]billingv1alpha1.CreditGrant, 0, len(grants))
	for _, g := range grants {
		if !listed[g.Name] {
			rest = append(rest, g)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool {
		return rest[j].CreationTimestamp.Before(&rest[i].CreationTimestamp)
	})
	for _, g := range rest {
		if creditEnded(g) && !includeEnded {
			out.EndedCredits++
			continue
		}
		c := CreditSummary{Name: g.Name, Amount: FormatMoney(g.Spec.Amount, g.Spec.Currency), ExpiresAt: dateOf(g.Status.ExpiresAt)}
		describeGrant(&c, g)
		out.Credits = append(out.Credits, c)
	}

	if balance == nil {
		out.CreditRemaining = creditLeft(grants)
	}
	out.Summary = balanceSentence(balance, out)
	return out
}

// creditLeft adds up what's left of the grants, which each one's status
// says as of the last invoice. It's empty when one doesn't say yet.
func creditLeft(grants []billingv1alpha1.CreditGrant) string {
	var total int64
	for _, g := range grants {
		if g.Status.Remaining == "" {
			if creditEnded(g) {
				continue
			}
			return ""
		}
		left, err := credits.Cents(g.Status.Remaining)
		if err != nil {
			return ""
		}
		total += left
	}
	return FormatMoney(credits.Format(total), "USD")
}

func describeGrant(c *CreditSummary, g billingv1alpha1.CreditGrant) {
	c.Reason = string(g.Spec.Reason)
	c.Description = strings.TrimSpace(g.Spec.Description)
	c.GrantedAt = dateOf(g.Status.EffectiveAt)
	if c.Used == "" && g.Status.Used != "" {
		c.Used = FormatMoney(g.Status.Used, g.Spec.Currency)
		c.Remaining = FormatMoney(g.Status.Remaining, g.Spec.Currency)
	}
	switch {
	case g.Spec.Voided:
		c.Status = string(billingv1alpha1.CreditGrantPhaseVoided)
	case g.Status.Phase != "":
		c.Status = string(g.Status.Phase)
	default:
		c.Status = string(billingv1alpha1.CreditGrantPhasePending)
	}
}

func creditEnded(g billingv1alpha1.CreditGrant) bool {
	if g.Spec.Voided {
		return true
	}
	switch g.Status.Phase {
	case billingv1alpha1.CreditGrantPhaseExpired, billingv1alpha1.CreditGrantPhaseVoided, billingv1alpha1.CreditGrantPhaseFailed:
		return true
	}
	return false
}

func balanceSentence(balance *usagev1alpha1.BillingAccountBalance, s BalanceSummary) string {
	if balance == nil && s.CreditRemaining != "" {
		return s.CreditRemaining + " of credit left, as of the last invoice."
	}
	if balance == nil {
		return "The live balance couldn't be read, so only the credit grants are listed, without what is left of them."
	}
	st := balance.Status
	var parts []string
	if ParseDecimal(st.Balance.CreditRemaining) > 0 {
		parts = append(parts, s.CreditRemaining+" of credit left")
	} else {
		parts = append(parts, "No credit left")
	}
	if ParseDecimal(st.Balance.AmountOwed) > 0 {
		parts = append(parts, s.AmountOwed+" owed on invoices already issued")
	} else {
		parts = append(parts, "nothing owed on invoices already issued")
	}
	f := s.CurrentPeriod
	period := fmt.Sprintf("This billing period so far (%s): %s of usage", f.Period, f.Spend)
	if ParseDecimal(st.Forecast.EstimatedCreditUsed) > 0 {
		period += fmt.Sprintf(", %s of it covered by credit", f.CreditUsed)
	}
	period += fmt.Sprintf(", %s due if invoiced now.", f.AmountDue)
	return strings.Join(parts, "; ") + ". " + period
}
