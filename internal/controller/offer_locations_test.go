// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// One price on an Offer at two places is snapshotted as two lines, each
// with its own place, key and quantity.
func TestOfferReconcile_SnapshotsLocations(t *testing.T) {
	rack := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "rack-v1", Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
			Currency: "USD", Amount: "1000", Locations: []billingv1alpha1.PricingLocation{{Name: "dal-1"}, {Name: "chi-1"}},
		},
	}
	offer := gaOffer()
	offer.Spec.ChargeTypes = []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeRecurring}
	offer.Spec.ServicePricingRefs = []billingv1alpha1.ServicePricingRef{
		{Name: "rack-v1", Location: "dal-1", Quantity: 2}, {Name: "rack-v1", Location: "chi-1"},
	}
	var got []string
	for _, sp := range reconcileOffer(t, rack, offer).Spec.ServicePricings {
		got = append(got, strings.Join([]string{sp.Name, sp.Location, sp.Key, string(rune('0' + sp.Quantity))}, " "))
	}
	if want := []string{"rack-v1 dal-1 rack-v1-dal-1 2", "rack-v1 chi-1 rack-v1-chi-1 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot = %q, want %q", got, want)
	}
}

// The account lists a fee once for each place, with its own discount.
func TestAccountLinesByLocation(t *testing.T) {
	at := func(location string, quantity, discount int32) billingv1alpha1.ServicePricingSnapshot {
		sp := fee("rack-v1", "Colocation Rack", billingv1alpha1.ChargeTypeRecurring, "1000")
		sp.Location, sp.Key, sp.Quantity = location, "rack-v1-"+location, quantity
		sp.Discount = &billingv1alpha1.Discount{Percentage: discount}
		return sp
	}
	support := fee("support-v1", "Support", billingv1alpha1.ChargeTypeRecurring, "500")
	support.Key = "support-v1"
	offer := publishedOffer("acme", billingv1alpha1.OfferLaunchStageGA, at("dal-1", 2, 10), at("chi-1", 1, 0), support)

	type line struct {
		key, location string
		n             int32
	}
	var fees, prices, discounts []line
	contract := accountContract(contractEntitlement("acme", runDay("2026-12-15")), offer, 1, runDay("2026-12-16"))
	for _, f := range contract.Fees {
		fees = append(fees, line{f.Key, f.Location, f.Quantity})
	}
	for _, p := range accountPrices(offer) {
		prices = append(prices, line{p.Key, p.Location, p.Quantity})
	}
	for _, d := range accountDiscounts(offer) {
		discounts = append(discounts, line{d.Key, d.Location, d.Percentage})
	}
	// A key that's only the price's name isn't repeated.
	if want := []line{{"rack-v1-dal-1", "dal-1", 2}, {"rack-v1-chi-1", "chi-1", 1}, {"", "", 1}}; !reflect.DeepEqual(fees, want) || !reflect.DeepEqual(prices, want) {
		t.Errorf("fees = %v, prices = %v, want %v", fees, prices, want)
	}
	if want := []line{{"rack-v1-dal-1", "dal-1", 10}, {"rack-v1-chi-1", "chi-1", 0}, {"", "", 0}}; !reflect.DeepEqual(discounts, want) {
		t.Errorf("discounts = %v, want %v", discounts, want)
	}
}

// Each place is billed as its own service: changing one leaves the other.
func TestInvoiceRunBillsEachLocation(t *testing.T) {
	cl := switched(t)
	ctx := context.Background()
	var offer billingv1alpha1.Offer
	if err := cl.Get(ctx, types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	dallas, chicago := *offer.Spec.ServicePricings[0].DeepCopy(), *offer.Spec.ServicePricings[0].DeepCopy()
	dallas.Location, dallas.Key, dallas.Quantity = "dal-1", "rack-v1-dal-1", 2
	chicago.Location, chicago.Key, chicago.Quantity = "chi-1", "rack-v1-chi-1", 1
	offer.Spec.ServicePricings = []billingv1alpha1.ServicePricingSnapshot{dallas, chicago}
	if err := cl.Update(ctx, &offer); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-15T01:00:00Z")
	want := "Service Colocation Rack · chi-1 1000.00 2027-01-15/2027-02-15\nService Colocation Rack · dal-1 2000.00 2027-01-15/2027-02-15"
	if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); got != want {
		t.Fatalf("first invoice:\n%s\nwant:\n%s", got, want)
	}

	// Two more racks in Chicago.
	amended := offer.DeepCopy()
	amended.ObjectMeta = metav1.ObjectMeta{Name: "acme-v2"}
	amended.Spec.ServicePricings[1].Quantity = 3
	if err := cl.Create(ctx, amended); err != nil {
		t.Fatal(err)
	}
	be := getEntitlement(t, cl)
	be.Status.Offers = append(be.Status.Offers, billingv1alpha1.OfferPeriod{Name: "acme-v2", From: metav1.NewTime(runDay("2027-01-20"))})
	if err := cl.Status().Update(ctx, be); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-20T01:00:00Z")
	want = "Service Colocation Rack · chi-1 3000.00 2027-02-15/2027-03-15\nService Colocation Rack · dal-1 2000.00 2027-02-15/2027-03-15"
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != want {
		t.Errorf("next invoice:\n%s\nwant:\n%s", got, want)
	}
}

// The API server takes one price more than once on an Offer, which the
// webhook keeps to one for each key.
var _ = Describe("Offer CRD lines", func() {
	It("takes one price at two locations", func() {
		ctx := context.Background()
		offer := &billingv1alpha1.Offer{
			ObjectMeta: metav1.ObjectMeta{Name: "two-locations"},
			Spec: billingv1alpha1.OfferSpec{
				ChargeTypes: []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeRecurring}, LaunchStage: billingv1alpha1.OfferLaunchStageDraft,
				ServicePricingRefs: []billingv1alpha1.ServicePricingRef{{Name: "rack-v1", Location: "dal-1"}, {Name: "rack-v1", Location: "chi-1"}},
			},
		}
		want := offer.Spec.DeepCopy()
		Expect(k8sClient.Create(ctx, offer)).To(Succeed())
		var got billingv1alpha1.Offer
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(offer), &got)).To(Succeed())
		Expect(apiequality.Semantic.DeepEqual(got.Spec.ServicePricingRefs, want.ServicePricingRefs)).To(BeTrue())
		Expect(k8sClient.Delete(ctx, &got)).To(Succeed())
	})
})
