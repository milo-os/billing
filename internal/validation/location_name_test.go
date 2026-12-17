// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestLocationDisplayName(t *testing.T) {
	dallas := testLocation("us-central-1", "datum-managed", "")
	_ = unstructured.SetNestedStringMap(dallas.Object, map[string]string{"topology.datum.net/city": "Dallas"}, "spec", "topology")
	c := newPricingClient(dallas, testLocation("chi-1", "datum-colocation", ""))
	for name, want := range map[string]string{"us-central-1": "Dallas", "chi-1": "chi-1", "closed-1": "closed-1"} {
		if got, err := LocationDisplayName(context.Background(), c, name); err != nil || got != want {
			t.Errorf("%s is called %q (%v), want %q", name, got, err, want)
		}
	}

	// One that can't be read isn't given another name.
	down := interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("timeout")
		},
	})
	if got, err := LocationDisplayName(context.Background(), down, "us-central-1"); err == nil {
		t.Errorf("a Location that can't be read is called %q", got)
	}
}

func TestCompleteStaffLineAtALocation(t *testing.T) {
	setup := staffLinePricing("rack-setup-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, DisplayName: "Colocation Rack Setup", Amount: "500",
	})
	for description, want := range map[string]string{"": "Colocation Rack Setup · Dallas", "Setup, GPU racks": "Setup, GPU racks"} {
		line := billingv1alpha1.InvoiceLine{ServicePricing: setup.Name, Quantity: "1", Description: description, Location: "us-central-1"}
		if errs := CompleteStaffLine(&line, setup, "Dallas", staffDays("2027-01-15", "2027-02-15"), field.NewPath("line")); len(errs) > 0 || line.Description != want {
			t.Errorf("description %q: %q (%v), want %q", description, line.Description, errs, want)
		}
	}
}
