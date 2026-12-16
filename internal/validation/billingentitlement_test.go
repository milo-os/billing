// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func entitlementTestClient(t *testing.T) client.Client {
	t.Helper()
	offer := &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{Name: "bare-metal-acme"},
		Spec: billingv1alpha1.OfferSpec{
			LaunchStage:     billingv1alpha1.OfferLaunchStageGA,
			ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "setup-fee"}},
		},
	}
	return fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(offer).Build()
}

func contractEntitlement(startsAt *time.Time) *billingv1alpha1.BillingEntitlement {
	be := &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme", UID: "be-acme"},
		Spec: billingv1alpha1.BillingEntitlementSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			OfferRef:          billingv1alpha1.OfferReference{Name: "bare-metal-acme"},
		},
	}
	if startsAt != nil {
		be.Spec.Contract = &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(*startsAt)}
	}
	return be
}

func TestValidateBillingEntitlementCreate_Contract(t *testing.T) {
	now := time.Date(2026, time.March, 20, 15, 4, 5, 0, time.UTC)
	day := func(month time.Month, d int) *time.Time {
		t := time.Date(2026, month, d, 0, 0, 0, 0, time.UTC)
		return &t
	}

	tests := []struct {
		name     string
		startsAt *time.Time
		wantErr  bool
	}{
		{name: "no contract"},
		{name: "starts today", startsAt: day(time.March, 20)},
		{name: "starts next month", startsAt: day(time.April, 18)},
		{name: "starts on the 31st", startsAt: day(time.March, 31)},
		{name: "a year ahead", startsAt: func() *time.Time { t := time.Date(2027, time.March, 20, 0, 0, 0, 0, time.UTC); return &t }()},
		// A contract set after its start is charged from it.
		{name: "started yesterday", startsAt: day(time.March, 19)},
		{name: "backdated a week", startsAt: day(time.March, 13)},
		{name: "backdated 31 days", startsAt: day(time.February, 17)},
		{name: "backdated 32 days", startsAt: day(time.February, 16), wantErr: true},
		{name: "more than a year ahead", startsAt: func() *time.Time { t := time.Date(2027, time.March, 22, 0, 0, 0, 0, time.UTC); return &t }(), wantErr: true},
		{name: "not midnight UTC", startsAt: func() *time.Time { t := time.Date(2026, time.March, 18, 9, 0, 0, 0, time.UTC); return &t }(), wantErr: true},
		{name: "midnight in another zone", startsAt: func() *time.Time {
			t := time.Date(2026, time.March, 18, 0, 0, 0, 0, time.FixedZone("EST", -5*60*60))
			return &t
		}(), wantErr: true},
		{name: "zero start", startsAt: &time.Time{}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateBillingEntitlementCreate(context.Background(), entitlementTestClient(t), contractEntitlement(tt.startsAt), now)
			if (len(errs) > 0) != tt.wantErr {
				t.Errorf("ValidateBillingEntitlementCreate() errors = %v, wantErr %v", errs, tt.wantErr)
			}
		})
	}
}

func TestValidateBillingEntitlementUpdate_Contract(t *testing.T) {
	now := time.Date(2026, time.March, 18, 15, 4, 5, 0, time.UTC)
	march18 := time.Date(2026, time.March, 18, 0, 0, 0, 0, time.UTC)
	march19 := march18.AddDate(0, 0, 1)
	march17 := march18.AddDate(0, 0, -1)
	march19Noon := march19.Add(12 * time.Hour)

	tests := []struct {
		name        string
		old, new    *time.Time
		changeOffer bool
		// oneTime makes the new Offer charge a one-time fee.
		oneTime bool
		// oldRecurring puts the account on an Offer with a recurring fee
		// before the change.
		oldRecurring bool
		wantErr      bool
	}{
		{name: "no contract either side"},
		{name: "contract unchanged", old: &march18, new: &march18},
		{name: "offer changed mid-term", old: &march18, new: &march18, changeOffer: true},
		{name: "contract added, starting today", new: &march18},
		{name: "contract added with a new offer", new: &march19, changeOffer: true},
		{name: "contract added, started yesterday", new: &march17},
		{name: "contract added, backdated 31 days", new: ptrTime(march18.AddDate(0, 0, -31)), changeOffer: true},
		{name: "contract added, backdated 32 days", new: ptrTime(march18.AddDate(0, 0, -32)), changeOffer: true, wantErr: true},
		// The days before today were charged the previous Offer's fees.
		{name: "contract added, started yesterday, from an Offer with a recurring fee", new: &march17, changeOffer: true, oldRecurring: true, wantErr: true},
		{name: "contract added, starting today, from an Offer with a recurring fee", new: &march18, changeOffer: true, oldRecurring: true},
		{name: "contract added, not midnight UTC", new: &march19Noon, wantErr: true},
		{name: "contract removed", old: &march18, wantErr: true},
		{name: "start moved", old: &march18, new: &march19, wantErr: true},
		// A contract that has started stays valid once its day has passed.
		{name: "started contract unchanged", old: &march17, new: &march17},
		// An amendment would charge the one-time fees again.
		{name: "started contract amended with a one-time fee", old: &march17, new: &march17, changeOffer: true, oneTime: true, wantErr: true},
		{name: "contract starting today amended with a one-time fee", old: &march18, new: &march18, changeOffer: true, oneTime: true, wantErr: true},
		{name: "contract not started yet changed to a one-time fee", old: &march19, new: &march19, changeOffer: true, oneTime: true},
		{name: "contract added with a one-time fee", new: &march19, changeOffer: true, oneTime: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := entitlementTestClient(t)
			if tt.changeOffer {
				other := &billingv1alpha1.Offer{
					ObjectMeta: metav1.ObjectMeta{Name: "bare-metal-acme-v2"},
					Spec: billingv1alpha1.OfferSpec{
						LaunchStage: billingv1alpha1.OfferLaunchStageGA,
						ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "monthly-fee",
							Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeRecurring}}},
					},
				}
				if tt.oneTime {
					other.Spec.ServicePricings = append(other.Spec.ServicePricings, billingv1alpha1.ServicePricingSnapshot{
						Name: "setup-fee", Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeOneTime}})
				}
				if err := c.Create(context.Background(), other); err != nil {
					t.Fatal(err)
				}
			}
			oldBE := contractEntitlement(tt.old)
			if tt.oldRecurring {
				monthly := &billingv1alpha1.Offer{
					ObjectMeta: metav1.ObjectMeta{Name: "pro-monthly"},
					Spec: billingv1alpha1.OfferSpec{
						LaunchStage: billingv1alpha1.OfferLaunchStageGA,
						ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "pro-monthly-fee",
							Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeRecurring}}},
					},
				}
				if err := c.Create(context.Background(), monthly); err != nil {
					t.Fatal(err)
				}
				oldBE.Spec.OfferRef.Name = monthly.Name
			}
			newBE := contractEntitlement(tt.new)
			if tt.changeOffer {
				newBE.Spec.OfferRef.Name = "bare-metal-acme-v2"
			}
			errs := ValidateBillingEntitlementUpdate(context.Background(), c, oldBE, newBE, now)
			if (len(errs) > 0) != tt.wantErr {
				t.Errorf("ValidateBillingEntitlementUpdate() errors = %v, wantErr %v", errs, tt.wantErr)
			}
		})
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestValidateBillingEntitlement_ContractBillingDayOfMonth(t *testing.T) {
	now := time.Date(2026, time.March, 18, 15, 4, 5, 0, time.UTC)
	march18 := time.Date(2026, time.March, 18, 0, 0, 0, 0, time.UTC)
	withDay := func(billingDay billingv1alpha1.ContractBillingDay, day int32) *billingv1alpha1.BillingEntitlement {
		be := contractEntitlement(&march18)
		be.Spec.Contract.BillingDay = billingDay
		be.Spec.Contract.BillingDayOfMonth = day
		return be
	}

	tests := []struct {
		name    string
		be      *billingv1alpha1.BillingEntitlement
		wantErr bool
	}{
		{name: "the 1st", be: withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 1)},
		{name: "the 28th", be: withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 28)},
		{name: "the 29th", be: withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 29), wantErr: true},
		{name: "DayOfMonth without a day", be: withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 0), wantErr: true},
		{name: "a day with InvoiceDay", be: withDay(billingv1alpha1.ContractBillingDayInvoiceDay, 15), wantErr: true},
		{name: "a day with the default", be: withDay("", 15), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateBillingEntitlementCreate(context.Background(), entitlementTestClient(t), tt.be, now)
			if (len(errs) > 0) != tt.wantErr {
				t.Errorf("ValidateBillingEntitlementCreate() errors = %v, wantErr %v", errs, tt.wantErr)
			}
		})
	}

	t.Run("day changed", func(t *testing.T) {
		oldBE := withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 1)
		newBE := withDay(billingv1alpha1.ContractBillingDayDayOfMonth, 15)
		if errs := ValidateBillingEntitlementUpdate(context.Background(), entitlementTestClient(t), oldBE, newBE, now); len(errs) == 0 {
			t.Error("ValidateBillingEntitlementUpdate() allowed billingDayOfMonth to change")
		}
	})
}

// A backdated contract can't have a fee whose set number of periods would
// already be over when it's set: a one-month fee from 31 January ends on 28
// February, before 3 March.
func TestValidateBillingEntitlementCreate_BackdatedFeeAlreadyOver(t *testing.T) {
	now := time.Date(2027, time.March, 3, 15, 0, 0, 0, time.UTC)
	offer := func(periods int32) *billingv1alpha1.Offer {
		return &billingv1alpha1.Offer{
			ObjectMeta: metav1.ObjectMeta{Name: "bare-metal-acme"},
			Spec: billingv1alpha1.OfferSpec{
				LaunchStage: billingv1alpha1.OfferLaunchStageGA,
				ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "onboarding", Periods: periods,
					Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly}}},
			},
		}
	}
	jan31 := time.Date(2027, time.January, 31, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		periods int32
		wantErr bool
	}{
		{name: "one month, over on 28 February", periods: 1, wantErr: true},
		{name: "two months, to 31 March", periods: 2},
		{name: "no set number of periods", periods: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(offer(tc.periods)).Build()
			errs := ValidateBillingEntitlementCreate(context.Background(), c, contractEntitlement(&jan31), now)
			if (len(errs) > 0) != tc.wantErr {
				t.Errorf("errors = %v, wantErr %v", errs, tc.wantErr)
			}
		})
	}
}

// The account's current Offer can't be read: the contract is refused until
// it can, rather than risk charging the days before today twice.
func TestValidateBillingEntitlementUpdate_BackdatedOfferUnreadable(t *testing.T) {
	now := time.Date(2026, time.March, 18, 15, 4, 5, 0, time.UTC)
	march17 := time.Date(2026, time.March, 17, 0, 0, 0, 0, time.UTC)
	base := entitlementTestClient(t).(client.WithWatch)
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "pro-monthly" {
				return errors.New("etcd is down")
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	})
	oldBE := contractEntitlement(nil)
	oldBE.Spec.OfferRef.Name = "pro-monthly"
	errs := ValidateBillingEntitlementUpdate(context.Background(), c, oldBE, contractEntitlement(&march17), now)
	if len(errs) == 0 || !strings.Contains(errs.ToAggregate().Error(), "reading the account's current offer") {
		t.Errorf("errors = %v, want the contract refused while the offer can't be read", errs)
	}
}

func TestValidateSwitching(t *testing.T) {
	now := time.Date(2027, time.January, 10, 12, 0, 0, 0, time.UTC)
	switching := func() *billingv1alpha1.BillingEntitlement {
		return &billingv1alpha1.BillingEntitlement{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
				billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation: "2027-01-15",
			}},
			Spec: billingv1alpha1.BillingEntitlementSpec{
				OfferRef: billingv1alpha1.OfferReference{Name: "acme-v1"},
				Contract: &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(time.Date(2026, time.June, 15, 0, 0, 0, 0, time.UTC))},
			},
		}
	}

	newOffer := switching()
	newOffer.Spec.OfferRef.Name = "acme-v2"
	if errs := validateSwitching(switching(), newOffer, now); len(errs) != 1 || errs[0].Field != "spec.offerRef" {
		t.Errorf("an Offer change before the switch date: %v, want refused", errs)
	}

	newContract := switching()
	newContract.Spec.Contract.Term = &billingv1alpha1.ContractTerm{Months: 12}
	if errs := validateSwitching(switching(), newContract, now); len(errs) != 1 || errs[0].Field != "spec.contract" {
		t.Errorf("a contract change before the switch date: %v, want refused", errs)
	}

	if errs := validateSwitching(switching(), newOffer, time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)); len(errs) != 0 {
		t.Errorf("an Offer change on the switch date: %v, want allowed", errs)
	}

	notSwitched := switching()
	notSwitched.Annotations = nil
	if errs := validateSwitching(notSwitched, newOffer, now); len(errs) != 0 {
		t.Errorf("an Offer change on an account that hasn't switched: %v, want allowed", errs)
	}

	own := switching()
	own.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation] = "2026-12-15"
	if errs := validateSwitching(own, newOffer, now); len(errs) != 0 {
		t.Errorf("an Offer change on an account billing has invoiced from the start: %v, want allowed", errs)
	}

	invoiceDay := switching()
	invoiceDay.Spec.InvoiceDay = 15
	if errs := validateSwitching(switching(), invoiceDay, now); len(errs) != 0 {
		t.Errorf("another change before the switch date: %v, want allowed", errs)
	}
}
