// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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

func testEntitlement() *billingv1alpha1.BillingEntitlement {
	return &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme", UID: "be-acme"},
		Spec: billingv1alpha1.BillingEntitlementSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			OfferRef:          billingv1alpha1.OfferReference{Name: "bare-metal-acme"},
		},
	}
}

func TestValidateBillingEntitlement(t *testing.T) {
	now := time.Date(2026, time.March, 18, 15, 4, 5, 0, time.UTC)
	if errs := ValidateBillingEntitlementCreate(context.Background(), entitlementTestClient(t), testEntitlement(), now); len(errs) > 0 {
		t.Errorf("ValidateBillingEntitlementCreate() errors = %v, want none", errs)
	}
	if errs := ValidateBillingEntitlementUpdate(context.Background(), entitlementTestClient(t), testEntitlement(), testEntitlement(), now); len(errs) > 0 {
		t.Errorf("ValidateBillingEntitlementUpdate() errors = %v, want none", errs)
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
			},
		}
	}

	newOffer := switching()
	newOffer.Spec.OfferRef.Name = "acme-v2"
	if errs := validateSwitching(switching(), newOffer, now); len(errs) != 1 || errs[0].Field != "spec.offerRef" {
		t.Errorf("an Offer change before the switch date: %v, want refused", errs)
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
