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

// The Invoice CRD's rules for the lines of an invoice billing sent,
// checked by the API server.
var _ = Describe("Invoice CRD", func() {
	ctx := context.Background()
	ns := "invoice-crd"

	BeforeEach(func() {
		err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	})

	invoice := func(name string, lines ...billingv1alpha1.InvoiceLine) *billingv1alpha1.Invoice {
		return &billingv1alpha1.Invoice{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: billingv1alpha1.InvoiceSpec{
				BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
				Period: billingv1alpha1.InvoicePeriod{
					Start: metav1.NewTime(time.Date(2026, time.December, 15, 0, 0, 0, 0, time.UTC)),
					End:   metav1.NewTime(time.Date(2027, time.January, 14, 23, 59, 59, 0, time.UTC)),
				},
				Lines: lines,
			},
		}
	}
	rack := billingv1alpha1.InvoiceLine{
		Source:      billingv1alpha1.InvoiceLineSourceService,
		Description: "Rack, Dallas",
		Quantity:    "2",
		Amount:      "1000.00",
	}

	It("has no staff notes", func() {
		line := rack
		line.Note = "for staff"
		err := k8sClient.Create(ctx, invoice("noted", line))
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("no staff notes"))
	})

	It("keeps its lines", func() {
		inv := invoice("kept", rack)
		Expect(k8sClient.Create(ctx, inv)).To(Succeed())
		inv.Spec.Lines[0].Amount = "10.00"
		err := k8sClient.Update(ctx, inv)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("lines are immutable"))

		inv = invoice("kept", rack)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inv), inv)).To(Succeed())
		inv.Spec.Lines = nil
		err = k8sClient.Update(ctx, inv)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
	})

	It("keeps the credits it may use", func() {
		inv := invoice("credited", rack)
		inv.Spec.Credits = []billingv1alpha1.InvoiceCredit{{Grant: "welcome", Amount: "50.00"}}
		Expect(k8sClient.Create(ctx, inv)).To(Succeed())
		inv.Spec.Credits[0].Amount = "500.00"
		err := k8sClient.Update(ctx, inv)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("credits are immutable"))
	})

	It("can't be given lines later", func() {
		inv := invoice("provider")
		Expect(k8sClient.Create(ctx, inv)).To(Succeed())
		inv.Spec.Lines = []billingv1alpha1.InvoiceLine{rack}
		err := k8sClient.Update(ctx, inv)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
	})
})
