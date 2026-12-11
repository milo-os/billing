// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func setupLinkPaymentMethod(collection billingv1alpha1.PaymentMethodCollection, phase billingv1alpha1.PaymentMethodPhase) *billingv1alpha1.PaymentMethod {
	return &billingv1alpha1.PaymentMethod{
		ObjectMeta: metav1.ObjectMeta{Name: "pm-card", Namespace: "organization-acme", UID: "pm-uid"},
		Spec: billingv1alpha1.PaymentMethodSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			DisplayName:       "Card",
			Collection:        collection,
		},
		Status: billingv1alpha1.PaymentMethodStatus{Phase: phase},
	}
}

// reconcileSetupLinkFor runs reconcileSetupLink against a fake API holding
// pm and objs, and returns the setup link left behind, or nil.
func reconcileSetupLinkFor(t *testing.T, pm *billingv1alpha1.PaymentMethod, objs ...client.Object) *billingv1alpha1.PaymentMethodSetupLink {
	t.Helper()
	cl := fake.NewClientBuilder().
		WithScheme(setupTestScheme(t)).
		WithObjects(append(objs, pm)...).
		Build()
	r := &PaymentMethodReconciler{client: cl}
	if err := r.reconcileSetupLink(context.Background(), pm); err != nil {
		t.Fatalf("reconcileSetupLink: %v", err)
	}
	link := &billingv1alpha1.PaymentMethodSetupLink{}
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(pm), link)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("get setup link: %v", err)
	}
	return link
}

func TestReconcileSetupLink_CreatesOneForAWaitingHostedPaymentMethod(t *testing.T) {
	for _, phase := range []billingv1alpha1.PaymentMethodPhase{
		billingv1alpha1.PaymentMethodPhasePending,
		billingv1alpha1.PaymentMethodPhaseAwaitingConfirmation,
	} {
		t.Run(string(phase), func(t *testing.T) {
			pm := setupLinkPaymentMethod(billingv1alpha1.PaymentMethodCollectionHosted, phase)
			link := reconcileSetupLinkFor(t, pm)
			if link == nil {
				t.Fatal("expected a setup link")
			}
			if link.Spec.PaymentMethodRef.Name != pm.Name {
				t.Errorf("paymentMethodRef = %q, want %q", link.Spec.PaymentMethodRef.Name, pm.Name)
			}
			owner := metav1.GetControllerOf(link)
			if owner == nil || owner.Kind != "PaymentMethod" || owner.Name != pm.Name {
				t.Errorf("controller owner = %+v, want the payment method", owner)
			}
		})
	}
}

func TestReconcileSetupLink_KeepsAnExistingLink(t *testing.T) {
	pm := setupLinkPaymentMethod(billingv1alpha1.PaymentMethodCollectionHosted, billingv1alpha1.PaymentMethodPhaseAwaitingConfirmation)
	existing := &billingv1alpha1.PaymentMethodSetupLink{
		ObjectMeta: metav1.ObjectMeta{Name: pm.Name, Namespace: pm.Namespace},
		Spec: billingv1alpha1.PaymentMethodSetupLinkSpec{
			PaymentMethodRef: billingv1alpha1.PaymentMethodSetupLinkPaymentMethodRef{Name: pm.Name},
		},
		Status: billingv1alpha1.PaymentMethodSetupLinkStatus{URL: "https://checkout.stripe.com/c/pay/cs_test_a1"},
	}
	link := reconcileSetupLinkFor(t, pm, existing)
	if link == nil || link.Status.URL != existing.Status.URL {
		t.Fatalf("expected the existing link to be kept, got %+v", link)
	}
}

func TestReconcileSetupLink_DeletesTheLinkOnceDone(t *testing.T) {
	for _, phase := range []billingv1alpha1.PaymentMethodPhase{
		billingv1alpha1.PaymentMethodPhaseActive,
		billingv1alpha1.PaymentMethodPhaseFailed,
	} {
		t.Run(string(phase), func(t *testing.T) {
			pm := setupLinkPaymentMethod(billingv1alpha1.PaymentMethodCollectionHosted, phase)
			existing := &billingv1alpha1.PaymentMethodSetupLink{
				ObjectMeta: metav1.ObjectMeta{Name: pm.Name, Namespace: pm.Namespace},
			}
			if link := reconcileSetupLinkFor(t, pm, existing); link != nil {
				t.Fatalf("expected the link to be deleted, got %+v", link)
			}
			// Nothing to delete is fine too.
			if link := reconcileSetupLinkFor(t, pm); link != nil {
				t.Fatalf("expected no link, got %+v", link)
			}
		})
	}
}

func TestReconcileSetupLink_NoLinkForEmbeddedPaymentMethods(t *testing.T) {
	pm := setupLinkPaymentMethod(billingv1alpha1.PaymentMethodCollectionEmbedded, billingv1alpha1.PaymentMethodPhaseAwaitingConfirmation)
	if link := reconcileSetupLinkFor(t, pm); link != nil {
		t.Fatalf("expected no link, got %+v", link)
	}
}
