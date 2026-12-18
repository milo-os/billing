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
	entitlement := func(offer string) *billingv1alpha1.BillingEntitlement {
		return &billingv1alpha1.BillingEntitlement{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(day("2026-10-01"))},
			Spec: billingv1alpha1.BillingEntitlementSpec{
				OfferRef: billingv1alpha1.OfferReference{Name: offer},
			},
		}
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
			{entitlement("payg-v6"), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("payg-v6"), "2026-12-15", "payg-v6@2026-10-01"},
		}},
		{"a change, from when it's made", []step{
			{entitlement("payg-v6"), "2026-12-14", "payg-v6@2026-10-01"},
			{entitlement("payg-v7"), "2026-12-20", "payg-v6@2026-10-01 payg-v7@2026-12-20"},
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
