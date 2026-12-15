// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func feeEvery(key string, interval billingv1alpha1.ChargeInterval, amount string) billingv1alpha1.ServicePricingSnapshot {
	return billingv1alpha1.ServicePricingSnapshot{Name: key, Key: key, Quantity: 1, Spec: billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: interval, Amount: amount,
	}}
}

// TestServicesKeepOpenMetersPeriods: a fee OpenMeter was billing renews
// when OpenMeter renewed it, counted from the contract's start, or from
// January 2025 on a contract with a set billing day.
func TestServicesKeepOpenMetersPeriods(t *testing.T) {
	const monthly, quarterly, annual = billingv1alpha1.ChargeIntervalMonthly, billingv1alpha1.ChargeIntervalQuarterly, billingv1alpha1.ChargeIntervalAnnual
	own := metav1.NewTime(d("2026-11-20"))
	dated := feeEvery("fee", quarterly, "900")
	dated.StartsAt = &own
	limited := feeEvery("fee", monthly, "1000")
	limited.Periods = 10
	for _, tc := range []struct {
		name         string
		line         billingv1alpha1.ServicePricingSnapshot
		from         string
		anchor       string
		switchDate   string
		start, until string
	}{
		{"monthly, started on the 20th, billed on the 15th", feeEvery("fee", monthly, "3100"), "2026-11-20", "2025-01-15", "", "2026-12-15", ""},
		{"quarterly, started on the 20th, billed on the 15th", feeEvery("fee", quarterly, "900"), "2026-11-20", "2025-01-15", "", "2027-01-15", ""},
		{"annual, started on the 30th, billed on the 1st", feeEvery("fee", annual, "6000"), "2026-11-30", "2025-01-01", "", "2027-01-01", ""},
		{"quarterly, started on a billing day", feeEvery("fee", quarterly, "900"), "2026-10-15", "2025-01-15", "", "2026-10-15", ""},
		{"before the anchor", feeEvery("fee", quarterly, "900"), "2024-11-20", "2025-01-15", "", "2025-01-15", ""},
		{"annual, on a contract billed from its start", feeEvery("fee", annual, "12000"), "2026-11-12", "2026-11-12", "", "2026-11-12", ""},
		{"quarterly, added a month into that contract", feeEvery("fee", quarterly, "450"), "2026-12-12", "2026-11-12", "", "2027-02-12", ""},
		{"a set number of periods, after the first part one", limited, "2026-11-30", "2025-01-01", "", "2026-12-01", "2027-10-01"},
		{"with a date of its own", dated, "2026-11-20", "2025-01-15", "", "2026-11-20", ""},
		{"made before the switch date", feeEvery("fee", quarterly, "900"), "2026-11-20", "2025-01-15", "2027-01-15", "2027-01-15", ""},
		{"made on the switch date", feeEvery("fee", quarterly, "900"), "2027-01-20", "2025-01-15", "2027-01-15", "2027-01-20", ""},
		{"an account with no anchor", feeEvery("fee", quarterly, "900"), "2026-11-20", "", "", "2026-11-20", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var om OpenMeterPeriods
			if tc.anchor != "" {
				om.Anchor = d(tc.anchor)
			}
			if tc.switchDate != "" {
				om.SwitchDate = d(tc.switchDate)
			}
			got, err := ServicesFromOffers([]OfferAt{{Offer: offerOf("acme-v1", tc.line), From: d(tc.from)}}, om)
			if err != nil {
				t.Fatal(err)
			}
			if !got[0].StartsAt.Equal(d(tc.from)) || !got[0].BillingStartsAt.Equal(d(tc.start)) {
				t.Errorf("starts %s, billing from %s, want %s and %s", got[0].StartsAt.Format(time.DateOnly), got[0].BillingStartsAt.Format(time.DateOnly), tc.from, tc.start)
			}
			if tc.until != "" && (got[0].EndsAt == nil || !got[0].EndsAt.Equal(d(tc.until))) {
				t.Errorf("ends %v, want %s", got[0].EndsAt, tc.until)
			}
		})
	}
}

// TestLinesFollowOnFromOpenMeter: a contract from 20 November billed on
// the 15th, with a monthly and a quarterly fee, switched on 15 January.
// OpenMeter's periods end there, and billing's first ones start there.
func TestLinesFollowOnFromOpenMeter(t *testing.T) {
	om := OpenMeterPeriods{Anchor: d("2025-01-15"), SwitchDate: d("2027-01-15")}
	services, err := ServicesFromOffers([]OfferAt{{From: d("2026-11-20"), Offer: offerOf("acme-v1",
		feeEvery("server", billingv1alpha1.ChargeIntervalMonthly, "3100"), feeEvery("cross-connect", billingv1alpha1.ChargeIntervalQuarterly, "900"))}}, om)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range services {
		if !NoPeriodAcross(svc, 15, om.SwitchDate) {
			t.Errorf("%s has a period across the switch date", svc.Key)
		}
	}
	lines, err := Lines(Input{Date: om.SwitchDate, InvoiceDay: 15, Services: services, BilledBefore: om.SwitchDate})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"server": "2027-01-15/2027-02-15 3100.00", "cross-connect": "2027-01-15/2027-04-15 900.00"}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d: %+v", len(lines), len(want), lines)
	}
	for _, l := range lines {
		if got := l.Period.Start.Format(time.DateOnly) + "/" + l.Period.End.Format(time.DateOnly) + " " + l.Amount.FloatString(2); got != want[l.Key] {
			t.Errorf("%s = %s, want %s", l.Key, got, want[l.Key])
		}
	}
}
