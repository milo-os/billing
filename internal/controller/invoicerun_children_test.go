// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

// powerUsage reports CPU usage of 20.00 for any period, and the account's
// peak power in kW for a period starting on each date in peak. The provider
// prices the power at its own rate, which billing must not bill.
type powerUsage struct {
	peak     map[string]string
	complete time.Time
	queries  []string
}

func (u *powerUsage) PriceUsage(_ context.Context, _ types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	u.queries = append(u.queries, p.String())
	lines := []usagev1alpha1.PricedUsageLine{{
		Offer: offers[0].Name, ServiceKey: "cpu", ServicePricing: "cpu-v1", MeterDefinition: "cpu-hours",
		StartTime: metav1.NewTime(p.Start), EndTime: metav1.NewTime(p.End),
		Quantity: "20", Unit: "vcpu-hour", AmountBeforeDiscounts: "20", DiscountAmount: "0", Amount: "20", Currency: "USD",
	}}
	if peak, ok := u.peak[p.Start.Format(time.DateOnly)]; ok {
		lines = append(lines, usagev1alpha1.PricedUsageLine{
			Offer: offers[0].Name, ServiceKey: "power-overage", ServicePricing: "power-overage-v1", MeterDefinition: "power-kw",
			StartTime: metav1.NewTime(p.Start), EndTime: metav1.NewTime(p.End),
			Quantity: peak, Unit: "kW", AmountBeforeDiscounts: "999", DiscountAmount: "0", Amount: "999", Currency: "USD",
		})
	}
	return lines, u.complete, nil
}

// A child service bills what's above its master's commitment over the
// master's period, under the master, once; its usage is never billed as
// the account's usage; and usage that arrives late tops it up.
func TestInvoiceRunBillsChildOverage(t *testing.T) {
	cl := switched(t)
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings[0].Spec.PricingUnit = "kW"
	offer.Spec.ServicePricings = append(offer.Spec.ServicePricings, billingv1alpha1.ServicePricingSnapshot{
		Name: "power-overage-v1", Key: "power-overage", ParentKey: "rack",
		Discount: &billingv1alpha1.Discount{Percentage: 10},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeUsage, DisplayName: "Power Overage", SKU: "PWR-OVERAGE",
			Metric: "power-kw", PricingUnit: "kW", Rates: []billingv1alpha1.PricingRate{{Flat: "150"}},
		},
	})
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}, complete: runDay("2027-01-10")}

	// The first invoice bills the rack in advance, and no overage: the
	// rack's first period hasn't ended.
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	if got, want := showDraft(getDraft(t, cl, "acme-2027-01-15")), "Service Colocation Rack 2000.00 2027-01-15/2027-02-15"; got != want {
		t.Fatalf("first draft:\n%s\nwant:\n%s", got, want)
	}
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")

	// The next bills January's 1.5 kW above the 2 kW committed, under the
	// rack, at billing's rate less the discount, and the provider's price
	// for the power isn't billed as usage.
	reconcileRun(t, cl, usage, "2027-01-15T01:00:01Z")
	next := getDraft(t, cl, "acme-2027-02-15")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Usage Power Overage, above 2 kW committed 225.00 2027-01-15/2027-02-15",
		"Usage Compute 20.00 2027-01-15/2027-02-15",
	}, "\n")
	if got := showDraft(next); got != want {
		t.Fatalf("next draft:\n%s\nwant:\n%s", got, want)
	}
	over := next.Spec.Lines[1]
	if over.ParentKey != "rack" || over.ServiceKey != "power-overage" || over.Quantity != "1.5" || over.Unit != "kW" ||
		over.Discount != "22.50" || over.SKU != "PWR-OVERAGE" || over.ServicePricing != "power-overage-v1" {
		t.Errorf("overage line = %+v", over)
	}

	// It goes out once usage is in; the next bills February, and the
	// half kW that arrived late for January.
	usage.complete = runDay("2027-02-15T02:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-15T04:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", got.Status.Phase)
	}
	usage.peak = map[string]string{"2027-01-15": "4", "2027-02-15": "1"}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	want = strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Power Overage, above 2 kW committed, usage that arrived after its invoice 75.00 2027-01-15/2027-02-15",
		"Usage Compute 20.00 2027-02-15/2027-03-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Fatalf("March draft:\n%s\nwant:\n%s", got, want)
	}
}

// A child service's lines follow its master's, after any already there.
func TestUnderParents(t *testing.T) {
	line := func(source billingv1alpha1.InvoiceLineSource, key, parent string) billingv1alpha1.InvoiceLine {
		return billingv1alpha1.InvoiceLine{Source: source, ServiceKey: key, ParentKey: parent, Description: key}
	}
	svc, use := billingv1alpha1.InvoiceLineSourceService, billingv1alpha1.InvoiceLineSourceUsage
	got := underParents([]billingv1alpha1.InvoiceLine{
		line(svc, "rack-dfw", ""), line(svc, "rack-chi", ""), line(use, "cpu", ""),
		line(use, "power-dfw", "rack-dfw"), line(use, "bw-dfw", "rack-dfw"), line(use, "power-ord", "rack-ord"),
	})
	var keys []string
	for _, l := range got {
		keys = append(keys, l.ServiceKey)
	}
	if want := "rack-dfw power-dfw bw-dfw rack-chi cpu power-ord"; strings.Join(keys, " ") != want {
		t.Errorf("order = %s, want %s", strings.Join(keys, " "), want)
	}
}
