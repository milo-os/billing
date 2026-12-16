// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The staff portal lists held drafts across every organization, so the API
// server has to filter them.
var _ = Describe("InvoiceDraft CRD", func() {
	It("lists drafts by phase", func() {
		ctx := context.Background()
		ns := "invoicedraft-crd"
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())
		for name, phase := range map[string]billingv1alpha1.InvoiceDraftPhase{
			"held": billingv1alpha1.InvoiceDraftPhaseHeld, "sent": billingv1alpha1.InvoiceDraftPhaseSent,
		} {
			d := &billingv1alpha1.InvoiceDraft{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
				Spec: billingv1alpha1.InvoiceDraftSpec{
					BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
					Date:              metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
				},
			}
			Expect(k8sClient.Create(ctx, d)).To(Succeed())
			d.Status.Phase = phase
			Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
		}

		var held billingv1alpha1.InvoiceDraftList
		Expect(k8sClient.List(ctx, &held, client.InNamespace(ns), client.MatchingFields{"status.phase": "Held"})).To(Succeed())
		Expect(held.Items).To(HaveLen(1))
		Expect(held.Items[0].Name).To(Equal("held"))
	})
})
