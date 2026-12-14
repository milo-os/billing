// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func fee(name, key, amount string, quantity int32) billingv1alpha1.ServicePricingSnapshot {
	return billingv1alpha1.ServicePricingSnapshot{
		Name: name, Key: key, Quantity: quantity,
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Interval:   billingv1alpha1.ChargeIntervalMonthly,
			Amount:     amount,
		},
	}
}

func offerOf(name string, lines ...billingv1alpha1.ServicePricingSnapshot) *billingv1alpha1.Offer {
	o := &billingv1alpha1.Offer{Spec: billingv1alpha1.OfferSpec{ServicePricings: lines}}
	o.Name = name
	return o
}

func summary(svcs []Service) string {
	var out []string
	for _, s := range svcs {
		line := s.Key + " " + s.StartsAt.Format("2006-01-02")
		if s.EndsAt != nil {
			line += "..." + s.EndsAt.Format("2006-01-02")
		}
		for _, t := range s.Terms {
			line += " [" + t.From.Format("2006-01-02") + " " + strconv.FormatInt(t.Quantity, 10) + "×" + t.UnitAmount.FloatString(2) + "]"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestServicesFromOffers(t *testing.T) {
	usage := billingv1alpha1.ServicePricingSnapshot{Name: "cpu", Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeUsage}}
	setup := billingv1alpha1.ServicePricingSnapshot{Name: "setup", Spec: billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "500"}}

	got, err := ServicesFromOffers([]OfferAt{
		{offerOf("acme-v1", fee("rack-v1", "rack", "1000", 2), fee("support-v1", "", "200", 0), setup, usage), d("2027-01-01")},
		// An amendment: three racks, support dropped, the setup fee kept.
		{offerOf("acme-v2", fee("rack-v2", "rack", "1000", 3), setup, usage), d("2027-03-10")},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"rack 2027-01-01 [2027-01-01 2×1000.00] [2027-03-10 3×1000.00]",
		"support-v1 2027-01-01...2027-03-10 [2027-01-01 1×200.00]",
		"setup 2027-01-01 [2027-01-01 1×500.00]",
	}, "\n")
	if summary(got) != want {
		t.Errorf("services:\n%s\nwant:\n%s", summary(got), want)
	}
	if got[0].Pricing != "rack-v2" {
		t.Errorf("rack's pricing = %s, want the latest line's, rack-v2", got[0].Pricing)
	}
}

func TestServiceDatesFromTheLine(t *testing.T) {
	line := fee("rack-v1", "rack", "1000", 1)
	line.StartsAt = &metav1.Time{Time: d("2027-01-30")}
	line.Periods = 12
	line.BillingTiming = billingv1alpha1.BillingTimingInArrears
	quarterly := fee("power-v1", "power", "900", 1)
	quarterly.Spec.Interval = billingv1alpha1.ChargeIntervalQuarterly
	quarterly.AlignToInvoiceDate = true

	got, err := ServicesFromOffers([]OfferAt{{offerOf("acme-v1", line, quarterly), d("2027-01-01")}})
	if err != nil {
		t.Fatal(err)
	}
	rack, power := got[0], got[1]
	// Activated on the 30th, it bills from the 1st, for twelve months.
	if !rack.BillingStartsAt.Equal(d("2027-02-01")) || rack.EndsAt == nil || !rack.EndsAt.Equal(d("2028-02-01")) || !rack.InArrears {
		t.Errorf("rack = %+v, want billing from 1 February to 1 February 2028, in arrears", rack)
	}
	if power.IntervalMonths != 3 || !power.AlignToInvoiceDate || !power.StartsAt.Equal(d("2027-01-01")) {
		t.Errorf("power = %+v, want quarterly, aligned, from the Offer's start", power)
	}
}

func TestServicesFromOffersBadLine(t *testing.T) {
	bad := fee("rack-v1", "rack", "lots", 1)
	if _, err := ServicesFromOffers([]OfferAt{{offerOf("acme-v1", bad), d("2027-01-01")}}); err == nil {
		t.Error("an amount that isn't a decimal: no error")
	}
}
