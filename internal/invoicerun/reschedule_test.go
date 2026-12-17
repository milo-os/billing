// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"testing"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// feeAt is a fee charged at an interval, in advance or in arrears.
func feeAt(name, key, amount string, interval billingv1alpha1.ChargeInterval, timing billingv1alpha1.BillingTiming) billingv1alpha1.ServicePricingSnapshot {
	sp := fee(name, key, amount, 1)
	sp.Spec.Interval, sp.BillingTiming = interval, timing
	return sp
}

// forPeriods is a fee charged for a number of periods.
func forPeriods(sp billingv1alpha1.ServicePricingSnapshot, n int32) billingv1alpha1.ServicePricingSnapshot {
	sp.Periods = n
	return sp
}

const (
	everyMonth   = billingv1alpha1.ChargeIntervalMonthly
	everyQuarter = billingv1alpha1.ChargeIntervalQuarterly
	everyYear    = billingv1alpha1.ChargeIntervalAnnual
	inAdvance    = billingv1alpha1.BillingTimingInAdvance
	inArrears    = billingv1alpha1.BillingTimingInArrears
)

// A monthly fee made annual on 10 June keeps June, already invoiced, and is
// charged for a year from its next renewal, 1 July: no day twice, and no
// annual amount every month.
func TestMonthlyToAnnual(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("support-v1", "support", "100", everyMonth, inAdvance)), From: d("2027-05-01")},
		{Offer: offerOf("acme-v2", feeAt("support-v2", "support", "1000", everyYear, inAdvance)), From: d("2027-06-10")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-05-01", "Service Period support 1 May 2027..31 May 2027 100.00")
	runOn(t, a, history, "2027-06-01", "Service Period support 1 Jun 2027..30 Jun 2027 100.00")
	runOn(t, a, history, "2027-07-01", "Service Period support 1 Jul 2027..30 Jun 2028 1000.00")
	runOn(t, a, history, "2027-07-01")
	runOn(t, a, history, "2027-08-01")
	runOn(t, a, history, "2028-07-01", "Service Period support 1 Jul 2028..30 Jun 2029 1000.00")
}

// The other way round, a fee paid for the year stays paid: it's monthly
// once the year is up.
func TestAnnualToMonthly(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("support-v1", "support", "1000", everyYear, inAdvance)), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", feeAt("support-v2", "support", "100", everyMonth, inAdvance)), From: d("2027-06-10")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-01-01", "Service Period support 1 Jan 2027..31 Dec 2027 1000.00")
	runOn(t, a, history, "2027-07-01")
	runOn(t, a, history, "2027-12-01")
	runOn(t, a, history, "2028-01-01", "Service Period support 1 Jan 2028..31 Jan 2028 100.00")
	runOn(t, a, history, "2028-02-01", "Service Period support 1 Feb 2028..29 Feb 2028 100.00")
}

// A fee renewing on the 26th, on an account invoiced on the 15th, has 26
// January invoiced on 15 January. Made quarterly on the 20th, the quarter
// from the 26th takes that month's place: the month is given back.
func TestIntervalChangedOnARenewalAlreadyInvoiced(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("rack-v1", "rack", "100", everyMonth, inAdvance)), From: d("2026-12-26")},
		{Offer: offerOf("acme-v2", feeAt("rack-v2", "rack", "270", everyQuarter, inAdvance)), From: d("2027-01-20")},
	}
	a := &account{t: t, invoiceDay: 15}
	runOn(t, a, history, "2027-01-15",
		"Service Period rack 26 Dec 2026..25 Jan 2027 100.00",
		"Service Period rack 26 Jan 2027..25 Feb 2027 100.00")
	runOn(t, a, history, "2027-02-15",
		"Service Period rack 26 Jan 2027..25 Apr 2027 270.00",
		"Credit Change rack 26 Jan 2027..25 Feb 2027 -100.00")
	runOn(t, a, history, "2027-02-15")
	runOn(t, a, history, "2027-03-15")
	runOn(t, a, history, "2027-04-15", "Service Period rack 26 Apr 2027..25 Jul 2027 270.00")
}

// Made annual, invoiced for the year ahead of time, then put back to
// monthly before the year starts: the year is given back and the month
// billed.
func TestIntervalChangedAndBack(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("support-v1", "support", "100", everyMonth, inAdvance)), From: d("2027-06-01")},
		{Offer: offerOf("acme-v2", feeAt("support-v2", "support", "1000", everyYear, inAdvance)), From: d("2027-06-10")},
		{Offer: offerOf("acme-v3", feeAt("support-v3", "support", "100", everyMonth, inAdvance)), From: d("2027-06-15")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-06-01", "Service Period support 1 Jun 2027..30 Jun 2027 100.00")
	var err error
	if a.services, err = ServicesFromOffers(history[:2], OpenMeterPeriods{}); err != nil {
		t.Fatal(err)
	}
	a.now("2027-07-01", []string{"support"}, "Service Period support 1 Jul 2027..30 Jun 2028 1000.00")
	runOn(t, a, history, "2027-07-01",
		"Service Period support 1 Jul 2027..31 Jul 2027 100.00",
		"Credit Change support 1 Jul 2027..30 Jun 2028 -1000.00")
	runOn(t, a, history, "2027-08-01", "Service Period support 1 Aug 2027..31 Aug 2027 100.00")
}

// In arrears to in advance: the period running bills when it ends, with the
// next one in advance.
func TestArrearsToAdvance(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("support", "support", "100", everyMonth, inArrears)), From: d("2027-05-01")},
		{Offer: offerOf("acme-v2", feeAt("support", "support", "100", everyMonth, inAdvance)), From: d("2027-06-10")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-05-01")
	runOn(t, a, history, "2027-06-01", "Service Period support 1 May 2027..31 May 2027 100.00")
	runOn(t, a, history, "2027-07-01",
		"Service Period support 1 Jun 2027..30 Jun 2027 100.00",
		"Service Period support 1 Jul 2027..31 Jul 2027 100.00")
	runOn(t, a, history, "2027-08-01", "Service Period support 1 Aug 2027..31 Aug 2027 100.00")
}

// In advance to in arrears: an invoice goes by without it, and no period
// bills twice.
func TestAdvanceToArrears(t *testing.T) {
	history := []OfferAt{
		{Offer: offerOf("acme-v1", feeAt("support", "support", "100", everyMonth, inAdvance)), From: d("2027-06-01")},
		{Offer: offerOf("acme-v2", feeAt("support", "support", "100", everyMonth, inArrears)), From: d("2027-06-10")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-06-01", "Service Period support 1 Jun 2027..30 Jun 2027 100.00")
	runOn(t, a, history, "2027-07-01")
	runOn(t, a, history, "2027-08-01", "Service Period support 1 Jul 2027..31 Jul 2027 100.00")
}

// A change that moves a fee's end is followed: later, sooner, or never.
func TestChangingHowLongAFeeRuns(t *testing.T) {
	support := fee("support", "support", "100", 1)
	for name, tc := range map[string]struct {
		changed billingv1alpha1.ServicePricingSnapshot
		// invoiced is how many months from January are billed by December.
		invoiced int
	}{
		"longer":                        {forPeriods(support, 6), 6},
		"no end":                        {support, 12},
		"as it was":                     {forPeriods(support, 4), 4},
		"shorter than it's run already": {forPeriods(support, 1), 2},
		"shorter, but still to run":     {forPeriods(support, 3), 3},
	} {
		t.Run(name, func(t *testing.T) {
			history := []OfferAt{
				{Offer: offerOf("acme-v1", forPeriods(support, 4)), From: d("2027-01-01")},
				{Offer: offerOf("acme-v2", tc.changed), From: d("2027-02-10")},
			}
			if got := monthsInvoiced(t, history); got != tc.invoiced {
				t.Errorf("invoiced %d months, want %d", got, tc.invoiced)
			}
		})
	}
}

// monthsInvoiced runs every invoice of 2027, on the 1st, and counts the
// lines. Every one has to be a month's fee.
func monthsInvoiced(t *testing.T, history []OfferAt) int {
	t.Helper()
	a := &account{t: t, invoiceDay: 1}
	for month := d("2027-01-01"); month.Before(d("2028-01-01")); month = month.AddDate(0, 1, 0) {
		var known []OfferAt
		for _, h := range history {
			if !h.From.After(month) {
				known = append(known, h)
			}
		}
		svcs, err := ServicesFromOffers(known, OpenMeterPeriods{})
		if err != nil {
			t.Fatal(err)
		}
		a.services = svcs
		a.runQuiet(month.Format("2006-01-02"))
	}
	for _, b := range a.billed {
		if b.Amount.Cmp(rat("100")) != 0 {
			t.Errorf("billed %s for %s, want 100 a month", b.Amount.FloatString(2), b.Period)
		}
	}
	return len(a.billed)
}

// A fee charged for three months that's run its course isn't charged again
// when the contract changes around it.
func TestFinishedFeeCarriedOver(t *testing.T) {
	setup, rack := forPeriods(fee("install", "install", "100", 1), 3), fee("rack-v1", "rack", "0", 1)
	history := []OfferAt{
		{Offer: offerOf("acme-v1", setup), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", setup, rack), From: d("2027-06-10")},
		{Offer: offerOf("acme-v3", setup), From: d("2027-08-10")},
	}
	if got := monthsInvoiced(t, history); got != 3 {
		t.Errorf("invoiced %d months, want the 3 it was for", got)
	}
}

// Given more periods after it finished, it runs from the change to its new
// end: the months it was off aren't billed.
func TestFinishedFeeExtended(t *testing.T) {
	support := fee("support", "support", "100", 1)
	history := []OfferAt{
		{Offer: offerOf("acme-v1", forPeriods(support, 3)), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2", forPeriods(support, 8)), From: d("2027-06-01")},
	}
	// January to March, then June to August.
	if got := monthsInvoiced(t, history); got != 6 {
		t.Errorf("invoiced %d months, want 6", got)
	}
}

// A fee dropped by mistake on 10 June and put back on the 12th was never
// off: June is paid, and July renews as usual.
func TestLineBackWithinItsPeriod(t *testing.T) {
	support := fee("support", "support", "100", 1)
	history := []OfferAt{
		{Offer: offerOf("acme-v1", support), From: d("2027-06-01")},
		{Offer: offerOf("acme-v2"), From: d("2027-06-10")},
		{Offer: offerOf("acme-v3", support), From: d("2027-06-12")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-06-01", "Service Period support 1 Jun 2027..30 Jun 2027 100.00")
	runOn(t, a, history, "2027-07-01", "Service Period support 1 Jul 2027..31 Jul 2027 100.00")
}

// A fee that came back, then was invoiced further ahead than the next
// invoice reaches, keeps that period: it's the new service's, though the
// old one with its key has ended.
func TestLineBackInvoicedAhead(t *testing.T) {
	support := fee("support", "support", "100", 1)
	history := []OfferAt{
		{Offer: offerOf("acme-v1", support), From: d("2027-01-01")},
		{Offer: offerOf("acme-v2"), From: d("2027-01-10")},
		{Offer: offerOf("acme-v3", support), From: d("2027-03-01")},
	}
	a := &account{t: t, invoiceDay: 1}
	runOn(t, a, history, "2027-01-01", "Service Period support 1 Jan 2027..31 Jan 2027 100.00")
	runOn(t, a, history, "2027-03-01", "Service Period support 1 Mar 2027..31 Mar 2027 100.00")
	a.now("2027-04-01", []string{"support"}, "Service Period support 1 Apr 2027..30 Apr 2027 100.00")
	a.now("2027-04-01", []string{"support"}, "Service Period support 1 May 2027..31 May 2027 100.00")
	runOn(t, a, history, "2027-04-01")
	runOn(t, a, history, "2027-05-01")
	runOn(t, a, history, "2027-06-01", "Service Period support 1 Jun 2027..30 Jun 2027 100.00")
}
