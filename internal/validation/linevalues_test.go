// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"math/big"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestCurrentBillingPeriod(t *testing.T) {
	contract := func(day int32, starts time.Time) *billingv1alpha1.BillingAccountContract {
		return &billingv1alpha1.BillingAccountContract{StartsAt: metav1.NewTime(starts), BillingDayOfMonth: day}
	}
	day := time.Date(2026, time.November, 22, 15, 0, 0, 0, time.UTC)
	stops := metav1.NewTime(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	stoppedContract := contract(3, time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC))
	stoppedContract.Term = &billingv1alpha1.BillingAccountContractTerm{
		Phase: billingv1alpha1.ContractTermPhaseInTerm, EndsAt: stops, StopsAt: &stops,
	}
	tests := []struct {
		name     string
		now      time.Time
		contract *billingv1alpha1.BillingAccountContract
		invDay   int32
		want     billingv1alpha1.ServicePeriod
	}{
		{name: "standard terms bill on the 1st", now: day,
			want: billingv1alpha1.ServicePeriod{Start: "2026-11-01", End: "2026-11-30"}},
		{name: "on the billing day itself", now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			want: billingv1alpha1.ServicePeriod{Start: "2026-12-01", End: "2026-12-31"}},
		{name: "contract billing on the 15th, before it", now: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC),
			contract: contract(15, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2026-10-15", End: "2026-11-14"}},
		{name: "contract billing on the 31st, through February", now: time.Date(2027, 2, 28, 12, 0, 0, 0, time.UTC),
			contract: contract(31, time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2027-02-28", End: "2027-03-30"}},
		{name: "contract billing on the 31st, in January", now: time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC),
			contract: contract(31, time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2026-12-31", End: "2027-01-30"}},
		{name: "a contract that hasn't started uses the invoice day", now: day,
			contract: contract(15, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)), invDay: 5,
			want: billingv1alpha1.ServicePeriod{Start: "2026-11-05", End: "2026-12-04"}},
		{name: "a contract that has stopped uses the invoice day", now: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
			contract: stoppedContract, invDay: 1,
			want: billingv1alpha1.ServicePeriod{Start: "2026-12-01", End: "2026-12-31"}},
		{name: "a contract the moment before it stops", now: time.Date(2026, 12, 2, 23, 59, 0, 0, time.UTC),
			contract: stoppedContract, invDay: 1,
			want: billingv1alpha1.ServicePeriod{Start: "2026-11-03", End: "2026-12-02"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := &billingv1alpha1.BillingAccount{}
			account.Status.Contract = tt.contract
			if tt.invDay > 0 {
				account.Spec.PaymentTerms = &billingv1alpha1.PaymentTerms{InvoiceDayOfMonth: tt.invDay}
			}
			if got := billingPeriodContaining(accountBillingDay(account, tt.now), tt.now); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLineAmounts(t *testing.T) {
	tests := []struct {
		qty, unit, pct  string
		amount, due     string
		wantErrContains string
	}{
		{qty: "2", unit: "300", amount: "600.00", due: "600.00"},
		{qty: "3.5", unit: "150.00", amount: "525.00", due: "525.00"},
		{qty: "2", unit: "250.00", pct: "10", amount: "500.00", due: "450.00"},
		{qty: "1", unit: "0", amount: "0.00", due: "0.00"},
		{qty: "1", unit: "99.99", pct: "100", amount: "99.99", due: "0.00"},
		{qty: "3.33", unit: "0.15", amount: "0.50", due: "0.50"},
		{qty: "192", unit: "26.480729", amount: "5084.30", due: "5084.30"},
		{qty: "3", unit: "0.333", amount: "1.00", due: "1.00"},
		{qty: "1", unit: "0.004", amount: "0.00", due: "0.00"},
		{qty: "2", unit: "26.480729", pct: "50", amount: "52.96", due: "26.48"},
		{qty: "1", unit: "0.005", wantErrContains: "exactly half a cent"},
		{qty: "3", unit: "1.835", wantErrContains: "exactly half a cent"},
		{qty: "1", unit: "3.35", pct: "10", wantErrContains: "discount on 3.35"},
		{qty: "0", unit: "1", wantErrContains: "positive"},
	}
	for _, tt := range tests {
		total, discount, err := lineAmounts(tt.qty, tt.unit, tt.pct)
		if tt.wantErrContains != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErrContains) {
				t.Errorf("%s × %s less %s%%: got err %v, want it to contain %q", tt.qty, tt.unit, tt.pct, err, tt.wantErrContains)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s × %s less %s%%: %v", tt.qty, tt.unit, tt.pct, err)
			continue
		}
		amount, due := total.FloatString(2), new(big.Rat).Sub(total, discount).FloatString(2)
		if amount != tt.amount || due != tt.due {
			t.Errorf("%s × %s less %s%%: got %s, %s; want %s, %s", tt.qty, tt.unit, tt.pct, amount, due, tt.amount, tt.due)
		}
	}
}

func TestUnitAmountString(t *testing.T) {
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"300", "300.00", true},
		{"300.5", "300.50", true},
		{"26.4807290", "26.480729", true},
		{"0", "0.00", true},
		{"0.000000000001", "0.000000000001", true},
		{"0.0000000000001", "", false},
		{"-1", "", false},
		{"abc", "", false},
	}
	for _, tt := range tests {
		got, ok := UnitAmountString(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("UnitAmountString(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}
