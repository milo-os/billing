// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The PaymentMethod and PaymentMethodSetupLink CRDs' own rules for hosted
// collection, checked by the API server.
var _ = Describe("PaymentMethod CRD", func() {
	ctx := context.Background()
	ns := "paymentmethod-crd"

	BeforeEach(func() {
		err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	})

	paymentMethod := func(name string, collection billingv1alpha1.PaymentMethodCollection) *billingv1alpha1.PaymentMethod {
		return &billingv1alpha1.PaymentMethod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: billingv1alpha1.PaymentMethodSpec{
				BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
				DisplayName:       "Card",
				Collection:        collection,
			},
		}
	}
	expectInvalid := func(err error, msg string) {
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring(msg))
	}

	It("collects in the client's own UI unless asked otherwise", func() {
		pm := paymentMethod("embedded-default", "")
		Expect(k8sClient.Create(ctx, pm)).To(Succeed())
		Expect(pm.Spec.Collection).To(Equal(billingv1alpha1.PaymentMethodCollectionEmbedded))
	})

	It("refuses an unknown way of collecting", func() {
		expectInvalid(k8sClient.Create(ctx, paymentMethod("unknown", "Email")), "spec.collection")
	})

	It("refuses switching how an existing payment method is collected", func() {
		pm := paymentMethod("switching", billingv1alpha1.PaymentMethodCollectionHosted)
		Expect(k8sClient.Create(ctx, pm)).To(Succeed())
		// The PaymentMethod controller updates the new object too, so an
		// update from the copy Create returned can lose to it with a
		// conflict. Read the latest copy until the update reaches validation.
		var err error
		Eventually(func() bool {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pm), pm)).To(Succeed())
			pm.Spec.Collection = billingv1alpha1.PaymentMethodCollectionEmbedded
			err = k8sClient.Update(ctx, pm)
			return !apierrors.IsConflict(err)
		}).Should(BeTrue())
		expectInvalid(err, "collection can't be changed")
	})

	setupLink := func(name string) *billingv1alpha1.PaymentMethodSetupLink {
		return &billingv1alpha1.PaymentMethodSetupLink{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: billingv1alpha1.PaymentMethodSetupLinkSpec{
				PaymentMethodRef: billingv1alpha1.PaymentMethodSetupLinkPaymentMethodRef{Name: name},
			},
		}
	}

	It("carries the hosted page's link and expiry on the setup link", func() {
		link := setupLink("hosted-link")
		Expect(k8sClient.Create(ctx, link)).To(Succeed())

		expiry := metav1.NewTime(time.Now().Add(24 * time.Hour).Truncate(time.Second))
		link.Status = billingv1alpha1.PaymentMethodSetupLinkStatus{
			URL:       "https://checkout.stripe.com/c/pay/cs_test_a1",
			ExpiresAt: &expiry,
		}
		Expect(k8sClient.Status().Update(ctx, link)).To(Succeed())

		got := &billingv1alpha1.PaymentMethodSetupLink{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(link), got)).To(Succeed())
		Expect(got.Status.URL).To(Equal("https://checkout.stripe.com/c/pay/cs_test_a1"))
		Expect(got.Status.ExpiresAt.Equal(&expiry)).To(BeTrue())
	})

	It("refuses a setup link that isn't an https link", func() {
		link := setupLink("http-link")
		Expect(k8sClient.Create(ctx, link)).To(Succeed())
		link.Status.URL = "http://checkout.example.com/setup"
		expectInvalid(k8sClient.Status().Update(ctx, link), "url must be an https link")
	})

	It("refuses pointing a setup link at another payment method", func() {
		link := setupLink("moving-link")
		Expect(k8sClient.Create(ctx, link)).To(Succeed())
		link.Spec.PaymentMethodRef.Name = "other"
		expectInvalid(k8sClient.Update(ctx, link), "paymentMethodRef can't be changed")
	})
})
