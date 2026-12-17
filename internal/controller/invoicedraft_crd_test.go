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

// The InvoiceDraft CRD's rules, checked by the API server.
var _ = Describe("InvoiceDraft CRD", func() {
	ctx := context.Background()
	ns := "invoicedraft-crd"

	BeforeEach(func() {
		err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	})

	draft := func(name string) *billingv1alpha1.InvoiceDraft {
		return &billingv1alpha1.InvoiceDraft{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: billingv1alpha1.InvoiceDraftSpec{
				BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
				Date:              metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
				Lines: []billingv1alpha1.InvoiceLine{{
					Source:      billingv1alpha1.InvoiceLineSourceService,
					Description: "Rack, Dallas",
					ServiceKey:  "rack-dfw",
					Period: &billingv1alpha1.BilledPeriod{
						Start: metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
						End:   metav1.NewTime(time.Date(2027, time.February, 15, 0, 0, 0, 0, time.UTC)),
					},
					Quantity: "2",
					Amount:   "1000.00",
				}},
			},
		}
	}

	It("defaults to sending on its date", func() {
		d := draft("on-date")
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
		Expect(d.Spec.Send).To(Equal(billingv1alpha1.InvoiceDraftSendOnDate))
	})

	It("keeps its account, and lets billing move its date", func() {
		d := draft("moved")
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
		d.Spec.Date = metav1.NewTime(d.Spec.Date.AddDate(0, 0, 5))
		Expect(k8sClient.Update(ctx, d)).To(Succeed())
		d.Spec.BillingAccountRef.Name = "globex"
		err := k8sClient.Update(ctx, d)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("billingAccountRef is immutable"))
	})

	It("refuses an amount in fractions of a cent", func() {
		d := draft("fractions")
		d.Spec.Lines[0].Amount = "10.005"
		err := k8sClient.Create(ctx, d)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
	})

	It("takes a staff line with a discount and who added it", func() {
		d := draft("staff-line")
		d.Spec.Send = billingv1alpha1.InvoiceDraftSendManual
		d.Spec.Lines[0] = billingv1alpha1.InvoiceLine{
			Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands",
			Quantity: "3.5", UnitAmount: "26.480729", Amount: "92.68", DiscountPercent: "25", Discount: "23.17", AddedBy: "sam@example.com",
		}
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
	})

	It("takes each service to invoice now once", func() {
		d := draft("services")
		d.Spec.Send = billingv1alpha1.InvoiceDraftSendManual
		d.Spec.Lines = nil
		d.Spec.Services = []billingv1alpha1.InvoiceDraftService{{Key: "rack-dfw"}, {Key: "power-dfw"}}
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
		d.Spec.Services = append(d.Spec.Services, billingv1alpha1.InvoiceDraftService{Key: "rack-dfw"})
		err := k8sClient.Update(ctx, d)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
	})

	// The staff portal lists held drafts across every organization, so the
	// API server has to pick them out.
	It("lists drafts by phase", func() {
		for name, phase := range map[string]billingv1alpha1.InvoiceDraftPhase{
			"phase-held": billingv1alpha1.InvoiceDraftPhaseHeld, "phase-sent": billingv1alpha1.InvoiceDraftPhaseSent,
		} {
			d := draft(name)
			Expect(k8sClient.Create(ctx, d)).To(Succeed())
			d.Status.Phase = phase
			Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		}
		var held billingv1alpha1.InvoiceDraftList
		Expect(k8sClient.List(ctx, &held, client.InNamespace(ns), client.MatchingFields{"status.phase": "Held"})).To(Succeed())
		Expect(held.Items).To(HaveLen(1))
		Expect(held.Items[0].Name).To(Equal("phase-held"))
	})
})
