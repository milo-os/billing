// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

// usageAt prices each period it covers at 10.00 for every moment of use.
type usageAt struct {
	at      []time.Time
	err     error
	queries int
}

func (u *usageAt) PriceUsage(_ context.Context, _ types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	u.queries++
	if u.err != nil {
		return nil, time.Time{}, u.err
	}
	var lines []usagev1alpha1.PricedUsageLine
	for _, at := range u.at {
		if at.Before(p.Start) || !at.Before(p.End) {
			continue
		}
		lines = []usagev1alpha1.PricedUsageLine{{
			Offer: offers[0].Name, ServiceKey: "cpu", ServicePricing: "cpu-v1", MeterDefinition: "cpu-hours",
			StartTime: metav1.NewTime(p.Start), EndTime: metav1.NewTime(p.End),
			Quantity: "1", Unit: "vcpu-hour", AmountBeforeDiscounts: "10", DiscountAmount: "0", Amount: "10", Currency: "USD",
		}}
	}
	return lines, runDay("2028-01-01"), nil
}

// newAccount is an account OpenMeter has no subscription for, on an Offer
// since from. contract is nil for one that only pays for usage.
func newAccount(t *testing.T, from string, contract *billingv1alpha1.BillingContract) client.Client {
	t.Helper()
	cl := runWorld(t, 0)
	be := getEntitlement(t, cl)
	be.Spec.Contract = contract
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	be = getEntitlement(t, cl)
	be.Status.Offers = []billingv1alpha1.OfferPeriod{{Name: "acme-v1", From: metav1.NewTime(runDay(from))}}
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	if contract == nil {
		var offer billingv1alpha1.Offer
		if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
			t.Fatal(err)
		}
		offer.Spec.ServicePricings = offer.Spec.ServicePricings[1:]
		if err := cl.Update(context.Background(), &offer); err != nil {
			t.Fatal(err)
		}
	}
	openMeterReports(t, cl, openMeterReasonNeverSubscribed)
	return cl
}

func contractFrom(day string) *billingv1alpha1.BillingContract {
	return &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay(day))}
}

// started checks what billing took the account with.
func started(t *testing.T, cl client.Client, day int32, since, first string) {
	t.Helper()
	be := getEntitlement(t, cl)
	gotSince := be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation]
	gotFirst := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
	if be.Spec.InvoiceDay != day || gotSince != since || gotFirst != first {
		t.Fatalf("invoice day %d since %q, first invoice %q; want %d since %s, first %s", be.Spec.InvoiceDay, gotSince, gotFirst, day, since, first)
	}
}

// An account that only pays for usage is invoiced a month after it first
// used anything, whatever day it was made.
func TestInvoiceRunStartsFromFirstUsage(t *testing.T) {
	cl := newAccount(t, "2026-12-03T14:33:00Z", nil)
	usage := &usageAt{}

	if res := reconcileRun(t, cl, usage, "2026-12-10T09:00:00Z"); res.RequeueAfter != firstUseCheck {
		t.Errorf("requeue after %s, want %s", res.RequeueAfter, firstUseCheck)
	}
	be := getEntitlement(t, cl)
	if c := apimeta.FindStatusCondition(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil || c.Status != metav1.ConditionTrue || c.Reason != "NotUsedYet" {
		t.Errorf("condition = %+v, want True, not used yet", c)
	}
	if be.Spec.InvoiceDay != 0 {
		t.Errorf("invoice day %d before it's used anything", be.Spec.InvoiceDay)
	}

	usage.at, usage.queries = []time.Time{runDay("2026-12-20T10:00:00Z"), runDay("2026-12-21T10:00:00Z")}, 0
	reconcileRun(t, cl, usage, "2026-12-21T12:00:00Z")
	started(t, cl, 20, "2026-12-20", "2027-01-20")
	if usage.queries > 6 {
		t.Errorf("%d usage queries to find a day among 19", usage.queries)
	}

	reconcileRun(t, cl, usage, "2026-12-21T12:00:01Z")
	draft := onlyUpcoming(t, cl, "2027-01-20")
	if got, want := showDraft(draft), "Usage Compute 10.00 2026-12-20/2027-01-20"; got != want {
		t.Errorf("draft:\n%s\nwant:\n%s", got, want)
	}
	schedule := getEntitlement(t, cl).Status.InvoiceSchedule
	if schedule == nil || schedule.Day != 20 || !schedule.PeriodStart.Time.Equal(runDay("2026-12-20")) {
		t.Errorf("schedule = %+v, want the 20th, from 20 December", schedule)
	}
}

// Use from the 29th to the 31st is invoiced on the 1st, with those days.
func TestInvoiceRunStartsAtTheEndOfAMonth(t *testing.T) {
	cl := newAccount(t, "2026-12-03T14:33:00Z", nil)
	usage := &usageAt{at: []time.Time{runDay("2026-12-30T10:00:00Z")}}
	reconcileRun(t, cl, usage, "2026-12-30T12:00:00Z")
	started(t, cl, 1, "2026-12-30", "2027-01-01")
	reconcileRun(t, cl, usage, "2026-12-30T12:00:01Z")
	if got := showDraft(onlyUpcoming(t, cl, "2027-01-01")); !strings.HasPrefix(got, "Usage Compute 10.00") {
		t.Errorf("draft = %q, want December's usage", got)
	}
}

// A contract's first invoice goes out the day it starts, and is there to
// look at before.
func TestInvoiceRunStartsFromAContract(t *testing.T) {
	cl := newAccount(t, "2026-12-15", contractFrom("2026-12-15"))
	usage := &usageAt{}
	reconcileRun(t, cl, usage, "2026-12-10T09:00:00Z")
	started(t, cl, 15, "2026-12-15", "2026-12-15")
	reconcileRun(t, cl, usage, "2026-12-10T09:00:01Z")
	if got, want := showDraft(onlyUpcoming(t, cl, "2026-12-15")), "Service Colocation Rack 2000.00 2026-12-15/2027-01-15"; got != want {
		t.Fatalf("draft:\n%s\nwant:\n%s", got, want)
	}
	service := func() billingv1alpha1.ServiceBillingStatus {
		t.Helper()
		services := getEntitlement(t, cl).Status.Services
		if len(services) != 1 || services[0].StartsAt == nil || !services[0].StartsAt.Time.Equal(runDay("2026-12-15")) {
			t.Fatalf("services = %+v, want the rack from 15 December", services)
		}
		return services[0]
	}
	if s := service(); s.LastBilledPeriod != nil || s.NextRenewalAt == nil || !s.NextRenewalAt.Time.Equal(runDay("2026-12-15")) || s.EndsAt != nil {
		t.Errorf("service = %+v, want it to start on 15 December, not billed yet", s)
	}
	reconcileRun(t, cl, usage, "2026-12-15T01:00:00Z")
	frozen := getDraft(t, cl, "acme-2026-12-15")
	if frozen.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", frozen.Status.Phase)
	}
	// It bills no usage, so it's for the month ahead.
	if p := invoicePeriod(frozen); !p.Start.Time.Equal(runDay("2026-12-15")) || !p.End.Time.Equal(runDay("2027-01-15").Add(-time.Second)) {
		t.Errorf("the invoice covers %s to %s, want 15 December to 14 January", p.Start, p.End)
	}
	reconcileRun(t, cl, usage, "2026-12-15T01:00:01Z")
	if s := service(); s.LastBilledPeriod == nil || !s.LastBilledPeriod.End.Time.Equal(runDay("2027-01-15")) ||
		s.NextRenewalAt == nil || !s.NextRenewalAt.Time.Equal(runDay("2027-01-15")) {
		t.Errorf("service = %+v, want it billed to 15 January and renewing then", s)
	}
}

// A contract starting on the 30th is invoiced on the 1st: two days at the
// daily rate, and the month.
func TestInvoiceRunStartsFromAContractOnThe30th(t *testing.T) {
	cl := newAccount(t, "2026-12-30", contractFrom("2026-12-30"))
	reconcileRun(t, cl, &usageAt{}, "2026-12-28T09:00:00Z")
	started(t, cl, 1, "2026-12-30", "2027-01-01")
	reconcileRun(t, cl, &usageAt{}, "2026-12-28T09:00:01Z")
	want := "Service Colocation Rack, part period 129.03 2026-12-30/2027-01-01\nService Colocation Rack 2000.00 2027-01-01/2027-02-01"
	if got := showDraft(onlyUpcoming(t, cl, "2027-01-01")); got != want {
		t.Errorf("draft:\n%s\nwant:\n%s", got, want)
	}
}

// A contract entered late has everything since it started on one invoice,
// its usage included.
func TestInvoiceRunStartsFromAContractInThePast(t *testing.T) {
	cl := newAccount(t, "2026-09-10", contractFrom("2026-09-10"))
	usage := &usageAt{at: []time.Time{runDay("2026-09-12"), runDay("2026-11-12")}}
	reconcileRun(t, cl, usage, "2026-12-16T09:00:00Z")
	started(t, cl, 10, "2026-09-10", "2026-12-10")
	reconcileRun(t, cl, usage, "2026-12-16T09:00:01Z")
	draft := getDraft(t, cl, "acme-2026-12-10")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2026-09-10/2026-10-10",
		"Service Colocation Rack 2000.00 2026-10-10/2026-11-10",
		"Service Colocation Rack 2000.00 2026-11-10/2026-12-10",
		"Service Colocation Rack 2000.00 2026-12-10/2027-01-10",
		"Usage Compute 10.00 2026-09-10/2026-10-10",
		"Usage Compute 10.00 2026-11-10/2026-12-10",
	}, "\n")
	if got := showDraft(draft); got != want || draft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Errorf("draft is %s:\n%s\nwant it Frozen:\n%s", draft.Status.Phase, got, want)
	}
	reconcileRun(t, cl, usage, "2026-12-16T09:00:02Z")
	onlyUpcoming(t, cl, "2027-01-10")
}

// A contract set to bill on the account's invoice day bills on it, with the
// days before charged in part, as staff are shown.
func TestInvoiceRunStartsOnAContractsSetDay(t *testing.T) {
	contract := contractFrom("2026-12-05")
	contract.BillingDay = billingv1alpha1.ContractBillingDayInvoiceDay
	cl := newAccount(t, "2026-12-05", contract)
	reconcileRun(t, cl, &usageAt{}, "2026-12-01T09:00:00Z")
	started(t, cl, 15, "2026-12-05", "2026-12-15")
	reconcileRun(t, cl, &usageAt{}, "2026-12-01T09:00:01Z")
	want := "Service Colocation Rack, part period 666.67 2026-12-05/2026-12-15\nService Colocation Rack 2000.00 2026-12-15/2027-01-15"
	if got := showDraft(onlyUpcoming(t, cl, "2026-12-15")); got != want {
		t.Errorf("draft:\n%s\nwant:\n%s", got, want)
	}
}

// An account OpenMeter may have invoiced is never started: without a switch
// date, "billing invoices it" isn't enough to bill it from its first Offer.
func TestInvoiceRunDoesNotStartAnAccountOpenMeterInvoiced(t *testing.T) {
	cl := newAccount(t, "2026-09-10", contractFrom("2026-09-10"))
	openMeterReports(t, cl, openMeterReasonInvoicedByBilling)
	reconcileRun(t, cl, &usageAt{at: []time.Time{runDay("2026-09-12")}}, "2026-12-16T09:00:00Z")
	if be := getEntitlement(t, cl); be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation] != "" ||
		be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation] != "" {
		t.Errorf("annotations = %v, want the account left alone", be.Annotations)
	}
}

// A new account is looked at before openmeter-provider has said whether it
// will have a subscription. Nothing is decided for it until then.
func TestInvoiceRunWaitsToKnowWhoInvoicesAnAccount(t *testing.T) {
	cl := newAccount(t, "2026-12-03T14:33:00Z", nil)
	be := getEntitlement(t, cl)
	be.Status.Conditions = nil
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	usage := &usageAt{at: []time.Time{runDay("2026-12-20T10:00:00Z")}}
	reconcileRun(t, cl, usage, "2026-12-03T14:33:01Z")
	if be := getEntitlement(t, cl); be.Spec.InvoiceDay != 0 {
		t.Fatalf("invoice day %d before anyone has said who invoices it", be.Spec.InvoiceDay)
	}
	openMeterReports(t, cl, openMeterReasonNeverSubscribed)
	reconcileRun(t, cl, usage, "2026-12-20T12:00:00Z")
	started(t, cl, 20, "2026-12-20", "2027-01-20")
}

// Not being able to look isn't the account being unused.
func TestInvoiceRunStartWithoutUsage(t *testing.T) {
	cl := newAccount(t, "2026-12-03T14:33:00Z", nil)
	r := &InvoiceRunReconciler{client: cl, Usage: &usageAt{err: errors.New("down")}, now: func() time.Time { return runDay("2026-12-10") }}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}}); err == nil {
		t.Error("no error, so it isn't tried again")
	}
}
