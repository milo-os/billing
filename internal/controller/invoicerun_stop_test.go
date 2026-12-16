// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// stoppingContract is an account on a contract for one month from 15
// December that then stops, onto an Offer with a support plan and usage.
func stoppingContract(t *testing.T) client.Client {
	t.Helper()
	contract := contractFrom("2026-12-15")
	contract.Term = &billingv1alpha1.ContractTerm{
		Months: 1, AtEnd: billingv1alpha1.ContractTermAtEndStop,
		OfferAfterRef: &billingv1alpha1.OfferReference{Name: "payg"},
	}
	cl := newAccount(t, "2026-12-15", contract)
	if err := cl.Create(context.Background(), &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{Name: "payg"},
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
	reconcileRun(t, cl, &usageAt{}, "2026-12-15T01:00:00Z")
	started(t, cl, 15, "2026-12-15", "2026-12-15")
	reconcileRun(t, cl, &usageAt{}, "2026-12-15T01:00:01Z")
	if got, want := showDraft(getDraft(t, cl, "acme-2026-12-15")), "Service Colocation Rack 2000.00 2026-12-15/2027-01-15"; got != want {
		t.Fatalf("first invoice:\n%s\nwant:\n%s", got, want)
	}
	return cl
}

const (
	afterTheStop = "Service Support 50.00 2027-01-15/2027-02-15"
	carriesOn    = "Service Colocation Rack 2000.00 2027-01-15/2027-02-15"
)

// The invoice on the day a contract stops charges nothing after it, from
// as soon as the stop is agreed until the account has moved.
func TestInvoiceRunContractStops(t *testing.T) {
	cl := stoppingContract(t)
	usage := &usageAt{}
	check := func(now string, phase billingv1alpha1.InvoiceDraftPhase) {
		t.Helper()
		reconcileRun(t, cl, usage, now)
		d := getDraft(t, cl, "acme-2027-01-15")
		if got := showDraft(d); got != afterTheStop || d.Status.Phase != phase {
			t.Fatalf("at %s the draft is %s:\n%s\nwant it %s:\n%s", now, d.Status.Phase, got, phase, afterTheStop)
		}
	}
	check("2026-12-15T02:00:00Z", billingv1alpha1.InvoiceDraftPhaseDraft)
	check("2027-01-14T23:59:59Z", billingv1alpha1.InvoiceDraftPhaseDraft)

	// The entitlement has moved, and its status doesn't say so yet.
	be := getEntitlement(t, cl)
	be.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation] = "2027-01-15T00:00:00Z"
	be.Spec.OfferRef.Name = "payg"
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	check("2027-01-14T23:59:59Z", billingv1alpha1.InvoiceDraftPhaseDraft)

	// Then it does, and the invoice is the same.
	be = getEntitlement(t, cl)
	recordOffer(&be.Status, be, runDay("2027-01-15T00:00:03Z"))
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonNeverSubscribed)
	reconcileRun(t, cl, usage, "2027-01-15T00:00:04Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); got != afterTheStop {
		t.Fatalf("draft once the account has moved:\n%s\nwant:\n%s", got, afterTheStop)
	}
}

// An invoice due the moment a contract stops doesn't wait for the account
// to have moved.
func TestInvoiceRunContractStopsOnTheInvoiceDate(t *testing.T) {
	cl := stoppingContract(t)
	reconcileRun(t, cl, &usageAt{}, "2027-01-15T00:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); got != afterTheStop {
		t.Errorf("draft:\n%s\nwant:\n%s", got, afterTheStop)
	}
}

// A service that renews between the stop and the next invoice date isn't
// charged for a period after the stop.
func TestInvoiceRunContractStopsBetweenInvoices(t *testing.T) {
	cl := stoppingContract(t)
	moveDay(t, cl, 10)
	reconcileRun(t, cl, &usageAt{}, "2026-12-20T00:00:00Z")
	d := onlyUpcoming(t, cl, "2027-01-10")
	if got := showDraft(d); got != afterTheStop {
		t.Errorf("draft:\n%s\nwant no rack after 15 January:\n%s", got, afterTheStop)
	}
}

// An account that can't move onto the Offer its contract stops to stays on
// the contract's prices.
func TestInvoiceRunContractStopRefused(t *testing.T) {
	for name, change := range map[string]func(*testing.T, client.Client){
		"the Offer isn't published": func(t *testing.T, cl client.Client) {
			var offer billingv1alpha1.Offer
			if err := cl.Get(context.Background(), types.NamespacedName{Name: "payg"}, &offer); err != nil {
				t.Fatal(err)
			}
			offer.Spec.LaunchStage = billingv1alpha1.OfferLaunchStageDraft
			if err := cl.Update(context.Background(), &offer); err != nil {
				t.Fatal(err)
			}
		},
		"the Offer is gone": func(t *testing.T, cl client.Client) {
			if err := cl.Delete(context.Background(), &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: "payg"}}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cl := stoppingContract(t)
			change(t, cl)
			reconcileRun(t, cl, &usageAt{}, "2027-01-10T00:00:00Z")
			if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); !strings.Contains(got, carriesOn) {
				t.Errorf("draft:\n%s\nwant it to have:\n%s", got, carriesOn)
			}
		})
	}
	t.Run("billing hasn't moved it", func(t *testing.T) {
		cl := stoppingContract(t)
		reconcileRun(t, cl, &fakeUsage{}, "2027-01-15T00:11:00Z")
		if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); !strings.Contains(got, carriesOn) {
			t.Errorf("draft:\n%s\nwant it to have:\n%s", got, carriesOn)
		}
	})
}
