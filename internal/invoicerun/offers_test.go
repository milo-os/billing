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
		{Offer: offerOf("acme-v1", fee("rack-v1", "rack", "1000", 2), fee("support-v1", "", "200", 0), setup, usage), From: d("2027-01-01")},
		// An amendment: three racks, support dropped, the setup fee kept.
		{Offer: offerOf("acme-v2", fee("rack-v2", "rack", "1000", 3), setup, usage), From: d("2027-03-10")},
	}, OpenMeterPeriods{})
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

	got, err := ServicesFromOffers([]OfferAt{{Offer: offerOf("acme-v1", line, quarterly), From: d("2027-01-01")}}, OpenMeterPeriods{})
	if err != nil {
		t.Fatal(err)
	}
	rack, power := got[0], got[1]
	// Activated on the 30th, it bills from the 1st, for twelve months.
	if !rack.BillingStartsAt.Equal(d("2027-02-01")) || rack.EndsAt == nil || !rack.EndsAt.Equal(d("2028-02-01")) || !rack.Terms[0].InArrears {
		t.Errorf("rack = %+v, want billing from 1 February to 1 February 2028, in arrears", rack)
	}
	if power.Terms[0].IntervalMonths != 3 || !power.AlignToInvoiceDate || !power.StartsAt.Equal(d("2027-01-01")) {
		t.Errorf("power = %+v, want quarterly, aligned, from the Offer's start", power)
	}
}

// A change on an Offer backdated to before it was made takes effect from
// the first renewal after it was made.
func TestBackdatedAmendment(t *testing.T) {
	got, err := ServicesFromOffers([]OfferAt{
		{Offer: offerOf("acme-v1", fee("rack-v1", "rack", "1000", 2)), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", fee("rack-v2", "rack", "1000", 3)), From: d("2027-01-01"), MadeAt: d("2027-02-10")},
	}, OpenMeterPeriods{})
	if err != nil {
		t.Fatal(err)
	}
	if terms := got[0].Terms[1]; !effectiveFrom(terms).Equal(d("2027-02-10")) {
		t.Errorf("the change takes effect from %s, want when it was made", effectiveFrom(terms).Format("2006-01-02"))
	}
}

// A one-time fee is the same fee on a later Offer when its date is too: a
// new contract's setup fee dated for that contract is charged again, and a
// fee without a date is never charged twice.
func TestOneTimeFeeOnALaterOffer(t *testing.T) {
	setup := func(date string) billingv1alpha1.ServicePricingSnapshot {
		sp := billingv1alpha1.ServicePricingSnapshot{Name: "setup", Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "500"}}
		sp.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: date, End: date}
		return sp
	}
	got, err := ServicesFromOffers([]OfferAt{
		{Offer: offerOf("acme-v1", setup("2027-01-05")), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", setup("2027-01-05")), From: d("2027-02-01")},
		{Offer: offerOf("acme-2028", setup("2028-01-05")), From: d("2028-01-01")},
	}, OpenMeterPeriods{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].OncePeriod.Start.Equal(d("2027-01-05")) || !got[1].OncePeriod.Start.Equal(d("2028-01-05")) {
		t.Errorf("services = %s, want the setup fee on 5 January 2027 and on 5 January 2028", summary(got))
	}
}

func TestServicesFromOffersBadLine(t *testing.T) {
	bad := fee("rack-v1", "rack", "lots", 1)
	if _, err := ServicesFromOffers([]OfferAt{{Offer: offerOf("acme-v1", bad), From: d("2027-01-01")}}, OpenMeterPeriods{}); err == nil {
		t.Error("an amount that isn't a decimal: no error")
	}
}

// runOn builds the account's services from the Offers it has been on by
// each date, and runs that date's invoice.
func runOn(t *testing.T, a *account, history []OfferAt, date string, want ...string) {
	t.Helper()
	var known []OfferAt
	for _, h := range history {
		made := h.MadeAt
		if made.IsZero() {
			made = h.From
		}
		if !made.After(d(date)) {
			known = append(known, h)
		}
	}
	svcs, err := ServicesFromOffers(known, OpenMeterPeriods{})
	if err != nil {
		t.Fatal(err)
	}
	a.services = svcs
	a.expect(date, want...)
}

// Support billed January to June, then on 10 June an Offer backdated to
// 1 February drops it. It ends when the Offer was made: June had started,
// so it's kept, and nothing is credited.
func TestDroppedByABackdatedOffer(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", fee("rack-v1", "rack", "1000", 1), fee("support-v1", "support", "200", 1)), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", fee("rack-v1", "rack", "1000", 1)), From: d("2027-02-01"), MadeAt: d("2027-06-10")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-01-01",
		"Service Period rack 1 Jan 2027..31 Jan 2027 1000.00",
		"Service Period support 1 Jan 2027..31 Jan 2027 200.00")
	for _, month := range []string{"02", "03", "04", "05", "06"} {
		a.services, _ = ServicesFromOffers(history[:1], OpenMeterPeriods{})
		lines := a.runQuiet("2027-" + month + "-01")
		if len(lines) != 2 {
			t.Fatalf("2027-%s-01: %v", month, lines)
		}
	}
	runOn(t, a, history, "2027-07-01",
		"Service Period rack 1 Jul 2027..31 Jul 2027 1000.00")
}

// Support dropped on 15 February and back on 20 May is a new service from
// 20 May: March, April and the start of May aren't billed.
func TestLineBack(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", fee("support-v1", "support", "200", 1)), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2"), From: d("2027-02-15")},
		{Offer: offerOf("acme-v3", fee("support-v1", "support", "200", 1)), From: d("2027-05-20")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-01-01", "Service Period support 1 Jan 2027..31 Jan 2027 200.00")
	runOn(t, a, history, "2027-02-01", "Service Period support 1 Feb 2027..28 Feb 2027 200.00")
	runOn(t, a, history, "2027-03-01")
	runOn(t, a, history, "2027-04-01")
	runOn(t, a, history, "2027-05-01")
	runOn(t, a, history, "2027-06-01",
		"Service Period support 20 May 2027..19 Jun 2027 200.00",
		"Service Period support 20 Jun 2027..19 Jul 2027 200.00")
	runOn(t, a, history, "2027-06-01")
}
