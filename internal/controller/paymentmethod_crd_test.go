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
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The PaymentMethod CRD's own rules for hosted collection, checked by the
// API server.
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
	// setStatus writes status on the latest copy, since the payment method
	// controller running in the suite writes status too.
	setStatus := func(pm *billingv1alpha1.PaymentMethod, mutate func(*billingv1alpha1.PaymentMethodStatus)) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(pm), pm); err != nil {
				return err
			}
			mutate(&pm.Status)
			return k8sClient.Status().Update(ctx, pm)
		})
	}
	expectInvalid := func(err error, msg string) {
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring(msg))
	}

	It("collects in Datum's own UI unless asked otherwise", func() {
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
		pm.Spec.Collection = billingv1alpha1.PaymentMethodCollectionEmbedded
		expectInvalid(k8sClient.Update(ctx, pm), "collection can't be changed")
	})

	It("carries the hosted page's link and expiry in status, and clears them", func() {
		pm := paymentMethod("hosted-link", billingv1alpha1.PaymentMethodCollectionHosted)
		Expect(k8sClient.Create(ctx, pm)).To(Succeed())

		expiry := metav1.NewTime(time.Now().Add(24 * time.Hour).Truncate(time.Second))
		Expect(setStatus(pm, func(st *billingv1alpha1.PaymentMethodStatus) {
			st.Phase = billingv1alpha1.PaymentMethodPhaseAwaitingConfirmation
			st.HostedSetup = &billingv1alpha1.PaymentMethodHostedSetup{
				URL:       "https://checkout.stripe.com/c/pay/cs_test_a1",
				ExpiresAt: expiry,
			}
		})).To(Succeed())

		got := &billingv1alpha1.PaymentMethod{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pm), got)).To(Succeed())
		Expect(got.Status.HostedSetup).NotTo(BeNil())
		Expect(got.Status.HostedSetup.URL).To(Equal("https://checkout.stripe.com/c/pay/cs_test_a1"))
		Expect(got.Status.HostedSetup.ExpiresAt.Equal(&expiry)).To(BeTrue())

		Expect(setStatus(got, func(st *billingv1alpha1.PaymentMethodStatus) {
			st.Phase = billingv1alpha1.PaymentMethodPhaseActive
			st.HostedSetup = nil
		})).To(Succeed())
		Expect(got.Status.HostedSetup).To(BeNil())
	})

	It("refuses a hosted page that isn't an https link", func() {
		pm := paymentMethod("http-link", billingv1alpha1.PaymentMethodCollectionHosted)
		Expect(k8sClient.Create(ctx, pm)).To(Succeed())
		expectInvalid(setStatus(pm, func(st *billingv1alpha1.PaymentMethodStatus) {
			st.HostedSetup = &billingv1alpha1.PaymentMethodHostedSetup{
				URL:       "http://checkout.example.com/setup",
				ExpiresAt: metav1.NewTime(time.Now().Add(time.Hour)),
			}
		}), "url must be an https link")
	})
})
