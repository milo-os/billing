// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

func checkedRun(t *testing.T, cl client.Client, usage UsagePricer, now string) {
	t.Helper()
	r := &InvoiceRunReconciler{client: cl, Usage: usage, now: func() time.Time { return runDay(now) }, Limits: invoicerun.Limits{
		UsageChangePercent: 30, UsageChangeAmount: big.NewRat(100, 1), LateUsage: big.NewRat(100, 1), FirstInvoice: big.NewRat(5000, 1),
	}}
	res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}})
	if err != nil {
		t.Fatalf("reconcile at %s: %v", now, err)
	}
	if res.RequeueAfter == 0 {
		t.Errorf("reconcile at %s doesn't run again", now)
	}
}

// An invoice that looks wrong is held on its date with the reason, and
// billing starts the next one. The late usage isn't billed twice.
func TestInvoiceRunHoldsWhatLooksWrong(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-06-01"), amounts: map[string]string{"2027-01-15": "400"}}
	checkedRun(t, cl, usage, "2027-01-15T01:00:00Z")
	checkedRun(t, cl, usage, "2027-02-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15").Status; got.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen || len(got.Holds) != 0 {
		t.Fatalf("status = %+v, want an ordinary invoice Frozen", got)
	}

	// 150 more arrives for the period just invoiced.
	usage.amounts["2027-01-15"] = "550"
	checkedRun(t, cl, usage, "2027-02-15T01:00:01Z")
	if got := getDraft(t, cl, "acme-2027-03-15").Status; got.Phase != billingv1alpha1.InvoiceDraftPhaseDraft || len(got.Holds) != 0 {
		t.Fatalf("status = %+v before its date, want Draft", got)
	}
	checkedRun(t, cl, usage, "2027-03-15T01:00:00Z")
	held := getDraft(t, cl, "acme-2027-03-15")
	var checks []string
	for _, h := range held.Status.Holds {
		checks = append(checks, h.Check)
	}
	if held.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || strings.Join(checks, ",") != "UsageChange,LateUsage" {
		t.Fatalf("status = %+v, want Held for UsageChange and LateUsage", held.Status)
	}

	checkedRun(t, cl, usage, "2027-03-15T01:00:01Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-04-15")); strings.Contains(got, "Usage") {
		t.Errorf("the next draft bills the held one's usage again:\n%s", got)
	}
}

// A large first invoice is held, for an account billing has had from the
// start.
func TestInvoiceRunHoldsALargeFirstInvoice(t *testing.T) {
	cl := newAccount(t, "2026-12-15", contractFrom("2026-12-15"))
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings[0].Quantity = 6
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
	checkedRun(t, cl, &usageAt{}, "2026-12-15T01:00:00Z")
	checkedRun(t, cl, &usageAt{}, "2026-12-15T01:00:01Z")
	got := getDraft(t, cl, "acme-2026-12-15").Status
	if got.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Holds) != 1 || got.Holds[0].Check != invoicerun.CheckLargeFirstInvoice {
		t.Errorf("status = %+v, want Held for LargeFirstInvoice", got)
	}
}
