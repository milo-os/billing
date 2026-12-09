// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// PriceListReconciler running under a manager against a real API server: it
// reads service-catalog's kinds unstructured, follows the default Offer, and
// writes status through the status subresource.
var _ = Describe("PriceListReconciler", Ordered, func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: billingv1alpha1.PublicPriceListName}

	get := func() *billingv1alpha1.PriceList {
		var pl billingv1alpha1.PriceList
		if err := k8sClient.Get(ctx, key, &pl); err != nil {
			return &billingv1alpha1.PriceList{}
		}
		return &pl
	}
	ready := func() *metav1.Condition {
		return apimeta.FindStatusCondition(get().Status.Conditions, ConditionTypeReady)
	}

	It("says why it has no prices while no default Offer is set", func() {
		Expect(k8sClient.Create(ctx, publicPriceList())).To(Succeed())
		Expect(k8sClient.Create(ctx, billingService())).To(Succeed())
		Expect(k8sClient.Create(ctx, billingServiceConfiguration(""))).To(Succeed())

		Eventually(func() string {
			if c := ready(); c != nil && c.Status == metav1.ConditionFalse {
				return c.Reason
			}
			return ""
		}, "10s", "100ms").Should(Equal("DefaultOfferUnset"))
		Expect(get().Status.Sections).To(BeEmpty())
	})

	It("says so when the default Offer doesn't exist", func() {
		cfg := billingServiceConfiguration("e2e-payg-v1")
		existing := cfg.DeepCopy()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), existing)).To(Succeed())
		existing.Object["spec"].(map[string]any)["defaultOffer"] = "e2e-payg-v1"
		Expect(k8sClient.Update(ctx, existing)).To(Succeed())

		Eventually(func() string {
			if c := ready(); c != nil {
				return c.Reason
			}
			return ""
		}, "10s", "100ms").Should(Equal("OfferNotFound"))
	})

	It("resolves prices once the default Offer exists", func() {
		Expect(k8sClient.Create(ctx, namedOffer("e2e-payg-v1"))).To(Succeed())

		Eventually(func() bool {
			return apimeta.IsStatusConditionTrue(get().Status.Conditions, ConditionTypeReady)
		}, "10s", "100ms").Should(BeTrue())

		pl := get()
		Expect(pl.Status.OfferRef).NotTo(BeNil())
		Expect(pl.Status.OfferRef.Name).To(Equal("e2e-payg-v1"))
		Expect(pl.Status.ResolvedAt).NotTo(BeNil())
		Expect(pl.Status.ObservedGeneration).To(Equal(pl.Generation))
		Expect(pl.Status.Sections).To(HaveLen(2))
		Expect(pl.Status.Sections[1].Items).To(HaveLen(4))
		Expect(pl.Status.HiddenPrices).To(HaveLen(2))
		Expect(apimeta.IsStatusConditionTrue(pl.Status.Conditions, ConditionTypeComplete)).To(BeTrue())
	})

	It("follows a change to the list's spec", func() {
		pl := get()
		pl.Spec.HiddenPrices = []billingv1alpha1.PriceListPriceSelector{byMetric("assistant-tokens")}
		Expect(k8sClient.Update(ctx, pl)).To(Succeed())

		Eventually(func() string {
			if c := apimeta.FindStatusCondition(get().Status.Conditions, ConditionTypeComplete); c != nil {
				return c.Reason
			}
			return ""
		}, "10s", "100ms").Should(Equal("UnlistedPrices"))
		Expect(get().Status.UnlistedPrices).To(HaveLen(1))
		// Flagging doesn't stop the list being served.
		Expect(apimeta.IsStatusConditionTrue(get().Status.Conditions, ConditionTypeReady)).To(BeTrue())
	})

	It("keeps its last prices when the default Offer goes away", func() {
		before := get().Status.Sections
		Expect(before).NotTo(BeEmpty())

		var offer billingv1alpha1.Offer
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "e2e-payg-v1"}, &offer)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &offer)).To(Succeed())

		Eventually(func() string {
			if c := ready(); c != nil && c.Status == metav1.ConditionFalse {
				return c.Reason
			}
			return ""
		}, "10s", "100ms").Should(Equal("OfferNotFound"))
		Expect(get().Status.Sections).To(Equal(before))
	})
})
