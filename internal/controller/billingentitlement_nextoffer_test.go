// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// accountWithNextOffer is an account on two racks since 15 December, due to
// move onto an Offer with a support plan from the day given.
func accountWithNextOffer(t *testing.T, from string) client.Client {
	t.Helper()
	cl := newAccount(t, "2026-12-15", contractFrom("2026-12-15"))
	be := getEntitlement(t, cl)
	// The racks came with the first Offer, not a contract.
	be.Spec.Contract = nil
	be.Spec.NextOffer = &billingv1alpha1.NextOffer{Name: "support-only", From: metav1.NewTime(runDay(from))}
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	if err := cl.Create(context.Background(), &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{Name: "support-only"},
		Spec: billingv1alpha1.OfferSpec{
			LaunchStage: billingv1alpha1.OfferLaunchStageGA,
			ServicePricings: []billingv1alpha1.ServicePricingSnapshot{
				{Name: "support-v1", Key: "support", Quantity: 1, Spec: billingv1alpha1.ServicePricingSpec{
					ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
					Amount: "50", DisplayName: "Support",
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return cl
}

func reconcileEntitlement(t *testing.T, cl client.Client, now string) reconcile.Result {
	t.Helper()
	r := &BillingEntitlementReconciler{client: cl, now: func() time.Time { return runDay(now) }}
	res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}})
	if err != nil {
		t.Fatalf("reconcile at %s: %v", now, err)
	}
	return res
}

// The account stays on its Offer until the day, and is on the next one from
// then, however late billing gets to it.
func TestNextOfferMovesTheAccount(t *testing.T) {
	cl := accountWithNextOffer(t, "2027-01-15")
	if res := reconcileEntitlement(t, cl, "2027-01-14T23:00:00Z"); res.RequeueAfter <= 0 || res.RequeueAfter > time.Hour+time.Minute {
		t.Errorf("requeue after %s, want the day it's due", res.RequeueAfter)
	}
	if be := getEntitlement(t, cl); be.Spec.OfferRef.Name != "acme-v1" || be.Spec.NextOffer == nil {
		t.Fatalf("spec = %+v before it's due", be.Spec)
	}

	reconcileEntitlement(t, cl, "2027-01-15T03:00:00Z")
	be := getEntitlement(t, cl)
	if be.Spec.OfferRef.Name != "support-only" || be.Spec.NextOffer != nil {
		t.Fatalf("spec = %+v once it's due, want the next Offer and none after it", be.Spec)
	}
	reconcileEntitlement(t, cl, "2027-01-15T03:00:01Z")
	offers := getEntitlement(t, cl).Status.Offers
	if len(offers) != 2 || offers[1].Name != "support-only" || !offers[1].From.Time.Equal(runDay("2027-01-15")) {
		t.Errorf("offers = %+v, want the next one from the 15th, not when it was moved", offers)
	}

	// Staff change it themselves later, and then back to the one it had
	// moved onto: each is from when they do, and the one in between keeps
	// its days.
	for _, change := range []struct{ offer, now string }{
		{"acme-v1", "2027-02-03T10:00:00Z"},
		{"support-only", "2027-02-20T10:00:00Z"},
	} {
		be = getEntitlement(t, cl)
		be.Spec.OfferRef.Name = change.offer
		if err := cl.Update(context.Background(), be); err != nil {
			t.Fatal(err)
		}
		reconcileEntitlement(t, cl, change.now)
	}
	var got []string
	for _, o := range getEntitlement(t, cl).Status.Offers {
		got = append(got, o.Name+"@"+o.From.UTC().Format(time.RFC3339))
	}
	want := []string{"acme-v1@2026-12-15T00:00:00Z", "support-only@2027-01-15T00:00:00Z",
		"acme-v1@2027-02-03T10:00:00Z", "support-only@2027-02-20T10:00:00Z"}
	if !slices.Equal(got, want) {
		t.Errorf("offers = %v, want %v", got, want)
	}
}

// One from the same day as the Offer it replaces takes its place: that one
// never applied.
func TestNextOfferFromTheSameDay(t *testing.T) {
	cl := accountWithNextOffer(t, "2026-12-15")
	reconcileEntitlement(t, cl, "2026-12-20T10:00:00Z")
	reconcileEntitlement(t, cl, "2026-12-20T10:00:01Z")
	offers := getEntitlement(t, cl).Status.Offers
	if len(offers) != 1 || offers[0].Name != "support-only" || !offers[0].From.Time.Equal(runDay("2026-12-15")) {
		t.Errorf("offers = %+v, want only the next one, from the 15th", offers)
	}
}

// One that can't be used any more leaves the account where it is, and says so.
func TestNextOfferRefused(t *testing.T) {
	cl := accountWithNextOffer(t, "2027-01-15")
	refusing := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return apierrors.NewInvalid(schema.GroupKind{Kind: "BillingEntitlement"}, "acme", nil)
		},
	})
	res := reconcileEntitlement(t, refusing, "2027-01-15T00:00:01Z")
	if res.RequeueAfter != contractStopRecheck {
		t.Errorf("requeue after %s, want %s", res.RequeueAfter, contractStopRecheck)
	}
	be := getEntitlement(t, cl)
	c := apimeta.FindStatusCondition(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionNextOffer)
	if c == nil || c.Status != metav1.ConditionFalse || be.Spec.OfferRef.Name != "acme-v1" {
		t.Fatalf("condition = %+v on offer %s, want it refused and the account where it was", c, be.Spec.OfferRef.Name)
	}

	// Taken away, there's nothing left to say.
	be.Spec.NextOffer = nil
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	reconcileEntitlement(t, cl, "2027-01-15T01:00:00Z")
	if c := apimeta.FindStatusCondition(getEntitlement(t, cl).Status.Conditions, billingv1alpha1.BillingEntitlementConditionNextOffer); c != nil {
		t.Errorf("condition = %+v with no next Offer", c)
	}
}

// The invoice on the day the account moves bills the next Offer, from as
// soon as it's set: before it moves, while billing is moving it, and after.
func TestInvoiceRunNextOffer(t *testing.T) {
	cl := accountWithNextOffer(t, "2027-01-15")
	usage := &usageAt{}
	reconcileRun(t, cl, usage, "2026-12-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2026-12-15T01:00:01Z")
	reconcileRun(t, cl, usage, "2026-12-15T01:00:02Z")
	check := func(when, now string) {
		t.Helper()
		reconcileRun(t, cl, usage, now)
		if got, want := showDraft(getDraft(t, cl, "acme-2027-01-15")), "Service Support 50.00 2027-01-15/2027-02-15"; got != want {
			t.Fatalf("%s, the draft is:\n%s\nwant:\n%s", when, got, want)
		}
	}
	check("a month ahead", "2026-12-16T00:00:00Z")
	check("just before", "2027-01-14T23:59:58Z")

	// The entitlement has moved, and its status doesn't say so yet.
	be := getEntitlement(t, cl)
	be.Spec.NextOffer = nil
	be.Spec.OfferRef.Name = "support-only"
	be.Annotations[billingv1alpha1.BillingEntitlementOfferAppliesFromAnnotation] = "2027-01-15T00:00:00Z/support-only"
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	check("moved but not recorded", "2027-01-14T23:59:59Z")

	be = getEntitlement(t, cl)
	recordOffer(&be.Status, be, runDay("2027-01-15T00:00:03Z"))
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	check("moved", "2027-01-14T23:59:59Z")
}

// Taken away before its day, the account carries on as it was.
func TestInvoiceRunNextOfferRemoved(t *testing.T) {
	cl := accountWithNextOffer(t, "2027-01-15")
	usage := &usageAt{}
	for _, now := range []string{"2026-12-15T01:00:00Z", "2026-12-15T01:00:01Z", "2026-12-15T01:00:02Z"} {
		reconcileRun(t, cl, usage, now)
	}
	be := getEntitlement(t, cl)
	be.Spec.NextOffer = nil
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, usage, "2026-12-20T00:00:00Z")
	if got, want := showDraft(getDraft(t, cl, "acme-2027-01-15")), "Service Colocation Rack 2000.00 2027-01-15/2027-02-15"; got != want {
		t.Errorf("draft:\n%s\nwant:\n%s", got, want)
	}
}
