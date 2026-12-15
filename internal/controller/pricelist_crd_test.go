// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The PriceList CRD's own rules on items, checked by the API server.
var _ = Describe("PriceList items", func() {
	ctx := context.Background()

	list := func(name string, item billingv1alpha1.PriceListItem) *billingv1alpha1.PriceList {
		return &billingv1alpha1.PriceList{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: billingv1alpha1.PriceListSpec{Sections: []billingv1alpha1.PriceListSection{
				{Name: "network", Title: "Networking", Items: []billingv1alpha1.PriceListItem{item}},
			}},
		}
	}
	ref := &billingv1alpha1.PriceListPriceRef{
		PriceListPriceSelector: billingv1alpha1.PriceListPriceSelector{Metric: "networking.datumapis.com/egress"},
	}

	It("accepts a priced item with a Contact us amount", func() {
		Expect(k8sClient.Create(ctx, list("crd-priced", billingv1alpha1.PriceListItem{
			Name: "egress", Kind: billingv1alpha1.PriceListItemKindPriced, Title: "Egress data",
			Price: ref, ContactUsAbove: "100000",
		}))).To(Succeed())
	})

	It("accepts announced and free items", func() {
		Expect(k8sClient.Create(ctx, list("crd-announced", billingv1alpha1.PriceListItem{
			Name: "gslb", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "GSLB",
			AnnouncedPrice: "$0.50 per zone per month", Badge: "Soon",
		}))).To(Succeed())
		Expect(k8sClient.Create(ctx, list("crd-free", billingv1alpha1.PriceListItem{
			Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress", FreeLabel: "Always free",
		}))).To(Succeed())
	})

	DescribeTable("refuses an item whose fields don't match its kind",
		func(name string, item billingv1alpha1.PriceListItem, message string) {
			err := k8sClient.Create(ctx, list(name, item))
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("priced without a price", "crd-no-price",
			billingv1alpha1.PriceListItem{Name: "egress", Kind: billingv1alpha1.PriceListItemKindPriced, Title: "Egress"},
			"price is required for a Priced item"),
		Entry("free with a price", "crd-free-price",
			billingv1alpha1.PriceListItem{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress", Price: ref},
			"price is required for a Priced item and not allowed otherwise"),
		Entry("announced without its price", "crd-announced-empty",
			billingv1alpha1.PriceListItem{Name: "gslb", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "GSLB"},
			"announcedPrice is required for an Announced item"),
		Entry("Contact us on a free item", "crd-free-contact",
			billingv1alpha1.PriceListItem{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress", ContactUsAbove: "10"},
			"contactUsAbove is only allowed on a Priced item"),
		Entry("price naming both a metric and a ServicePricing", "crd-both-refs",
			billingv1alpha1.PriceListItem{Name: "egress", Kind: billingv1alpha1.PriceListItemKindPriced, Title: "Egress",
				Price: &billingv1alpha1.PriceListPriceRef{PriceListPriceSelector: billingv1alpha1.PriceListPriceSelector{
					Metric: "networking.datumapis.com/egress", ServicePricing: "egress-v1"}}},
			"exactly one of metric or servicePricing must be set"),
		Entry("price naming neither", "crd-no-refs",
			billingv1alpha1.PriceListItem{Name: "egress", Kind: billingv1alpha1.PriceListItemKindPriced, Title: "Egress",
				Price: &billingv1alpha1.PriceListPriceRef{}},
			"exactly one of metric or servicePricing must be set"),
		Entry("free label on a priced item", "crd-priced-label",
			billingv1alpha1.PriceListItem{Name: "egress", Kind: billingv1alpha1.PriceListItemKindPriced, Title: "Egress", Price: ref, FreeLabel: "Free"},
			"freeLabel is only allowed on a Free item"),
	)
})
