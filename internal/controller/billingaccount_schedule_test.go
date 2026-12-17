// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// An account has its entitlement's invoice schedule, and none when its
// entitlement has none. Its Offer can't be assigned to anyone new, and it's
// still invoiced.
func TestAccountInvoiceSchedule(t *testing.T) {
	be := entitlement("acme", "payg")
	schedule := &billingv1alpha1.InvoiceSchedule{
		Day: 15, PeriodStart: metav1.NewTime(runDay("2027-01-01")), NextInvoiceDate: metav1.NewTime(runDay("2027-01-15")),
	}
	for _, want := range []*billingv1alpha1.InvoiceSchedule{schedule, nil} {
		be := be.DeepCopy()
		be.Status.InvoiceSchedule = want
		cl := fake.NewClientBuilder().
			WithScheme(setupTestScheme(t)).
			WithObjects(publishedOffer("payg", billingv1alpha1.OfferLaunchStageGA), be).
			WithIndex(&billingv1alpha1.BillingEntitlement{}, BillingEntitlementBillingAccountRefField, func(obj client.Object) []string {
				return []string{obj.(*billingv1alpha1.BillingEntitlement).Spec.BillingAccountRef.Name}
			}).
			Build()
		account := &billingv1alpha1.BillingAccount{
			ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme"},
			Status:     billingv1alpha1.BillingAccountStatus{InvoiceSchedule: &billingv1alpha1.InvoiceSchedule{Day: 9}},
		}
		if _, err := (&BillingAccountReconciler{client: cl}).reconcileEntitlementSummary(context.Background(), account, time.Now()); err != nil {
			t.Fatal(err)
		}
		got := account.Status.InvoiceSchedule
		if (got == nil) != (want == nil) || (want != nil && (got.Day != 15 || !got.NextInvoiceDate.Equal(&want.NextInvoiceDate))) {
			t.Errorf("status.invoiceSchedule = %+v, want %+v", got, want)
		}
	}

	// It's on the entitlement's status, which other changes to aren't worth
	// a look at the account.
	changed := be.DeepCopy()
	changed.Status.ObservedGeneration++
	if invoicingChanged().Update(event.UpdateEvent{ObjectOld: be, ObjectNew: changed}) {
		t.Error("another status change: the account is reconciled")
	}
	changed.Status.InvoiceSchedule = schedule
	if !invoicingChanged().Update(event.UpdateEvent{ObjectOld: be, ObjectNew: changed}) {
		t.Error("the schedule changed: the account isn't reconciled")
	}
	renewed := changed.DeepCopy()
	renewed.Status.Services = []billingv1alpha1.ServiceBillingStatus{{Key: "rack"}}
	if !invoicingChanged().Update(event.UpdateEvent{ObjectOld: changed, ObjectNew: renewed}) {
		t.Error("a service changed: the account isn't reconciled")
	}
}
