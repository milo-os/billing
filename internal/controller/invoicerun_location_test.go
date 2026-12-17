// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// One price at two places is a line for each, saying where it is and
// carrying its Location. Usage isn't at one.
func TestInvoiceRunLinesSayWhere(t *testing.T) {
	cl := newAccount(t, "2026-12-15", contractFrom("2026-12-15"))
	for name, city := range map[string]string{"us-central-1": "Dallas", "chi-1": ""} {
		loc := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		loc.SetGroupVersionKind(schema.GroupVersionKind{Group: "locations.miloapis.com", Version: "v1alpha1", Kind: "Location"})
		loc.SetName(name)
		if city != "" {
			_ = unstructured.SetNestedStringMap(loc.Object, map[string]string{"topology.datum.net/city": city}, "spec", "topology")
		}
		if err := cl.Create(context.Background(), loc); err != nil {
			t.Fatal(err)
		}
	}
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	rack := offer.Spec.ServicePricings[0]
	dallas, chicago := *rack.DeepCopy(), *rack.DeepCopy()
	dallas.Key, dallas.Location = "", "us-central-1"
	chicago.Key, chicago.Location, chicago.Quantity = "", "chi-1", 1
	offer.Spec.ServicePricings = append([]billingv1alpha1.ServicePricingSnapshot{dallas, chicago}, offer.Spec.ServicePricings[1:]...)
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}

	usage := &usageAt{at: nil}
	reconcileRun(t, cl, usage, "2026-12-10T09:00:00Z")
	reconcileRun(t, cl, usage, "2026-12-10T09:00:01Z")
	draft := onlyUpcoming(t, cl, "2026-12-15")
	want := "Service Colocation Rack · chi-1 1000.00 2026-12-15/2027-01-15\nService Colocation Rack · Dallas 2000.00 2026-12-15/2027-01-15"
	if got := showDraft(draft); got != want {
		t.Fatalf("draft:\n%s\nwant:\n%s", got, want)
	}
	for i, location := range []string{"chi-1", "us-central-1"} {
		if l := draft.Spec.Lines[i]; l.Location != location {
			t.Errorf("%s is at %q, want %q", l.Description, l.Location, location)
		}
	}

	// The customer's Invoice says so too, for the invoicing provider.
	if inv := invoiceFromDraft(draft, &billingv1alpha1.BillingAccount{}); inv.Spec.Lines[1].Location != "us-central-1" {
		t.Errorf("the invoice line is at %q", inv.Spec.Lines[1].Location)
	}
}
