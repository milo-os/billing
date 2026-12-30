// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

// powerUsage reports CPU usage of 20.00 for any period, and the account's
// peak power in kW for a period starting on each date in peak, on each
// Offer over the period that meters it: every Offer, unless powerOn says
// which. The provider prices the power at its own rate, which billing must
// not bill as overage.
type powerUsage struct {
	peak     map[string]string
	powerOn  map[string]bool
	complete time.Time
	queries  []string
	// starts is when each query started.
	starts []string
}

func (u *powerUsage) PriceUsage(_ context.Context, _ types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	u.queries = append(u.queries, p.String())
	u.starts = append(u.starts, p.Start.Format(time.RFC3339))
	lines := []usagev1alpha1.PricedUsageLine{{
		Offer: offers[0].Name, ServiceKey: "cpu", ServicePricing: "cpu-v1", MeterDefinition: "cpu-hours",
		StartTime: metav1.NewTime(p.Start), EndTime: metav1.NewTime(p.End),
		Quantity: "20", Unit: "vcpu-hour", AmountBeforeDiscounts: "20", DiscountAmount: "0", Amount: "20", Currency: "USD",
	}}
	peak, ok := u.peak[p.Start.Format(time.DateOnly)]
	for _, o := range offers {
		if !ok || u.powerOn != nil && !u.powerOn[o.Name] {
			continue
		}
		lines = append(lines, usagev1alpha1.PricedUsageLine{
			Offer: o.Name, ServiceKey: "power-overage", ServicePricing: "power-overage-v1", MeterDefinition: "power-kw",
			StartTime: o.StartTime, EndTime: o.EndTime,
			Quantity: peak, Unit: "kW", AmountBeforeDiscounts: "999", DiscountAmount: "0", Amount: "999", Currency: "USD",
		})
	}
	return lines, u.complete, nil
}

// powerOverage is the account's power overage line: a child of its racks,
// at 150.00 a kW with 10% off.
func powerOverage() billingv1alpha1.ServicePricingSnapshot {
	return billingv1alpha1.ServicePricingSnapshot{
		Name: "power-overage-v1", Key: "power-overage", ParentKey: "rack",
		Discount: &billingv1alpha1.Discount{Percentage: 10},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeUsage, DisplayName: "Power Overage", SKU: "PWR-OVERAGE",
			Metric: "power-kw", PricingUnit: "kW", Rates: []billingv1alpha1.PricingRate{{Flat: "150"}},
		},
	}
}

// committedPower makes the account's racks 2 kW of committed power, with
// power overage as their child when child is set.
func committedPower(t *testing.T, cl client.Client, child bool) {
	t.Helper()
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings[0].Spec.PricingUnit = "kW"
	if child {
		offer.Spec.ServicePricings = append(offer.Spec.ServicePricings, powerOverage())
	}
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
}

// moveTo moves the account onto a copy of acme-v1, changed by change, from.
func moveTo(t *testing.T, cl client.Client, name, from string, change func(*billingv1alpha1.Offer)) {
	t.Helper()
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	next := offer.DeepCopy()
	next.ObjectMeta = metav1.ObjectMeta{Name: name}
	change(next)
	if err := cl.Create(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	be := getEntitlement(t, cl)
	be.Status.Offers = append(be.Status.Offers, billingv1alpha1.OfferPeriod{Name: name, From: metav1.NewTime(runDay(from))})
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
}

// withoutChild drops the power overage line from an Offer.
func withoutChild(o *billingv1alpha1.Offer) {
	o.Spec.ServicePricings = slices.DeleteFunc(o.Spec.ServicePricings, func(sp billingv1alpha1.ServicePricingSnapshot) bool {
		return sp.ParentKey != ""
	})
}

// A child service bills what's above its master's commitment over the
// master's period, under the master, once; its usage is never billed as
// the account's usage; and usage that arrives late tops it up.
func TestInvoiceRunBillsChildOverage(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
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

// toFebruary runs the account to its 15 February invoice and sends it.
// With unmeasured set, it's held instead for a child period billing
// couldn't measure, and staff release it.
func toFebruary(t *testing.T, cl client.Client, usage *powerUsage, unmeasured ...string) {
	t.Helper()
	usage.complete = runDay("2027-01-10")
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-01-15T01:00:01Z")
	usage.complete = runDay("2027-02-15T02:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-15T04:00:00Z")
	got := getDraft(t, cl, "acme-2027-02-15")
	if len(unmeasured) > 0 {
		if got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Status.Holds) != 1 ||
			got.Status.Holds[0].Check != InvoiceDraftHoldChildNotMeasured || !strings.Contains(got.Status.Holds[0].Message, unmeasured[0]) {
			t.Fatalf("15 February: phase %s, holds %+v; want held for %s", got.Status.Phase, got.Status.Holds, unmeasured[0])
		}
		// Released, it's sent as it is.
		got.Spec.Release = true
		if err := cl.Update(context.Background(), got); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("15 February: phase = %s, want Frozen\n%s", got.Status.Phase, showDraft(got))
	}
}

// A child is measured over a master period only when it was on the
// account for all of it. Dropped part way through a period, while its
// master carries on, it bills nothing for that period or after.
func TestInvoiceRunStopsOverageWhenTheChildIsDropped(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-02-01", withoutChild)
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5", "2027-02-15": "3.5"}, powerOn: map[string]bool{"acme-v1": true}}
	toFebruary(t, cl, usage, "power-overage from 2027-01-15 to 2027-02-14")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Power") {
		t.Fatalf("15 February bills power for a period the child was dropped in:\n%s", got)
	}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Compute 20.00 2027-02-15/2027-03-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Fatalf("March draft:\n%s\nwant:\n%s", got, want)
	}
}

// Added part way through a master period, a child is measured from the
// next one, so usage billed as plain usage before it's never measured
// again as overage.
func TestInvoiceRunStartsOverageFromTheNextMasterPeriod(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, false)
	moveTo(t, cl, "acme-v2", "2027-02-01", func(o *billingv1alpha1.Offer) {
		o.Spec.ServicePricings = append(o.Spec.ServicePricings, powerOverage())
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5", "2027-02-15": "4"}, powerOn: map[string]bool{"acme-v2": true}}
	toFebruary(t, cl, usage, "power-overage from 2027-01-15 to 2027-02-14")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Power") {
		t.Fatalf("15 February measures power from before the child was on:\n%s", got)
	}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Power Overage, above 2 kW committed 300.00 2027-02-15/2027-03-15",
		"Usage Compute 20.00 2027-02-15/2027-03-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Fatalf("March draft:\n%s\nwant:\n%s", got, want)
	}
}

// Offers count from the day the account moves onto them, as their services
// do: a child added during the day its master's period starts is on for
// the whole period.
func TestInvoiceRunMeasuresAChildAddedDuringTheDay(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, false)
	moveTo(t, cl, "acme-v2", "2027-01-15T10:30:00Z", func(o *billingv1alpha1.Offer) {
		o.Spec.ServicePricings = append(o.Spec.ServicePricings, powerOverage())
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}, powerOn: map[string]bool{"acme-v2": true}}
	toFebruary(t, cl, usage)
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); !strings.Contains(got, "Power Overage, above 2 kW committed 225.00 2027-01-15/2027-02-15") {
		t.Fatalf("15 February has no overage for the period the child was added on the first day of:\n%s", got)
	}
}

// A key moved from plain usage to a child during the first day of its
// master's period is measured from the moment it moved: the usage before
// that is billed once, as plain usage on the Offer before.
func TestInvoiceRunMeasuresAKeyMovedToAChildFromTheMove(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, false)
	var v1 billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &v1); err != nil {
		t.Fatal(err)
	}
	plain := powerOverage()
	plain.ParentKey = ""
	v1.Spec.ServicePricings = append(v1.Spec.ServicePricings, plain)
	if err := cl.Update(context.Background(), &v1); err != nil {
		t.Fatal(err)
	}
	moveTo(t, cl, "acme-v2", "2027-01-15T10:30:00Z", func(o *billingv1alpha1.Offer) {
		for i := range o.Spec.ServicePricings {
			if o.Spec.ServicePricings[i].Key == "power-overage" {
				o.Spec.ServicePricings[i].ParentKey = "rack"
			}
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
	toFebruary(t, cl, usage)
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Usage Power Overage, above 2 kW committed 225.00 2027-01-15/2027-02-15",
		"Usage Compute 20.00 2027-01-15/2027-02-15",
		"Usage Power Overage 999.00 2027-01-15/2027-01-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != want {
		t.Fatalf("15 February:\n%s\nwant:\n%s", got, want)
	}
	if !slices.Contains(usage.starts, "2027-01-15T10:30:00Z") {
		t.Errorf("overage wasn't measured from the move: queries started at %v", usage.starts)
	}

	// The morning's plain usage doesn't stop late overage after the move
	// being billed on the next invoice.
	usage.peak = map[string]string{"2027-01-15": "4"}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); !strings.Contains(got, "committed, usage that arrived after its invoice 75.00 2027-01-15/2027-02-15") {
		t.Errorf("March has no late overage for January:\n%s", got)
	}
}

// A child that becomes plain usage during its master period's first day
// was the child's that morning: the period can't be measured, and staff are
// asked about it.
func TestInvoiceRunHoldsForAChildMovedToPlainUsageDuringTheDay(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-01-15T10:30:00Z", func(o *billingv1alpha1.Offer) {
		for i := range o.Spec.ServicePricings {
			o.Spec.ServicePricings[i].ParentKey = ""
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
	toFebruary(t, cl, usage, "power-overage from 2027-01-15 to 2027-02-14")
}

// Moved during a master period's first day between two Offers that both
// have the child, it's measured over the whole period: the morning's usage
// was left out of the usage lines as the child's on the Offer before.
func TestInvoiceRunMeasuresTheWholePeriodAcrossOffersWithTheChild(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-01-15T10:30:00Z", func(*billingv1alpha1.Offer) {})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
	toFebruary(t, cl, usage)
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); !strings.Contains(got, "Power Overage, above 2 kW committed 225.00 2027-01-15/2027-02-15") ||
		strings.Contains(got, "999.00") {
		t.Fatalf("15 February:\n%s", got)
	}
	if slices.Contains(usage.starts, "2027-01-15T10:30:00Z") {
		t.Errorf("overage was measured from the move, not the period's start: queries started at %v", usage.starts)
	}
}

// A new account's first Offer counts from the moment it was made, during
// the day, but its services from that midnight: overage is measured for its
// master's first period.
func TestInvoiceRunMeasuresANewAccountsFirstMasterPeriod(t *testing.T) {
	cl := newAccount(t, "2026-12-15T10:30:00Z", true)
	committedPower(t, cl, true)
	usage := &powerUsage{peak: map[string]string{"2026-12-15": "3.5"}, complete: runDay("2028-01-01")}
	reconcileRun(t, cl, usage, "2026-12-15T11:00:00Z")
	reconcileRun(t, cl, usage, "2026-12-15T11:00:01Z")
	reconcileRun(t, cl, usage, "2026-12-15T11:00:02Z")
	reconcileRun(t, cl, usage, "2026-12-15T11:00:03Z")
	if got := showDraft(onlyUpcoming(t, cl, "2027-01-15")); !strings.Contains(got, "Power Overage, above 2 kW committed 225.00 2026-12-15/2027-01-15") {
		t.Fatalf("15 January has no overage for the first rack period:\n%s", got)
	}
}

// A child moved to another master keeps the master, location and pricing
// it had in each period: late overage for an earlier period is under the
// master it was measured against then.
func TestInvoiceRunKeepsEachPeriodsMaster(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-02-15", func(o *billingv1alpha1.Offer) {
		cage := *o.Spec.ServicePricings[0].DeepCopy()
		cage.Name, cage.Key, cage.Quantity = "cage-v1", "cage", 3
		o.Spec.ServicePricings = append(o.Spec.ServicePricings, cage)
		for i := range o.Spec.ServicePricings {
			if o.Spec.ServicePricings[i].ParentKey != "" {
				o.Spec.ServicePricings[i].ParentKey = "cage"
			}
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
	toFebruary(t, cl, usage)
	usage.peak = map[string]string{"2027-01-15": "4", "2027-02-15": "4"}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	parents := map[string]string{}
	for _, l := range getDraft(t, cl, "acme-2027-03-15").Spec.Lines {
		if l.ServiceKey == "power-overage" {
			parents[l.Period.Start.UTC().Format(time.DateOnly)] = l.ParentKey + " " + l.Amount
		}
	}
	if want := map[string]string{"2027-01-15": "rack 75.00", "2027-02-15": "cage 150.00"}; !maps.Equal(parents, want) {
		t.Errorf("overage by period = %v, want %v", parents, want)
	}
}

// A preview of an Offer change that drops the child part way through a
// master period measures it as the invoice will: not for that period.
func TestChildLineFollowsAProposedOffer(t *testing.T) {
	with := &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: "acme-v1"}, Spec: billingv1alpha1.OfferSpec{
		ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "rack-v1", Key: "rack", Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly, PricingUnit: "kW",
		}}, powerOverage()},
	}}
	without := &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: "acme-v2"}}
	history := []invoicerun.OfferAt{{Offer: with, From: runDay("2026-12-15")}, {Offer: without, From: runDay("2027-01-25")}}
	byName, children := offersAndChildren(history)
	run := &accountRun{
		be:      &billingv1alpha1.BillingEntitlement{Status: billingv1alpha1.BillingEntitlementStatus{Offers: []billingv1alpha1.OfferPeriod{{Name: "acme-v1", From: metav1.NewTime(runDay("2026-12-15"))}}}},
		history: history, offers: byName, children: children,
	}
	cp := invoicerun.ChildPeriod{Child: "power-overage", Parent: "rack", Period: invoicerun.Period{Start: runDay("2027-01-15"), End: runDay("2027-02-15")}}
	if _, _, _, ok, _ := run.childLine(cp); ok {
		t.Error("measured over a period the proposed Offer drops the child in")
	}
	cp.Period = invoicerun.Period{Start: runDay("2026-12-15"), End: runDay("2027-01-15")}
	if offer, _, _, ok, _ := run.childLine(cp); !ok || offer != "acme-v1" {
		t.Errorf("the period before the change: offer %q, ok %v", offer, ok)
	}
}

// A child published before billing checked it, with tiers or in another
// unit from its master, bills as plain usage, as it did before, and never
// holds the invoice.
func TestInvoiceRunBillsAnUnmeasurableChildAsUsage(t *testing.T) {
	for name, change := range map[string]func(*billingv1alpha1.ServicePricingSnapshot){
		"tiered": func(sp *billingv1alpha1.ServicePricingSnapshot) {
			sp.Spec.Rates = []billingv1alpha1.PricingRate{{Tiered: []billingv1alpha1.PricingTierBand{{Rate: "150"}}}}
		},
		"another unit": func(sp *billingv1alpha1.ServicePricingSnapshot) { sp.Spec.PricingUnit = "kWh" },
	} {
		t.Run(name, func(t *testing.T) {
			cl := switched(t)
			committedPower(t, cl, true)
			var offer billingv1alpha1.Offer
			if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
				t.Fatal(err)
			}
			change(&offer.Spec.ServicePricings[2])
			if err := cl.Update(context.Background(), &offer); err != nil {
				t.Fatal(err)
			}
			usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
			toFebruary(t, cl, usage)
			if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); !strings.Contains(got, "Usage Power Overage 999.00 2027-01-15/2027-02-15") || strings.Contains(got, "committed") {
				t.Fatalf("15 February:\n%s", got)
			}
		})
	}
}

// A master period whose child's usage was billed as plain usage, before
// billing measured children, stays billed that way: overage starts with
// the first period nothing was billed for.
func TestInvoiceRunLeavesAPeriodBilledAsUsage(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	freeze(t, cl, "acme-2027-02-15", "2027-02-15", false)
	draft := getDraft(t, cl, "acme-2027-02-15")
	draft.Spec.Lines = []billingv1alpha1.InvoiceLine{{
		Source: billingv1alpha1.InvoiceLineSourceUsage, Description: "Power Overage", ServiceKey: "power-overage", Amount: "900.00",
		Period: &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(runDay("2027-01-15")), End: metav1.NewTime(runDay("2027-02-15"))},
	}}
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5", "2027-02-15": "3.5"}, complete: runDay("2028-01-01")}
	reconcileRun(t, cl, usage, "2027-02-16T09:00:00Z")
	upcoming := onlyUpcoming(t, cl, "2027-03-15")
	got := showDraft(upcoming)
	for _, l := range upcoming.Spec.Lines {
		if l.ParentKey != "" && l.Period.Start.UTC().Equal(runDay("2027-01-15")) {
			t.Errorf("January was billed again as overage:\n%s", got)
		}
	}
	if !strings.Contains(got, "Power Overage, above 2 kW committed 225.00 2027-02-15/2027-03-15") {
		t.Errorf("February has no overage:\n%s", got)
	}
	// What arrives late for it is still billed as plain usage.
	if !strings.Contains(got, "Usage Power Overage, usage that arrived after its invoice 99.00 2027-01-15/2027-02-15") {
		t.Errorf("January's late usage isn't billed as plain usage:\n%s", got)
	}
}

// A child's meter billed as plain usage by another line on an Offer during
// the period isn't measured as overage over it, so it's billed once.
func TestInvoiceRunDoesNotMeasureAMeterBilledAsUsage(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-02-01", func(o *billingv1alpha1.Offer) {
		plain := powerOverage()
		plain.Name, plain.Key, plain.ParentKey = "power-v1", "power", ""
		o.Spec.ServicePricings = append(o.Spec.ServicePricings, plain)
		for i := range o.Spec.ServicePricings {
			if o.Spec.ServicePricings[i].ParentKey != "" {
				o.Spec.ServicePricings[i].Spec.Metric = "power-kw-v2"
			}
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}, powerOn: map[string]bool{"acme-v1": true}}
	toFebruary(t, cl, usage, "power-overage from 2027-01-15 to 2027-02-14")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "committed") {
		t.Errorf("measured overage over a period its meter changed in:\n%s", got)
	}
}

// Overage that rises sharply on the master period before holds the invoice
// for a change in usage.
func TestInvoiceRunHoldsARiseInOverage(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3"}}
	toFebruary(t, cl, usage)
	usage.peak = map[string]string{"2027-01-15": "3", "2027-02-15": "6"}
	usage.complete = runDay("2027-03-15T02:00:00Z")
	checkedRun(t, cl, usage, "2027-03-15T04:00:00Z")
	held := getDraft(t, cl, "acme-2027-03-15")
	if got := holdsOf(held); got != "Held UsageChange" || !strings.Contains(held.Status.Holds[0].Message, "Power Overage overage is up") {
		t.Errorf("15 March is %s %+v, want held for the rise in overage\n%s", got, held.Status.Holds, showDraft(held))
	}
}

// A child moved to another meter during its master period's first day was
// measured with the old one that morning: the period can't be measured with
// either alone, and staff are asked about it.
func TestInvoiceRunHoldsForAMeterChangedDuringTheDay(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-01-15T10:30:00Z", func(o *billingv1alpha1.Offer) {
		for i := range o.Spec.ServicePricings {
			if o.Spec.ServicePricings[i].ParentKey != "" {
				o.Spec.ServicePricings[i].Spec.Metric = "power-kw-v2"
			}
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}}
	toFebruary(t, cl, usage, "power-overage from 2027-01-15 to 2027-02-14")
}

// A preview of an Offer that isn't published reads the child's usage on the
// published Offer that has it on the same meter: the usage provider only
// prices published Offers.
func TestQueryOfferInAPreview(t *testing.T) {
	rack := billingv1alpha1.ServicePricingSnapshot{Name: "rack-v1", Key: "rack", Spec: billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly, PricingUnit: "kW",
	}}
	offer := func(name string, stage billingv1alpha1.OfferLaunchStage, metric string) *billingv1alpha1.Offer {
		child := powerOverage()
		child.Spec.Metric = metric
		return &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: billingv1alpha1.OfferSpec{
			LaunchStage: stage, ServicePricings: []billingv1alpha1.ServicePricingSnapshot{rack, child},
		}}
	}
	cp := invoicerun.ChildPeriod{Child: "power-overage", Parent: "rack"}
	for name, tc := range map[string]struct {
		proposed *billingv1alpha1.Offer
		want     string
		ok       bool
	}{
		"published":                 {proposed: offer("acme-v2", billingv1alpha1.OfferLaunchStageGA, "power-kw"), want: "acme-v2", ok: true},
		"a draft on the same meter": {proposed: offer("acme-v2", billingv1alpha1.OfferLaunchStageDraft, "power-kw"), want: "acme-v1", ok: true},
		"a draft on another meter":  {proposed: offer("acme-v2", billingv1alpha1.OfferLaunchStageDraft, "power-kw-v2")},
	} {
		history := []invoicerun.OfferAt{{Offer: offer("acme-v1", billingv1alpha1.OfferLaunchStageGA, "power-kw")}, {Offer: tc.proposed}}
		byName, children := offersAndChildren(history)
		run := &accountRun{history: history, offers: byName, children: children}
		sp, _ := run.childOn("acme-v2", cp)
		if got, ok := run.queryOffer("acme-v2", cp, sp); got != tc.want || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

// A key that's a child on one Offer and plain usage on a later one bills
// its usage as usage there.
func TestInvoiceRunBillsAReusedKeyAsUsage(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, true)
	moveTo(t, cl, "acme-v2", "2027-02-15", func(o *billingv1alpha1.Offer) {
		for i := range o.Spec.ServicePricings {
			o.Spec.ServicePricings[i].ParentKey = ""
		}
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5", "2027-02-15": "3.5"}}
	toFebruary(t, cl, usage)
	reconcileRun(t, cl, usage, "2027-02-15T04:00:01Z")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Compute 20.00 2027-02-15/2027-03-15",
		"Usage Power Overage 999.00 2027-02-15/2027-03-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Fatalf("March draft:\n%s\nwant:\n%s", got, want)
	}
}

// A child added after its master's last period ended has nothing to
// measure, and the invoice goes out without waiting for it.
func TestInvoiceRunDoesNotWaitForAChildNotYetOn(t *testing.T) {
	cl := switched(t)
	committedPower(t, cl, false)
	moveTo(t, cl, "acme-v2", "2027-02-15T03:00:00Z", func(o *billingv1alpha1.Offer) {
		o.Spec.ServicePricings = append(o.Spec.ServicePricings, powerOverage())
	})
	usage := &powerUsage{peak: map[string]string{"2027-01-15": "3.5"}, powerOn: map[string]bool{"acme-v2": true}}
	toFebruary(t, cl, usage)
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Power") {
		t.Errorf("15 February bills power from before the child was on:\n%s", got)
	}
}

// An overage line's description fits a line however long its pricing's.
func TestDescribeOverageFits(t *testing.T) {
	l := invoicerun.Line{Kind: invoicerun.KindLateOverage, Commitment: 10}
	got := describeOverage(strings.Repeat("x", 500), l, "kW")
	if n := len([]rune(got)); n != maxLineDescription || !strings.HasSuffix(got, "…, above 10 kW committed, usage that arrived after its invoice") {
		t.Errorf("%d characters: %q", n, got)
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
