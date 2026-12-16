// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func newDraftOffer(name string) *billingv1alpha1.Offer {
	return &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Annotations: map[string]string{
				billingv1alpha1.DisplayNameAnnotation: "Test Offer",
			},
		},
		Spec: billingv1alpha1.OfferSpec{
			ChargeTypes: []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeUsage},
			LaunchStage: billingv1alpha1.OfferLaunchStageDraft,
			ServicePricingRefs: []billingv1alpha1.ServicePricingRef{
				{Name: "cpu-allocated"},
			},
		},
	}
}

func sampleSnapshot() []billingv1alpha1.ServicePricingSnapshot {
	return []billingv1alpha1.ServicePricingSnapshot{
		{
			Name: "cpu-allocated",
			Spec: billingv1alpha1.ServicePricingSpec{
				ChargeType:  billingv1alpha1.ChargeTypeUsage,
				ServiceRef:  "compute.datumapis.com",
				Currency:    "USD",
				Metric:      "compute.datumapis.com/instance/cpu-allocated",
				PricingUnit: "vcpu",
				Rates:       []billingv1alpha1.PricingRate{{Flat: "0.05"}},
			},
		},
	}
}

func TestValidateOfferUpdate_GAImmutability(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer
		wantErrs int
	}{
		{
			name: "display-name change ok while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Annotations[billingv1alpha1.DisplayNameAnnotation] = "Renamed Offer"
				return c
			},
			wantErrs: 0,
		},
		{
			name: "resourceVersion noise ok while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.ResourceVersion = "999"
				c.Generation = 7
				return c
			},
			wantErrs: 0,
		},
		{
			name: "spec chargeTypes change rejected while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Spec.ChargeTypes = []billingv1alpha1.ChargeType{
					billingv1alpha1.ChargeTypeUsage,
					billingv1alpha1.ChargeTypeOneTime,
				}
				return c
			},
			wantErrs: 1,
		},
		{
			name: "servicePricingRefs change rejected while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Spec.ServicePricingRefs = append(c.Spec.ServicePricingRefs,
					billingv1alpha1.ServicePricingRef{Name: "other"})
				return c
			},
			wantErrs: 1,
		},
		{
			name: "GA to Draft rejected",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageDraft
				return c
			},
			wantErrs: 1,
		},
		{
			name: "other annotation change rejected while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Annotations["custom.io/note"] = "nope"
				return c
			},
			wantErrs: 1,
		},
		{
			name: "spec discount change rejected while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Spec.Discount = &billingv1alpha1.Discount{Percentage: 50}
				return c
			},
			wantErrs: 1,
		},
		{
			name: "snapshot discount change rejected while GA",
			mutate: func(old *billingv1alpha1.Offer) *billingv1alpha1.Offer {
				c := old.DeepCopy()
				c.Spec.ServicePricings[0].Discount = &billingv1alpha1.Discount{Percentage: 99}
				return c
			},
			wantErrs: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			old := newDraftOffer("pro-v1")
			old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
			old.Spec.ServicePricings = sampleSnapshot()
			newOffer := tc.mutate(old)
			errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{})
			if len(errs) != tc.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tc.wantErrs, errs)
			}
		})
	}
}

func TestValidateOfferUpdate_PublishTransitions(t *testing.T) {
	t.Run("draft to GA with empty snapshot ok", func(t *testing.T) {
		old := newDraftOffer("pro-v1")
		newOffer := old.DeepCopy()
		newOffer.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{})
		if len(errs) != 0 {
			t.Errorf("expected no errors for Draft→GA, got: %v", errs)
		}
	})

	t.Run("draft to GA with client snapshot rejected", func(t *testing.T) {
		old := newDraftOffer("pro-v1")
		newOffer := old.DeepCopy()
		newOffer.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		newOffer.Spec.ServicePricings = sampleSnapshot()
		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{})
		if len(errs) == 0 {
			t.Fatal("expected error when client injects servicePricings on Draft→GA")
		}
	})

	t.Run("controller snapshot fill ok when allowed", func(t *testing.T) {
		old := newDraftOffer("pro-v1")
		old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		newOffer := old.DeepCopy()
		newOffer.Spec.ServicePricings = sampleSnapshot()
		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
		if len(errs) != 0 {
			t.Errorf("expected no errors for allowed snapshot fill, got: %v", errs)
		}
	})

	t.Run("controller snapshot fill rejected without allow", func(t *testing.T) {
		old := newDraftOffer("pro-v1")
		old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		newOffer := old.DeepCopy()
		newOffer.Spec.ServicePricings = sampleSnapshot()
		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{})
		if len(errs) == 0 {
			t.Fatal("expected error when client writes servicePricings without AllowSnapshotWrite")
		}
	})
}

func TestValidateOfferCreate_RejectsClientSnapshot(t *testing.T) {
	offer := newDraftOffer("pro-v1")
	offer.Spec.ServicePricings = sampleSnapshot()
	errs := ValidateOfferCreate(offer)
	if len(errs) == 0 {
		t.Fatal("expected error when create includes servicePricings")
	}
}

func TestValidateOfferCreate_GARequiresRefs(t *testing.T) {
	offer := newDraftOffer("pro-v1")
	offer.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	offer.Spec.ServicePricingRefs = nil
	errs := ValidateOfferCreate(offer)
	if len(errs) == 0 {
		t.Fatal("expected error when GA create has no servicePricingRefs")
	}
}

func TestValidateOfferCreate_ChargeTypesCoverSnapshot(t *testing.T) {
	// Create path forbids client snapshots entirely, so charge-type coverage
	// of a snapshot is exercised on the controller-allowed update path.
	old := newDraftOffer("pro-v1")
	old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	newOffer := old.DeepCopy()
	newOffer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{
		{
			Name: "setup-fee",
			Spec: billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeOneTime,
				ServiceRef: "compute.datumapis.com",
				Currency:   "USD",
				Amount:     "10",
				Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
			},
		},
	}

	errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
	if len(errs) == 0 {
		t.Fatal("expected error when chargeTypes missing OneTime from snapshot")
	}
}

func TestOfferIsAssignable(t *testing.T) {
	draft := newDraftOffer("pro-v1")
	if OfferIsAssignable(draft) {
		t.Fatal("draft should not be assignable")
	}
	gaEmpty := draft.DeepCopy()
	gaEmpty.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	if OfferIsAssignable(gaEmpty) {
		t.Fatal("GA without snapshot should not be assignable")
	}
	gaReady := gaEmpty.DeepCopy()
	gaReady.Spec.ServicePricings = sampleSnapshot()
	if !OfferIsAssignable(gaReady) {
		t.Fatal("GA with snapshot should be assignable")
	}
}

func TestValidateOffer_Discounts(t *testing.T) {
	t.Run("valid offer-level discount", func(t *testing.T) {
		offer := newDraftOffer("valid-disc")
		offer.Spec.Discount = &billingv1alpha1.Discount{Percentage: 20}
		errs := ValidateOfferCreate(offer)
		if len(errs) > 0 {
			t.Fatalf("expected no errors, got: %v", errs)
		}
	})

	t.Run("rejects discount percentage out of range", func(t *testing.T) {
		offer := newDraftOffer("invalid-perc")
		offer.Spec.Discount = &billingv1alpha1.Discount{Percentage: 150}
		errs := ValidateOfferCreate(offer)
		if len(errs) != 1 {
			t.Fatalf("expected 1 error for percentage > 100, got: %v", errs)
		}

		offer.Spec.Discount.Percentage = -5
		errs = ValidateOfferCreate(offer)
		if len(errs) != 1 {
			t.Fatalf("expected 1 error for percentage < 0, got: %v", errs)
		}
	})

	t.Run("allows offer discount on non-Usage chargeTypes", func(t *testing.T) {
		offer := newDraftOffer("one-time-offer")
		offer.Spec.ChargeTypes = []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeOneTime}
		offer.Spec.Discount = &billingv1alpha1.Discount{Percentage: 50}
		errs := ValidateOfferCreate(offer)
		if len(errs) > 0 {
			t.Fatalf("expected no errors for discount on OneTime offer, got: %v", errs)
		}
	})

	t.Run("valid ref discount override", func(t *testing.T) {
		offer := newDraftOffer("ref-disc")
		offer.Spec.ServicePricingRefs[0].Discount = &billingv1alpha1.Discount{Percentage: 100}
		errs := ValidateOfferCreate(offer)
		if len(errs) > 0 {
			t.Fatalf("expected no errors, got: %v", errs)
		}
	})

	t.Run("rejects ref discount percentage out of range", func(t *testing.T) {
		offer := newDraftOffer("ref-disc-invalid")
		offer.Spec.ServicePricingRefs[0].Discount = &billingv1alpha1.Discount{Percentage: 101}
		errs := ValidateOfferCreate(offer)
		if len(errs) != 1 {
			t.Fatalf("expected 1 error, got: %v", errs)
		}
	})

	t.Run("valid snapshot discount on OneTime charge", func(t *testing.T) {
		old := newDraftOffer("pro-v1")
		old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		old.Spec.ChargeTypes = []billingv1alpha1.ChargeType{
			billingv1alpha1.ChargeTypeUsage,
			billingv1alpha1.ChargeTypeOneTime,
		}
		newOffer := old.DeepCopy()
		newOffer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{
			{
				Name: "setup-fee",
				Discount: &billingv1alpha1.Discount{
					Percentage: 50,
				},
				Spec: billingv1alpha1.ServicePricingSpec{
					ChargeType: billingv1alpha1.ChargeTypeOneTime,
					ServiceRef: "compute.datumapis.com",
					Currency:   "USD",
					Amount:     "10",
					Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
				},
			},
		}

		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
		if len(errs) > 0 {
			t.Fatalf("expected no error for valid snapshot discount on OneTime charge, got: %v", errs)
		}
	})
}

func cpuPricing(name, flat string) *billingv1alpha1.ServicePricing {
	return &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  billingv1alpha1.ChargeTypeUsage,
			ServiceRef:  "compute.datumapis.com",
			Currency:    "USD",
			Metric:      "compute.datumapis.com/instance/cpu-allocated",
			PricingUnit: "vcpu",
			Rates:       []billingv1alpha1.PricingRate{{Flat: flat}},
		},
	}
}

func TestValidateOfferServicePricingRefs(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(
		cpuPricing("compute-cpu-allocated-v1", "0.025"),
		cpuPricing("compute-cpu-allocated-pro-v1", "0.020"),
	).Build()

	t.Run("one price per meter ok", func(t *testing.T) {
		offer := newDraftOffer("compute-pro-v1")
		offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
			{Name: "compute-cpu-allocated-pro-v1"},
			{Name: "not-applied-yet"},
		}
		if errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom); len(errs) != 0 {
			t.Errorf("unexpected errors: %v", errs)
		}
	})

	t.Run("two prices on one meter rejected", func(t *testing.T) {
		offer := newDraftOffer("compute-pro-v1")
		offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
			{Name: "compute-cpu-allocated-v1"},
			{Name: "compute-cpu-allocated-pro-v1"},
		}
		if errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom); len(errs) != 1 {
			t.Errorf("got %d errors, want 1: %v", len(errs), errs)
		}
	})

	t.Run("quantity on a Usage pricing rejected", func(t *testing.T) {
		offer := newDraftOffer("compute-pro-v1")
		offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
			{Name: "compute-cpu-allocated-v1", Quantity: 2},
		}
		errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom)
		if len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[0].quantity" {
			t.Errorf("want one error on quantity, got %v", errs)
		}
	})

	t.Run("billingTiming on a Usage pricing rejected", func(t *testing.T) {
		offer := newDraftOffer("compute-pro-v1")
		offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
			{Name: "compute-cpu-allocated-v1", BillingTiming: billingv1alpha1.BillingTimingInArrears},
		}
		errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom)
		if len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[0].billingTiming" {
			t.Errorf("want one error on billingTiming, got %v", errs)
		}
	})
	t.Run("periods on a Usage pricing rejected", func(t *testing.T) {
		offer := newDraftOffer("compute-pro-v1")
		offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
			{Name: "compute-cpu-allocated-v1", Periods: 12},
		}
		errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom)
		if len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[0].periods" {
			t.Errorf("want one error on periods, got %v", errs)
		}
	})
}

func TestValidateOfferServicePricingRefs_BillingTimingOnFees(t *testing.T) {
	monthly := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "rack-space-1000", Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Currency:   "USD",
			Amount:     "1000.00",
			Interval:   billingv1alpha1.ChargeIntervalMonthly,
		},
	}
	setup := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "setup-1500", Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime,
			Currency:   "USD",
			Amount:     "1500.00",
			Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
		},
	}
	cl := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(monthly, setup).Build()

	offer := newDraftOffer("contract")
	offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
		{Name: "rack-space-1000", BillingTiming: billingv1alpha1.BillingTimingInAdvance},
		{Name: "setup-1500", BillingTiming: billingv1alpha1.BillingTimingInAdvance},
	}
	errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom)
	if len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[1].billingTiming" {
		t.Errorf("want one error on the one-time fee's billingTiming, got %v", errs)
	}
}

func TestValidateOfferUpdate_SnapshotBillingTimingNotRecurring(t *testing.T) {
	old := newDraftOffer("compute-pro-v1")
	old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	newOffer := old.DeepCopy()
	sp := cpuPricing("compute-cpu-allocated-v1", "0.025")
	newOffer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{
		{Name: sp.Name, BillingTiming: billingv1alpha1.BillingTimingInAdvance, Spec: sp.Spec},
	}

	errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
	if len(errs) != 1 || errs[0].Field != "spec.servicePricings[0].billingTiming" {
		t.Errorf("want one error on billingTiming, got %v", errs)
	}
}

func TestSnapshotBillingTiming(t *testing.T) {
	recurring := billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeRecurring}
	tests := []struct {
		name string
		snap billingv1alpha1.ServicePricingSnapshot
		want billingv1alpha1.BillingTiming
	}{
		{"recurring from before billingTiming", billingv1alpha1.ServicePricingSnapshot{Spec: recurring}, billingv1alpha1.BillingTimingInAdvance},
		{"recurring in arrears", billingv1alpha1.ServicePricingSnapshot{Spec: recurring, BillingTiming: billingv1alpha1.BillingTimingInArrears}, billingv1alpha1.BillingTimingInArrears},
		{"one-time", billingv1alpha1.ServicePricingSnapshot{Spec: billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeOneTime}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SnapshotBillingTiming(tt.snap); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateOfferUpdate_SnapshotQuantityOnUsage(t *testing.T) {
	old := newDraftOffer("compute-pro-v1")
	old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	newOffer := old.DeepCopy()
	sp := cpuPricing("compute-cpu-allocated-v1", "0.025")
	newOffer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{
		{Name: sp.Name, Quantity: 3, Spec: sp.Spec},
	}

	errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
	if len(errs) != 1 || errs[0].Field != "spec.servicePricings[0].quantity" {
		t.Errorf("want one error on quantity, got %v", errs)
	}
}

func TestValidateOfferUpdate_SnapshotPeriodsNotRecurring(t *testing.T) {
	old := newDraftOffer("compute-pro-v1")
	old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	newOffer := old.DeepCopy()
	sp := cpuPricing("compute-cpu-allocated-v1", "0.025")
	newOffer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{
		{Name: sp.Name, Periods: 12, Spec: sp.Spec},
	}

	errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
	if len(errs) != 1 || errs[0].Field != "spec.servicePricings[0].periods" {
		t.Errorf("want one error on periods, got %v", errs)
	}
}

func TestFeeEndsAt(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	tests := []struct {
		name     string
		startsAt time.Time
		interval billingv1alpha1.ChargeInterval
		periods  int32
		want     time.Time
	}{
		{"no end", day(2026, time.April, 18), billingv1alpha1.ChargeIntervalMonthly, 0, time.Time{}},
		{"36 monthly", day(2026, time.April, 18), billingv1alpha1.ChargeIntervalMonthly, 36, day(2029, time.April, 18)},
		{"unset interval is monthly", day(2026, time.April, 18), "", 2, day(2026, time.June, 18)},
		{"4 quarterly", day(2026, time.April, 18), billingv1alpha1.ChargeIntervalQuarterly, 4, day(2027, time.April, 18)},
		{"3 annual", day(2026, time.April, 18), billingv1alpha1.ChargeIntervalAnnual, 3, day(2029, time.April, 18)},
		{"31st into a short month", day(2026, time.January, 31), billingv1alpha1.ChargeIntervalMonthly, 1, day(2026, time.February, 28)},
		{"29 February into a non-leap year", day(2028, time.February, 29), billingv1alpha1.ChargeIntervalAnnual, 1, day(2029, time.February, 28)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FeeEndsAt(tt.startsAt, tt.interval, tt.periods); !got.Equal(tt.want) {
				t.Errorf("FeeEndsAt() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNextBillingDate(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	tests := []struct {
		name       string
		t          time.Time
		invoiceDay int32
		interval   billingv1alpha1.ChargeInterval
		want       time.Time
	}{
		{"monthly, mid-month", day(2026, time.November, 15), 1, billingv1alpha1.ChargeIntervalMonthly, day(2026, time.December, 1)},
		{"monthly, on the day", day(2026, time.November, 1), 1, billingv1alpha1.ChargeIntervalMonthly, day(2026, time.November, 1)},
		{"monthly, before a later invoice day", day(2026, time.November, 3), 10, billingv1alpha1.ChargeIntervalMonthly, day(2026, time.November, 10)},
		{"monthly, across a year", day(2026, time.December, 15), 1, "", day(2027, time.January, 1)},
		{"quarterly", day(2026, time.November, 15), 1, billingv1alpha1.ChargeIntervalQuarterly, day(2027, time.January, 1)},
		{"quarterly, on a quarter", day(2026, time.April, 1), 1, billingv1alpha1.ChargeIntervalQuarterly, day(2026, time.April, 1)},
		{"annual", day(2026, time.February, 15), 5, billingv1alpha1.ChargeIntervalAnnual, day(2027, time.January, 5)},
		{"annual, before the day in January", day(2026, time.January, 2), 5, billingv1alpha1.ChargeIntervalAnnual, day(2026, time.January, 5)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NextBillingDate(tt.t, tt.invoiceDay, tt.interval); !got.Equal(tt.want) {
				t.Errorf("NextBillingDate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContractFeeEndsAt(t *testing.T) {
	startsAt := metav1.NewTime(time.Date(2026, time.November, 15, 0, 0, 0, 0, time.UTC))
	onStart := &billingv1alpha1.BillingContract{StartsAt: startsAt}
	onInvoiceDay := &billingv1alpha1.BillingContract{StartsAt: startsAt, BillingDay: billingv1alpha1.ContractBillingDayInvoiceDay}

	if got, want := ContractFeeEndsAt(onStart, 1, billingv1alpha1.ChargeIntervalMonthly, 12),
		time.Date(2027, time.November, 15, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("billed on its start: ends %v, want %v", got, want)
	}
	// 15 November to 1 December is prorated, then 12 whole months.
	if got, want := ContractFeeEndsAt(onInvoiceDay, 1, billingv1alpha1.ChargeIntervalMonthly, 12),
		time.Date(2027, time.December, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("billed on the invoice day: ends %v, want %v", got, want)
	}
	// Billed on the 10th, whatever the account's invoice day: 15 November
	// to 10 December is prorated, then 12 whole months.
	onTenth := &billingv1alpha1.BillingContract{StartsAt: startsAt,
		BillingDay: billingv1alpha1.ContractBillingDayDayOfMonth, BillingDayOfMonth: 10}
	if got, want := ContractFeeEndsAt(onTenth, 1, billingv1alpha1.ChargeIntervalMonthly, 12),
		time.Date(2027, time.December, 10, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("billed on the 10th: ends %v, want %v", got, want)
	}
	// A quarterly fee's first period runs to the next quarter's 10th.
	if got, want := ContractFeeEndsAt(onTenth, 1, billingv1alpha1.ChargeIntervalQuarterly, 4),
		time.Date(2028, time.January, 10, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("quarterly, billed on the 10th: ends %v, want %v", got, want)
	}
	if got := ContractFeeEndsAt(onInvoiceDay, 1, billingv1alpha1.ChargeIntervalMonthly, 0); !got.IsZero() {
		t.Errorf("no periods: ends %v, want no end", got)
	}
}

func TestSnapshotQuantity(t *testing.T) {
	if got := SnapshotQuantity(billingv1alpha1.ServicePricingSnapshot{}); got != 1 {
		t.Errorf("unset quantity: got %d, want 1", got)
	}
	if got := SnapshotQuantity(billingv1alpha1.ServicePricingSnapshot{Quantity: 4}); got != 4 {
		t.Errorf("got %d, want 4", got)
	}
}

func TestValidateOfferUpdate_SnapshotPricesMeterOnce(t *testing.T) {
	old := newDraftOffer("compute-pro-v1")
	old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	newOffer := old.DeepCopy()
	for _, sp := range []*billingv1alpha1.ServicePricing{
		cpuPricing("compute-cpu-allocated-v1", "0.025"),
		cpuPricing("compute-cpu-allocated-pro-v1", "0.020"),
	} {
		newOffer.Spec.ServicePricings = append(newOffer.Spec.ServicePricings,
			billingv1alpha1.ServicePricingSnapshot{Name: sp.Name, Spec: sp.Spec})
	}

	errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{AllowSnapshotWrite: true})
	if len(errs) != 1 {
		t.Errorf("got %d errors, want 1: %v", len(errs), errs)
	}
}

func TestUsageMetersPricedTwice(t *testing.T) {
	snap := func(name, metric string, ct billingv1alpha1.ChargeType) billingv1alpha1.ServicePricingSnapshot {
		return billingv1alpha1.ServicePricingSnapshot{
			Name: name,
			Spec: billingv1alpha1.ServicePricingSpec{ChargeType: ct, Metric: metric},
		}
	}

	got := UsageMetersPricedTwice([]billingv1alpha1.ServicePricingSnapshot{
		snap("cpu-v1", "cpu", billingv1alpha1.ChargeTypeUsage),
		snap("mem-v1", "mem", billingv1alpha1.ChargeTypeUsage),
		snap("setup-fee-v1", "", billingv1alpha1.ChargeTypeOneTime),
		snap("platform-fee-v1", "", billingv1alpha1.ChargeTypeRecurring),
		snap("cpu-pro-v1", "cpu", billingv1alpha1.ChargeTypeUsage),
	})
	want := []MeterPricedTwice{{Metric: "cpu", Pricings: []string{"cpu-v1", "cpu-pro-v1"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestValidateOffer_SignupCredit(t *testing.T) {
	t.Run("valid signup credit", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		d := metav1.Duration{Duration: 720 * time.Hour}
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:       "50.00",
			Currency:     "USD",
			ExpiresAfter: &d,
			Description:  "Welcome credit",
		}
		if errs := ValidateOfferCreate(offer); len(errs) != 0 {
			t.Fatalf("expected no error, got: %v", errs)
		}
	})

	t.Run("invalid amount format and precision", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:      "10.005",
			Description: "Welcome credit",
		}
		errs := ValidateOfferCreate(offer)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "amount must be a positive decimal amount") {
			t.Fatalf("expected error for >2 decimal places, got: %v", errs)
		}
	})

	t.Run("negative amount", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:      "-50.00",
			Description: "Welcome credit",
		}
		errs := ValidateOfferCreate(offer)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "amount must be a positive decimal amount") {
			t.Fatalf("expected error for negative amount, got: %v", errs)
		}
	})

	t.Run("invalid currency", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:      "50.00",
			Currency:    "EUR",
			Description: "Welcome credit",
		}
		errs := ValidateOfferCreate(offer)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "currency must be USD") {
			t.Fatalf("expected error for non-USD currency, got: %v", errs)
		}
	})

	t.Run("missing description", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount: "50.00",
		}
		errs := ValidateOfferCreate(offer)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "description is required") {
			t.Fatalf("expected error for missing description, got: %v", errs)
		}
	})

	t.Run("zero or negative expiresAfter", func(t *testing.T) {
		offer := newDraftOffer("test-offer")
		d := metav1.Duration{Duration: 0}
		offer.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:       "50.00",
			ExpiresAfter: &d,
			Description:  "Welcome credit",
		}
		errs := ValidateOfferCreate(offer)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "expiresAfter must be greater than zero") {
			t.Fatalf("expected error for 0 duration, got: %v", errs)
		}
	})

	t.Run("GA immutability forbids modifying signup credit", func(t *testing.T) {
		old := newDraftOffer("test-offer")
		old.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
		old.Spec.SignupCredit = &billingv1alpha1.OfferSignupCredit{
			Amount:      "50.00",
			Description: "Welcome credit",
		}
		newOffer := old.DeepCopy()
		newOffer.Spec.SignupCredit.Amount = "100.00"

		errs := ValidateOfferUpdate(old, newOffer, OfferUpdateOptions{})
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "Offer is immutable once launchStage is GA") {
			t.Fatalf("expected GA immutability error, got: %v", errs)
		}
	})
}

func TestValidateOfferServicePricingRefs_SupplyDates(t *testing.T) {
	setup := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "setup-1500", Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime,
			Currency:   "USD",
			Amount:     "1500.00",
			Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
		},
	}
	cl := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(
		setup, cpuPricing("compute-cpu-allocated-v1", "0.025"),
	).Build()
	install := &billingv1alpha1.ServicePeriod{Start: "2027-01-10", End: "2027-01-12"}

	offer := newDraftOffer("contract")
	offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{{Name: "setup-1500", ServicePeriod: install}}
	if errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom); len(errs) != 0 {
		t.Errorf("a supply date on a one-time fee: unexpected errors %v", errs)
	}

	offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{{Name: "compute-cpu-allocated-v1", ServicePeriod: install}}
	errs := ValidateOfferServicePricingRefs(context.Background(), cl, offer, sellFrom)
	if len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[0].servicePeriod" {
		t.Errorf("want one error on a Usage pricing's supply date, got %v", errs)
	}
}

func TestValidateOfferCreate_SupplyDateShape(t *testing.T) {
	for _, tt := range []struct {
		name   string
		period billingv1alpha1.ServicePeriod
		field  string
	}{
		{"ends before it starts", billingv1alpha1.ServicePeriod{Start: "2027-01-10", End: "2027-01-09"}, "spec.servicePricingRefs[0].servicePeriod.end"},
		{"not a date", billingv1alpha1.ServicePeriod{Start: "2027-02-30", End: "2027-03-01"}, "spec.servicePricingRefs[0].servicePeriod.start"},
		{"too long", billingv1alpha1.ServicePeriod{Start: "2027-01-01", End: "2040-01-01"}, "spec.servicePricingRefs[0].servicePeriod.end"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			offer := newDraftOffer("contract")
			period := tt.period
			offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{{Name: "setup-1500", ServicePeriod: &period}}
			errs := ValidateOfferCreate(offer)
			found := false
			for _, e := range errs {
				found = found || e.Field == tt.field
			}
			if !found {
				t.Errorf("want an error on %s, got %v", tt.field, errs)
			}
		})
	}

	offer := newDraftOffer("contract")
	offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{{Name: "setup-1500",
		ServicePeriod: &billingv1alpha1.ServicePeriod{Start: "2019-01-10", End: "2019-01-10"}}}
	for _, e := range ValidateOfferCreate(offer) {
		if strings.Contains(e.Field, "servicePeriod") {
			t.Errorf("a supply date long past isn't refused on an Offer: %v", e)
		}
	}
}
