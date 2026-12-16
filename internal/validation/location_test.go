// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// recurringPrice is a monthly price sold at locations, or anywhere without any.
func recurringPrice(name string, locations ...string) *billingv1alpha1.ServicePricing {
	return &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: billingv1alpha1.DefaultServicePricingNamespace},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
			Currency: "USD", Amount: "1000", Locations: soldAt(locations...),
		},
	}
}

// An Offer line is supplied where its price is sold, or anywhere billing
// sells from when the price doesn't say.
func TestValidateOfferLineLocations(t *testing.T) {
	c := newPricingClient(
		testLocation("us-central-1", "datum-managed", ""),
		testLocation("us-east-1", "datum-managed", ""),
		testLocation("chi-1", "datum-colocation", ""),
		testLocation("customer-dc", "acme-own", ""),
		recurringPrice("rack-v1", "us-central-1", "chi-1", "closed-1"),
		recurringPrice("support-v1"),
		cpuPricing("cpu-v1", "0.025"),
	)
	type ref = billingv1alpha1.ServicePricingRef
	for _, tc := range []struct {
		name    string
		refs    []ref
		wantErr string
	}{
		{"one price at two places", []ref{{Name: "rack-v1", Location: "us-central-1", Quantity: 2}, {Name: "rack-v1", Location: "chi-1"}}, ""},
		{"a price sold anywhere, nowhere in particular", []ref{{Name: "support-v1"}}, ""},
		{"a price sold anywhere, somewhere", []ref{{Name: "support-v1", Location: "us-east-1"}}, ""},
		{"no place for a price sold at some", []ref{{Name: "rack-v1"}}, "rack-v1 is sold at chi-1, closed-1, us-central-1; say which"},
		{"a place it isn't sold at", []ref{{Name: "rack-v1", Location: "us-east-1"}}, "rack-v1 isn't sold there"},
		{"a place that has gone", []ref{{Name: "rack-v1", Location: "closed-1"}}, "no Location has this name"},
		{"a customer's own place", []ref{{Name: "support-v1", Location: "customer-dc"}}, "billing doesn't sell from"},
		{"usage", []ref{{Name: "cpu-v1", Location: "us-east-1"}}, "only a OneTime or Recurring fee is at a location"},
		{"a price that isn't there yet", []ref{{Name: "later-v1", Location: "mars-1"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer := newDraftOffer("acme")
			offer.Spec.ServicePricingRefs = tc.refs
			got := ValidateOfferServicePricingRefs(context.Background(), c, offer, sellFrom).ToAggregate()
			switch {
			case tc.wantErr == "" && got != nil:
				t.Errorf("unexpected error: %v", got)
			case tc.wantErr != "" && (got == nil || !strings.Contains(got.Error(), tc.wantErr)):
				t.Errorf("error = %v, want it to contain %q", got, tc.wantErr)
			}
		})
	}
}

// A line's key is its price, with its location, so one price at two places
// is two services.
func TestServiceKeyWithLocation(t *testing.T) {
	type ref = billingv1alpha1.ServicePricingRef
	long := strings.Repeat("rack-space-", 5) + "v1" // 57 characters
	for _, tc := range []struct {
		ref  ref
		want string
	}{
		{ref{Name: "rack-v1"}, "rack-v1"},
		{ref{Name: "rack-v1", Location: "us-central-1"}, "rack-v1-us-central-1"},
		{ref{Name: "rack-v1", Location: "us-central-1", Key: "rack"}, "rack"},
	} {
		if got := ServiceKey(tc.ref); got != tc.want {
			t.Errorf("%+v: key %q, want %q", tc.ref, got, tc.want)
		}
	}
	east, west := ServiceKey(ref{Name: long, Location: "us-east-1"}), ServiceKey(ref{Name: long, Location: "us-west-1"})
	if len(east) > maxServiceKey || len(west) > maxServiceKey || east == west || !strings.HasPrefix(east, "rack-space-rack-space-") {
		t.Errorf("long keys %q and %q, want two that fit", east, west)
	}

	// The snapshot has the same key, saved or not.
	if got := SnapshotServiceKey(billingv1alpha1.ServicePricingSnapshot{Name: "rack-v1", Location: "chi-1"}); got != "rack-v1-chi-1" {
		t.Errorf("snapshot key %q", got)
	}

	offer := newDraftOffer("acme")
	offer.Spec.ChargeTypes = []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeRecurring}
	offer.Spec.ServicePricingRefs = []ref{{Name: "rack-v1", Location: "chi-1"}, {Name: "rack-v1", Location: "dal-1"}}
	if errs := ValidateOfferCreate(offer); len(errs) > 0 {
		t.Errorf("one price at two places: %v", errs)
	}
	offer.Spec.ServicePricingRefs[1].Location = "chi-1"
	if errs := ValidateOfferCreate(offer); len(errs) != 1 || errs[0].Field != "spec.servicePricingRefs[1].key" {
		t.Errorf("the same price twice at one place: %v, want it refused", errs)
	}
}
