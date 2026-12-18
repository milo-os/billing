// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The BillingEntitlement CRD's rules for the account's invoice day.
var _ = Describe("BillingEntitlement CRD invoice day", func() {
	ctx := context.Background()
	ns := "billingentitlement-crd"

	BeforeEach(func() {
		err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	})

	withDay := func(name string, day int32) *billingv1alpha1.BillingEntitlement {
		return &billingv1alpha1.BillingEntitlement{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: billingv1alpha1.BillingEntitlementSpec{
				BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
				OfferRef:          billingv1alpha1.OfferReference{Name: "payg"},
				InvoiceDay:        day,
			},
		}
	}

	It("lets staff move it, but not remove it", func() {
		be := withDay("invoice-day", 15)
		Expect(k8sClient.Create(ctx, be)).To(Succeed())

		be.Spec.InvoiceDay = 1
		Expect(k8sClient.Update(ctx, be)).To(Succeed())

		be.Spec.InvoiceDay = 0
		err := k8sClient.Update(ctx, be)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("invoiceDay can't be removed once set"))
	})

	It("refuses the 29th to the 31st", func() {
		err := k8sClient.Create(ctx, withDay("invoice-day-30", 30))
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("spec.invoiceDay"))
	})
})
