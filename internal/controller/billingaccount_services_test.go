// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"testing"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestAccountServices(t *testing.T) {
	day := func(date string) *metav1.Time {
		at, err := time.Parse(time.DateOnly, date)
		if err != nil {
			t.Fatal(err)
		}
		return &metav1.Time{Time: at}
	}
	now := day("2026-12-17").Add(15 * time.Hour)

	rack := func(key, location string, quantity int32) billingv1alpha1.ServicePricingSnapshot {
		s := snapshot("rack-v2", "Colocation Rack", -1)
		s.Key, s.Location, s.Quantity = key, location, quantity
		s.Spec.ChargeType = billingv1alpha1.ChargeTypeRecurring
		s.Spec.ServiceRef, s.Spec.PricingUnit = "colocation.datumapis.com", "rack"
		s.Spec.Amount, s.Spec.Interval, s.Spec.SKU = "1000.00", billingv1alpha1.ChargeIntervalMonthly, "COLO-RACK"
		return s
	}
	install := snapshot("install-v2", "Rack Setup", 10)
	install.Spec.ChargeType, install.Spec.Amount = billingv1alpha1.ChargeTypeOneTime, "500.00"
	install.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-12-20", End: "2026-12-20"}

	before := publishedOffer("before", billingv1alpha1.OfferLaunchStageGA,
		rack("rack-chicago", "us-central-2", 1), rack("rack-gone", "", 1), rack("rack-never", "", 1))
	offer := publishedOffer("now", billingv1alpha1.OfferLaunchStageGA,
		usagePricing(), rack("rack-dallas", "us-central-1", 2), install)

	dallas := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "locations.miloapis.com/v1alpha1", "kind": "Location",
		"metadata": map[string]any{"name": "us-central-1"},
		"spec":     map[string]any{"topology": map[string]any{"topology.datum.net/city": "Dallas"}},
	}}
	billed := &billingv1alpha1.BilledPeriod{Start: *day("2026-12-01"), End: *day("2027-01-01")}
	be := entitlement("acme", "now")
	be.Status.Offers = []billingv1alpha1.OfferPeriod{{Name: "before", From: *day("2026-09-01")}, {Name: "now", From: *day("2026-12-10")}}
	be.Status.Services = []billingv1alpha1.ServiceBillingStatus{
		{Key: "rack-dallas", StartsAt: day("2026-09-01"), NextRenewalAt: day("2027-01-01"), LastBilledPeriod: billed},
		// Taken off the Offer, but paid for to the end of the month.
		{Key: "rack-chicago", StartsAt: day("2026-09-01"), EndsAt: day("2027-01-01"), LastBilledPeriod: billed},
		{Key: "rack-gone", StartsAt: day("2026-09-01"), EndsAt: day("2026-12-01")},
		// Taken off before it started.
		{Key: "rack-never", StartsAt: day("2027-02-01"), EndsAt: day("2027-01-20")},
	}

	reconcile := func(objs ...client.Object) (*billingv1alpha1.BillingAccount, time.Time) {
		t.Helper()
		cl := fake.NewClientBuilder().WithScheme(setupTestScheme(t)).WithObjects(objs...).
			WithIndex(&billingv1alpha1.BillingEntitlement{}, BillingEntitlementBillingAccountRefField, func(obj client.Object) []string {
				return []string{obj.(*billingv1alpha1.BillingEntitlement).Spec.BillingAccountRef.Name}
			}).Build()
		account := &billingv1alpha1.BillingAccount{
			ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme"},
			// A stale value the reconcile must replace or clear.
			Status: billingv1alpha1.BillingAccountStatus{Services: []billingv1alpha1.BillingAccountService{{Key: "stale"}}},
		}
		next, err := (&BillingAccountReconciler{client: cl}).reconcileEntitlementSummary(context.Background(), account, now)
		if err != nil {
			t.Fatalf("reconcileEntitlementSummary: %v", err)
		}
		return account, next
	}

	service := func(key string, quantity int32) billingv1alpha1.BillingAccountService {
		return billingv1alpha1.BillingAccountService{
			Key: key, DisplayName: "Colocation Rack", ServiceRef: "colocation.datumapis.com",
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Quantity: quantity, PricingUnit: "rack",
			Currency: "USD", Amount: "1000.00", Interval: billingv1alpha1.ChargeIntervalMonthly,
			BillingTiming: billingv1alpha1.BillingTimingInAdvance, StartsAt: day("2026-09-01"), LastBilledPeriod: billed,
		}
	}
	wantDallas, wantChicago := service("rack-dallas", 2), service("rack-chicago", 1)
	wantDallas.Location = &billingv1alpha1.ServiceLocation{Name: "us-central-1", DisplayName: "Dallas"}
	wantDallas.NextRenewalAt = day("2027-01-01")
	// A Location that isn't there any more goes by its name.
	wantChicago.Location = &billingv1alpha1.ServiceLocation{Name: "us-central-2", DisplayName: "us-central-2"}
	wantChicago.EndsAt = day("2027-01-01")
	want := []billingv1alpha1.BillingAccountService{
		wantDallas,
		{
			Key: "install-v2", DisplayName: "Rack Setup", ServiceRef: "networking.datumapis.com",
			ChargeType: billingv1alpha1.ChargeTypeOneTime, Quantity: 1, Currency: "USD", Amount: "500.00", DiscountPercentage: 10,
			ServicePeriod: &billingv1alpha1.ServicePeriod{Start: "2026-12-20", End: "2026-12-20"},
		},
		wantChicago,
	}
	account, next := reconcile(be, before, offer, dallas)
	if !apiequality.Semantic.DeepEqual(account.Status.Services, want) {
		t.Errorf("services = %+v\nwant       %+v", account.Status.Services, want)
	}
	if !next.Equal(day("2027-01-01").Time) {
		t.Errorf("looks again at %s, want when the dropped rack ends", next)
	}

	// Without billing's dates, as before it builds the account's invoices.
	plain := entitlement("acme", "now")
	account, next = reconcile(plain, offer, dallas)
	if len(account.Status.Services) != 2 || account.Status.Services[0].StartsAt != nil || !next.IsZero() {
		t.Errorf("services without dates = %+v, again at %s", account.Status.Services, next)
	}
	if account, _ = reconcile(); account.Status.Services != nil {
		t.Errorf("services with no entitlement = %+v", account.Status.Services)
	}
}
