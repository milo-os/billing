// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// fee is a fixed-fee entry of a published Offer's servicePricings.
func fee(name, displayName string, chargeType billingv1alpha1.ChargeType, amount string) billingv1alpha1.ServicePricingSnapshot {
	s := billingv1alpha1.ServicePricingSnapshot{
		Name: name,
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  chargeType,
			ServiceRef:  "compute.datumapis.com",
			Currency:    "USD",
			DisplayName: displayName,
			Amount:      amount,
		},
	}
	switch chargeType {
	case billingv1alpha1.ChargeTypeOneTime:
		s.Spec.Trigger = billingv1alpha1.ChargeTriggerBillingAccountActivation
	case billingv1alpha1.ChargeTypeRecurring:
		s.Spec.Interval = billingv1alpha1.ChargeIntervalMonthly
	}
	return s
}

func contractEntitlement(offer string, startsAt time.Time) *billingv1alpha1.BillingEntitlement {
	be := entitlement("acme", offer)
	be.Spec.Contract = &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(startsAt)}
	return be
}

func reconcileAccountContract(t *testing.T, objs ...client.Object) *billingv1alpha1.BillingAccountContract {
	t.Helper()
	cl := fake.NewClientBuilder().
		WithScheme(setupTestScheme(t)).
		WithObjects(objs...).
		WithIndex(&billingv1alpha1.BillingEntitlement{}, BillingEntitlementBillingAccountRefField, func(obj client.Object) []string {
			return []string{obj.(*billingv1alpha1.BillingEntitlement).Spec.BillingAccountRef.Name}
		}).
		Build()

	account := &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme"},
		Status: billingv1alpha1.BillingAccountStatus{
			// A stale value the reconcile must replace or clear.
			Contract: &billingv1alpha1.BillingAccountContract{BillingDayOfMonth: 9},
		},
	}
	r := &BillingAccountReconciler{client: cl}
	if _, err := r.reconcileEntitlementSummary(context.Background(), account, time.Now()); err != nil {
		t.Fatalf("reconcileEntitlementSummary: %v", err)
	}
	return account.Status.Contract
}

func TestAccountContract(t *testing.T) {
	startsAt := time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC)
	contractOffer := publishedOffer("acme-contract", billingv1alpha1.OfferLaunchStageGA,
		fee("acme-setup", "Setup fee", billingv1alpha1.ChargeTypeOneTime, "5000.00"),
		fee("acme-monthly", "Monthly fee", billingv1alpha1.ChargeTypeRecurring, "2400.00"),
		snapshot("alb-requests", "ALB Requests", -1),
	)

	crossConnects := fee("cross-connect-300", "Cross connect", billingv1alpha1.ChargeTypeRecurring, "300.00")
	crossConnects.Spec.ServiceRef = ""
	crossConnects.Spec.PricingUnit = "port"
	crossConnects.Spec.SKU = "DC-XC-01"
	crossConnects.Quantity = 4
	crossConnects.BillingTiming = billingv1alpha1.BillingTimingInArrears

	support := fee("support-annual", "Premium support", billingv1alpha1.ChargeTypeRecurring, "1200.00")
	support.Spec.Interval = billingv1alpha1.ChargeIntervalAnnual
	support.Periods = 3
	setup := fee("acme-setup", "Setup fee", billingv1alpha1.ChargeTypeOneTime, "5000.00")
	endsAt := metav1.NewTime(time.Date(2029, time.April, 18, 0, 0, 0, 0, time.UTC))

	install := &billingv1alpha1.ServicePeriod{Start: "2026-05-02", End: "2026-05-02"}
	cageSetup := fee("cage-setup", "Cage setup", billingv1alpha1.ChargeTypeOneTime, "5000.00")
	cageSetup.Spec.Description = "Building and cabling a cage"
	cageSetup.ServicePeriod = install

	tests := []struct {
		name        string
		entitlement *billingv1alpha1.BillingEntitlement
		offer       *billingv1alpha1.Offer
		want        *billingv1alpha1.BillingAccountContract
	}{
		{name: "no entitlement", offer: contractOffer},
		{name: "no contract", entitlement: entitlement("acme", "acme-contract"), offer: contractOffer},
		{name: "offer not published", entitlement: contractEntitlement("acme-contract", startsAt)},
		{
			name:        "fees and usage",
			entitlement: contractEntitlement("acme-contract", startsAt),
			offer:       contractOffer,
			want: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(startsAt),
				BillingDayOfMonth: 18,
				BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
				Fees: []billingv1alpha1.BillingAccountContractFee{
					{Name: "acme-setup", DisplayName: "Setup fee", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "5000.00", Quantity: 1, Currency: "USD"},
					{Name: "acme-monthly", DisplayName: "Monthly fee", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "2400.00", Quantity: 1, Currency: "USD", Interval: billingv1alpha1.ChargeIntervalMonthly, BillingTiming: billingv1alpha1.BillingTimingInAdvance},
				},
				UsageBilled: true,
			},
		},
		{
			name:        "fixed fees only, billed on the 31st",
			entitlement: contractEntitlement("acme-fixed", time.Date(2026, time.March, 31, 0, 0, 0, 0, time.UTC)),
			offer: publishedOffer("acme-fixed", billingv1alpha1.OfferLaunchStageGA,
				fee("acme-monthly", "Monthly fee", billingv1alpha1.ChargeTypeRecurring, "900"),
			),
			want: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(time.Date(2026, time.March, 31, 0, 0, 0, 0, time.UTC)),
				BillingDayOfMonth: 31,
				BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
				Fees: []billingv1alpha1.BillingAccountContractFee{
					{Name: "acme-monthly", DisplayName: "Monthly fee", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "900", Quantity: 1, Currency: "USD", Interval: billingv1alpha1.ChargeIntervalMonthly, BillingTiming: billingv1alpha1.BillingTimingInAdvance},
				},
			},
		},
		{
			// Recurring fees published before billingTiming existed were
			// billed in advance, and still are.
			name:        "fee without a service, with quantity, unit, SKU and timing",
			entitlement: contractEntitlement("acme-ports", startsAt),
			offer:       publishedOffer("acme-ports", billingv1alpha1.OfferLaunchStageGA, crossConnects),
			want: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(startsAt),
				BillingDayOfMonth: 18,
				BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
				Fees: []billingv1alpha1.BillingAccountContractFee{
					{Name: "cross-connect-300", DisplayName: "Cross connect", SKU: "DC-XC-01", ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "300.00", Quantity: 4, PricingUnit: "port", Currency: "USD", Interval: billingv1alpha1.ChargeIntervalMonthly, BillingTiming: billingv1alpha1.BillingTimingInArrears},
				},
			},
		},
		{
			name:        "fee with periods ends after its last one",
			entitlement: contractEntitlement("acme-term", startsAt),
			offer:       publishedOffer("acme-term", billingv1alpha1.OfferLaunchStageGA, setup, support),
			want: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(startsAt),
				BillingDayOfMonth: 18,
				BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
				Fees: []billingv1alpha1.BillingAccountContractFee{
					{Name: "acme-setup", DisplayName: "Setup fee", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "5000.00", Quantity: 1, Currency: "USD"},
					{Name: "support-annual", DisplayName: "Premium support", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "1200.00", Quantity: 1, Currency: "USD", Interval: billingv1alpha1.ChargeIntervalAnnual, BillingTiming: billingv1alpha1.BillingTimingInAdvance, Periods: 3, EndsAt: &endsAt},
				},
			},
		},
		{
			name:        "one-time fee with a supply date",
			entitlement: contractEntitlement("acme-install", startsAt),
			offer:       publishedOffer("acme-install", billingv1alpha1.OfferLaunchStageGA, cageSetup),
			want: &billingv1alpha1.BillingAccountContract{
				StartsAt:          metav1.NewTime(startsAt),
				BillingDayOfMonth: 18,
				BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
				Fees: []billingv1alpha1.BillingAccountContractFee{
					{Name: "cage-setup", DisplayName: "Cage setup", Description: "Building and cabling a cage", ServiceRef: "compute.datumapis.com",
						ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "5000.00", Quantity: 1, Currency: "USD", ServicePeriod: install},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := accountContract(tt.entitlement, tt.offer, 1, time.Now()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("accountContract() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A fee is published with its pricing's tax, as its own copy: the tax code
// for what it sells, or that it's never taxed. A fee whose pricing says
// nothing has none, and the billing profile's default applies.
func TestAccountContract_FeeTax(t *testing.T) {
	startsAt := time.Date(2026, time.May, 18, 0, 0, 0, 0, time.UTC)
	coded := fee("colo-cabinet", "Cabinet", billingv1alpha1.ChargeTypeRecurring, "1200.00")
	coded.Spec.Tax = &billingv1alpha1.PricingTax{Code: "txcd_10103001"}
	untaxed := fee("deposit", "Deposit", billingv1alpha1.ChargeTypeOneTime, "500.00")
	no := false
	untaxed.Spec.Tax = &billingv1alpha1.PricingTax{Taxable: &no}
	plain := fee("support", "Support", billingv1alpha1.ChargeTypeRecurring, "300.00")
	offer := publishedOffer("acme-tax", billingv1alpha1.OfferLaunchStageGA, coded, untaxed, plain)

	got := accountContract(contractEntitlement("acme-tax", startsAt), offer, 1, time.Now())
	if got == nil || len(got.Fees) != 3 {
		t.Fatalf("accountContract() = %+v, want three fees", got)
	}
	if tax := got.Fees[0].Tax; tax == nil || tax.Code != "txcd_10103001" || !tax.IsTaxable() {
		t.Errorf("coded fee tax = %+v, want the pricing's code", tax)
	}
	if tax := got.Fees[1].Tax; tax == nil || tax.IsTaxable() {
		t.Errorf("untaxed fee tax = %+v, want not taxable", tax)
	}
	if got.Fees[2].Tax != nil {
		t.Errorf("fee without tax on its pricing = %+v, want none", got.Fees[2].Tax)
	}
	if got.Fees[0].Tax == offer.Spec.ServicePricings[0].Spec.Tax {
		t.Error("the fee shares its tax with the Offer's snapshot, want a copy")
	}
}

func TestReconcileContract(t *testing.T) {
	startsAt := time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC)

	got := reconcileAccountContract(t,
		contractEntitlement("acme-contract", startsAt),
		publishedOffer("acme-contract", billingv1alpha1.OfferLaunchStageGA,
			fee("acme-monthly", "Monthly fee", billingv1alpha1.ChargeTypeRecurring, "2400.00"),
		),
	)
	if got == nil || !got.StartsAt.Time.Equal(startsAt) || got.BillingDayOfMonth != 18 || len(got.Fees) != 1 {
		t.Errorf("contract = %+v, want the entitlement's contract with its monthly fee", got)
	}

	// Without a contract, a stale one is cleared.
	if got := reconcileAccountContract(t,
		entitlement("acme", "payg"),
		publishedOffer("payg", billingv1alpha1.OfferLaunchStageGA, snapshot("alb-requests", "ALB Requests", -1)),
	); got != nil {
		t.Errorf("contract = %+v, want none", got)
	}
}

// A contract billed on the invoice day bills on the account's day, and a fee
// with periods counts them from its first billing date, after the prorated
// first period.
func TestAccountContract_BilledOnInvoiceDay(t *testing.T) {
	startsAt := time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC)
	monthly := fee("ports", "Cross connect", billingv1alpha1.ChargeTypeRecurring, "300.00")
	monthly.Periods = 12
	annual := fee("support-annual", "Premium support", billingv1alpha1.ChargeTypeRecurring, "1200.00")
	annual.Spec.Interval = billingv1alpha1.ChargeIntervalAnnual
	annual.Periods = 3
	be := contractEntitlement("acme-term", startsAt)
	be.Spec.Contract.BillingDay = billingv1alpha1.ContractBillingDayInvoiceDay

	got := accountContract(be, publishedOffer("acme-term", billingv1alpha1.OfferLaunchStageGA, monthly, annual), 5, time.Now())
	if got == nil || got.BillingDayOfMonth != 5 {
		t.Fatalf("billing day = %+v, want the invoice day, 5", got)
	}
	if got.BillingDay != billingv1alpha1.ContractBillingDayInvoiceDay {
		t.Errorf("billingDay = %q, want InvoiceDay so customers can tell the first period is prorated", got.BillingDay)
	}
	for i, want := range []time.Time{
		time.Date(2027, time.May, 5, 0, 0, 0, 0, time.UTC),     // 18 April to 5 May, then 12 months
		time.Date(2030, time.January, 5, 0, 0, 0, 0, time.UTC), // to 5 January 2027, then 3 years
	} {
		if end := got.Fees[i].EndsAt; end == nil || !end.Time.Equal(want) {
			t.Errorf("fee %s ends %v, want %v", got.Fees[i].Name, end, want)
		}
	}
}

// A contract billed on a day of its own bills on that day, whatever the
// account's invoice day, and counts a fee's periods from its first billing
// date.
func TestAccountContract_BilledOnDayOfMonth(t *testing.T) {
	startsAt := time.Date(2026, time.December, 3, 0, 0, 0, 0, time.UTC)
	monthly := fee("ports", "Cross connect", billingv1alpha1.ChargeTypeRecurring, "300.00")
	monthly.Periods = 12
	be := contractEntitlement("acme-day", startsAt)
	be.Spec.Contract.BillingDay = billingv1alpha1.ContractBillingDayDayOfMonth
	be.Spec.Contract.BillingDayOfMonth = 15

	got := accountContract(be, publishedOffer("acme-day", billingv1alpha1.OfferLaunchStageGA, monthly), 1, time.Now())
	if got == nil || got.BillingDayOfMonth != 15 || got.BillingDay != billingv1alpha1.ContractBillingDayDayOfMonth {
		t.Fatalf("contract = %+v, want billed on its own day, the 15th", got)
	}
	// 3 to 15 December, then 12 months.
	if end, want := got.Fees[0].EndsAt, time.Date(2027, time.December, 15, 0, 0, 0, 0, time.UTC); end == nil || !end.Time.Equal(want) {
		t.Errorf("fee ends %v, want %v", end, want)
	}
}
