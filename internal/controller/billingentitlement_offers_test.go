// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestRecordOffer(t *testing.T) {
	day := func(s string) time.Time {
		t, err := time.Parse(time.DateOnly, s)
		if err != nil {
			panic(err)
		}
		return t
	}
	entitlement := func(offer string, contract *billingv1alpha1.BillingContract) *billingv1alpha1.BillingEntitlement {
		return &billingv1alpha1.BillingEntitlement{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(day("2026-10-01"))},
			Spec: billingv1alpha1.BillingEntitlementSpec{
				OfferRef: billingv1alpha1.OfferReference{Name: offer},
				Contract: contract,
			},
		}
	}
	contractFrom := func(start string) *billingv1alpha1.BillingContract {
		return &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(day(start))}
	}
	show := func(status billingv1alpha1.BillingEntitlementStatus) string {
		var out []string
		for _, o := range status.Offers {
			out = append(out, o.Name+"@"+o.From.UTC().Format(time.DateOnly))
		}
		return strings.Join(out, " ")
	}
	type step struct {
		be   *billingv1alpha1.BillingEntitlement
		now  string
		want string
	}
	for _, tt := range []struct {
		name  string
		steps []step
	}{
		{"pay as you go, from when the entitlement was made", []step{
			{entitlement("payg-v6", nil), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("payg-v6", nil), "2026-12-15", "payg-v6@2026-10-01"},
		}},
		{"a change, from when it's made", []step{
			{entitlement("payg-v6", nil), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("payg-v7", nil), "2026-12-20", "payg-v6@2026-10-01 payg-v7@2026-12-20"},
		}},
		{"moving onto a contract that starts next month", []step{
			{entitlement("payg-v6", nil), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("acme-v1", contractFrom("2027-01-01")), "2026-12-20", "payg-v6@2026-10-01 acme-v1@2027-01-01"},
			// Amended before it starts: the amendment takes its place.
			{entitlement("acme-v2", contractFrom("2027-01-01")), "2026-12-22", "payg-v6@2026-10-01 acme-v2@2027-01-01"},
			// Amended once it's running: from when it's made.
			{entitlement("acme-v3", contractFrom("2027-01-01")), "2027-02-10", "payg-v6@2026-10-01 acme-v2@2027-01-01 acme-v3@2027-02-10"},
		}},
		{"a backdated contract, from its start", []step{
			{entitlement("payg-v6", nil), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("acme-v1", contractFrom("2026-11-15")), "2026-12-14", "payg-v6@2026-10-01 acme-v1@2026-11-15"},
		}},
		{"made with a contract", []step{
			{entitlement("acme-v1", contractFrom("2026-11-15")), "2026-12-14", "acme-v1@2026-11-15"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var status billingv1alpha1.BillingEntitlementStatus
			for _, s := range tt.steps {
				recordOffer(&status, s.be, day(s.now))
				if got := show(status); got != s.want {
					t.Fatalf("on %s: offers = %s, want %s", s.now, got, s.want)
				}
				if last := status.Offers[len(status.Offers)-1]; last.MadeAt == nil {
					t.Fatalf("on %s: no madeAt", s.now)
				}
			}
		})
	}
}

// A backdated contract applies from its start, and was made when it was
// recorded: changes on it don't reach periods that had already started.
func TestRecordOfferBackdatedMadeAt(t *testing.T) {
	now := time.Date(2026, time.December, 14, 10, 0, 0, 0, time.UTC)
	start := time.Date(2026, time.November, 15, 0, 0, 0, 0, time.UTC)
	status := billingv1alpha1.BillingEntitlementStatus{Offers: []billingv1alpha1.OfferPeriod{
		{Name: "payg-v6", From: metav1.NewTime(time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC))},
	}}
	recordOffer(&status, &billingv1alpha1.BillingEntitlement{Spec: billingv1alpha1.BillingEntitlementSpec{
		OfferRef: billingv1alpha1.OfferReference{Name: "acme-v1"},
		Contract: &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(start)},
	}}, now)
	last := status.Offers[1]
	if !last.From.Time.Equal(start) || last.MadeAt == nil || !last.MadeAt.Time.Equal(now) {
		t.Errorf("acme-v1 from %s made %v, want from the contract's start, made now", last.From, last.MadeAt)
	}
}

func TestRecordOfferContractStop(t *testing.T) {
	stop := time.Date(2029, time.April, 18, 0, 0, 0, 0, time.UTC)
	be := &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation: billingv1alpha1.EventTime(stop),
		}},
		Spec: billingv1alpha1.BillingEntitlementSpec{
			OfferRef: billingv1alpha1.OfferReference{Name: "payg-v6"},
			Contract: &billingv1alpha1.BillingContract{
				StartsAt: metav1.NewTime(time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC)),
				Term:     &billingv1alpha1.ContractTerm{Months: 36, AtEnd: billingv1alpha1.ContractTermAtEndStop, OfferAfterRef: &billingv1alpha1.OfferReference{Name: "payg-v6"}},
			},
		},
	}
	status := billingv1alpha1.BillingEntitlementStatus{Offers: []billingv1alpha1.OfferPeriod{
		{Name: "acme-v1", From: metav1.NewTime(time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC))},
	}}
	recordOffer(&status, be, stop.Add(3*time.Minute))
	if got := status.Offers[len(status.Offers)-1]; got.Name != "payg-v6" || !got.From.Time.Equal(stop) {
		t.Errorf("last offer = %s from %s, want payg-v6 from the stop", got.Name, got.From)
	}
}
