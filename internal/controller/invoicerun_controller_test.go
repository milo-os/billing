// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

const runNS = "organization-acme"

// fakeUsage prices each usage period at amounts[period start], complete
// through complete.
type fakeUsage struct {
	amounts  map[string]string
	complete time.Time
	err      error
	queries  []string
}

func (f *fakeUsage) PriceUsage(_ context.Context, _ types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	f.queries = append(f.queries, p.String())
	if f.err != nil {
		return nil, time.Time{}, f.err
	}
	amount, ok := f.amounts[p.Start.Format(time.DateOnly)]
	if !ok {
		return nil, f.complete, nil
	}
	return []usagev1alpha1.PricedUsageLine{{
		Offer: offers[0].Name, ServiceKey: "cpu", ServicePricing: "cpu-v1", MeterDefinition: "cpu-hours",
		StartTime: metav1.NewTime(p.Start), EndTime: metav1.NewTime(p.End),
		Quantity: amount, Unit: "vcpu-hour",
		AmountBeforeDiscounts: amount, DiscountAmount: "0", Amount: amount, Currency: "USD",
	}}, f.complete, nil
}

func runDay(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t, err = time.Parse(time.DateOnly, s)
	}
	if err != nil {
		panic(err)
	}
	return t
}

// runWorld is an account invoiced on the 15th, on an Offer with two racks
// billed monthly in advance and CPU usage, since 15 December.
func runWorld(t *testing.T, invoiceDay int32, contract ...*billingv1alpha1.BillingContract) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	offer := &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-v1"},
		Spec: billingv1alpha1.OfferSpec{
			LaunchStage: billingv1alpha1.OfferLaunchStageGA,
			ServicePricings: []billingv1alpha1.ServicePricingSnapshot{
				{Name: "rack-v1", Key: "rack", Quantity: 2, Spec: billingv1alpha1.ServicePricingSpec{
					ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
					Amount: "1000", DisplayName: "Colocation Rack", SKU: "COLO-RACK", Tax: &billingv1alpha1.PricingTax{Code: "txcd_10000000"},
				}},
				{Name: "cpu-v1", Spec: billingv1alpha1.ServicePricingSpec{
					ChargeType: billingv1alpha1.ChargeTypeUsage, DisplayName: "Compute", PricingUnit: "vcpu-hour",
				}},
			},
		},
	}
	be := &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme"},
		Spec: billingv1alpha1.BillingEntitlementSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			OfferRef:          billingv1alpha1.OfferReference{Name: "acme-v1"},
			InvoiceDay:        invoiceDay,
		},
		Status: billingv1alpha1.BillingEntitlementStatus{Offers: []billingv1alpha1.OfferPeriod{
			{Name: "acme-v1", From: metav1.NewTime(runDay("2026-12-15"))},
		}},
	}
	account := &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme"},
		Spec:       billingv1alpha1.BillingAccountSpec{PaymentTerms: &billingv1alpha1.PaymentTerms{InvoiceDayOfMonth: 15}},
	}
	if len(contract) > 0 {
		be.Spec.Contract = contract[0]
	}
	return fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(offer, be, account).
		WithStatusSubresource(&billingv1alpha1.BillingEntitlement{}, &billingv1alpha1.InvoiceDraft{}, &billingv1alpha1.Invoice{}, &billingv1alpha1.CreditGrant{}, &billingv1alpha1.InvoiceRequest{}).
		WithIndex(&billingv1alpha1.BillingEntitlement{}, BillingEntitlementBillingAccountRefField, func(obj client.Object) []string {
			return []string{obj.(*billingv1alpha1.BillingEntitlement).Spec.BillingAccountRef.Name}
		}).
		WithIndex(&billingv1alpha1.Invoice{}, InvoiceBillingAccountRefField, func(obj client.Object) []string {
			return []string{obj.(*billingv1alpha1.Invoice).Spec.BillingAccountRef.Name}
		}).
		Build()
}

func reconcileRun(t *testing.T, cl client.Client, usage UsagePricer, now string) reconcile.Result {
	t.Helper()
	r := &InvoiceRunReconciler{client: cl, Usage: usage, now: func() time.Time { return runDay(now) }}
	res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}})
	if err != nil {
		t.Fatalf("reconcile at %s: %v", now, err)
	}
	return res
}

// openMeterReports sets openmeter-provider's condition on the account's
// entitlement, for its current generation.
func openMeterReports(t *testing.T, cl client.Client, reason string) {
	t.Helper()
	openMeterReportsWith(t, cl, reason, reason)
}

func openMeterReportsWith(t *testing.T, cl client.Client, reason, msg string) {
	t.Helper()
	be := getEntitlement(t, cl)
	apimeta.SetStatusCondition(&be.Status.Conditions, metav1.Condition{
		Type: openMeterSubscriptionSynced, Status: metav1.ConditionTrue, Reason: reason, Message: msg,
		ObservedGeneration: be.Generation,
	})
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
}

func getDraft(t *testing.T, cl client.Client, name string) *billingv1alpha1.InvoiceDraft {
	t.Helper()
	var d billingv1alpha1.InvoiceDraft
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: runNS, Name: name}, &d); err != nil {
		t.Fatalf("draft %s: %v", name, err)
	}
	return &d
}

func showDraft(d *billingv1alpha1.InvoiceDraft) string {
	var out []string
	for _, l := range d.Spec.Lines {
		s := string(l.Source) + " " + l.Description + " " + l.Amount
		if l.Period != nil {
			s += " " + l.Period.Start.UTC().Format(time.DateOnly) + "/" + l.Period.End.UTC().Format(time.DateOnly)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func getEntitlement(t *testing.T, cl client.Client) *billingv1alpha1.BillingEntitlement {
	t.Helper()
	var be billingv1alpha1.BillingEntitlement
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: runNS, Name: "acme"}, &be); err != nil {
		t.Fatal(err)
	}
	return &be
}

// An account switches with OpenMeter's billing day as its invoice day, from
// the first invoice date from today, recorded on the entitlement.
func TestInvoiceRunSwitchesTheAccount(t *testing.T) {
	cl := runWorld(t, 0)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
	if be := getEntitlement(t, cl); be.Spec.InvoiceDay != 0 {
		t.Fatalf("invoiceDay = %d before openmeter-provider has said whether OpenMeter bills the account", be.Spec.InvoiceDay)
	}
	if c := apimeta.FindStatusCondition(getEntitlement(t, cl).Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil || c.Reason != "OpenMeterNotSynced" {
		t.Fatalf("InvoiceRun condition = %+v, want OpenMeterNotSynced until openmeter-provider reports", c)
	}
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:01Z")
	if be := getEntitlement(t, cl); be.Spec.InvoiceDay != 15 {
		t.Fatalf("invoiceDay = %d, want 15, the day OpenMeter bills the account on", be.Spec.InvoiceDay)
	}
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:02Z")
	be := getEntitlement(t, cl)
	if got := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; got != "2027-01-15" {
		t.Errorf("switch date = %q, want 2027-01-15", got)
	}

	// openmeter-provider writes the status at the same moment, and wins.
	conflicts := 0
	losing := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(*billingv1alpha1.BillingEntitlement); ok {
				conflicts++
				return apierrors.NewConflict(schema.GroupResource{Group: billingv1alpha1.GroupVersion.Group, Resource: "billingentitlements"}, obj.GetName(), errors.New("modified"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	if res := reconcileRun(t, losing, &fakeUsage{}, "2027-01-10T00:00:03Z"); conflicts != 1 || res.RequeueAfter != time.Second {
		t.Fatalf("after %d conflicts, requeue after %s, want it tried again in a second", conflicts, res.RequeueAfter)
	}

	// The next pass writes it again.
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:04Z")
	if c := apimeta.FindStatusCondition(getEntitlement(t, cl).Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil || c.Reason != "Switched" || c.Status != metav1.ConditionTrue {
		t.Errorf("InvoiceRun condition = %+v, want Switched", c)
	}
}

// On its billing day itself, an account switches from the next one:
// OpenMeter may already have invoiced today.
func TestInvoiceRunSwitchesOnItsBillingDay(t *testing.T) {
	cl := runWorld(t, 15)
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-15T09:00:00Z")
	if got := getEntitlement(t, cl).Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; got != "2027-02-15" {
		t.Errorf("switch date = %q, want 2027-02-15", got)
	}
}

// An account isn't switched when billing's first invoice wouldn't follow
// OpenMeter's last.
func TestInvoiceRunDoesNotSwitch(t *testing.T) {
	for _, tt := range []struct {
		name       string
		invoiceDay int32
		contract   *billingv1alpha1.BillingContract
		reason     string
	}{
		{"an invoice day other than OpenMeter's", 1, nil, "InvoiceDayMismatch"},
		{"a contract billed on the 30th", 0, &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay("2026-11-30"))}, "BillingDayNotSupported"},
		{"a contract that hasn't started", 0, &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay("2027-02-01"))}, "ContractNotStarted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var contracts []*billingv1alpha1.BillingContract
			if tt.contract != nil {
				contracts = append(contracts, tt.contract)
			}
			cl := runWorld(t, tt.invoiceDay, contracts...)
			reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
			be := getEntitlement(t, cl)
			if _, ok := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; ok {
				t.Error("switched")
			}
			if c := apimeta.FindStatusCondition(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil || c.Reason != tt.reason {
				t.Errorf("InvoiceRun condition = %+v, want %s", c, tt.reason)
			}
		})
	}
}

// switched is an account invoiced on the 15th that switched on
// 15 January 2027.
func switched(t *testing.T) client.Client {
	t.Helper()
	cl := runWorld(t, 15)
	be := getEntitlement(t, cl)
	be.Annotations = map[string]string{billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation: "2027-01-15"}
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonSwitchScheduled)
	return cl
}

func TestInvoiceRun(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{
		amounts:  map[string]string{"2026-12-15": "12.345", "2027-01-15": "20"},
		complete: runDay("2027-01-10"),
	}

	// Before its date: the upcoming invoice is built, and waits.
	res := reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	draft := getDraft(t, cl, "acme-2027-01-15")
	// The December rack period, and December's usage, started before the
	// switch date: OpenMeter billed them, the rack in advance and the
	// usage on its last invoice, on the switch date.
	want := "Service Colocation Rack 2000.00 2027-01-15/2027-02-15"
	if got := showDraft(draft); got != want {
		t.Fatalf("draft:\n%s\nwant:\n%s", got, want)
	}
	if draft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft || draft.Status.Total != "2000.00" {
		t.Errorf("status = %s %s, want Draft 2000.00", draft.Status.Phase, draft.Status.Total)
	}
	if rack := draft.Spec.Lines[0]; rack.SKU != "COLO-RACK" || rack.TaxCode != "txcd_10000000" || rack.UnitAmount != "1000.00" || rack.Quantity != "2" {
		t.Errorf("rack line = %+v", rack)
	}
	if draft.Labels[InvoiceRunAccountLabel] != "acme" {
		t.Errorf("labels = %v", draft.Labels)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > time.Hour {
		t.Errorf("requeue after %s, want within the hour", res.RequeueAfter)
	}
	if len(usage.queries) != 0 {
		t.Errorf("priced usage %v for the first invoice, which bills none", usage.queries)
	}

	// Staff add a line; the next build keeps it.
	draft.Spec.Lines = append(draft.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00", Note: "ticket 123",
	})
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, usage, "2027-01-12T09:00:00Z")
	if got := getDraft(t, cl, "acme-2027-01-15"); len(got.Spec.Lines) != 2 || got.Spec.Lines[1].Note != "ticket 123" {
		t.Fatalf("staff line not kept:\n%s", showDraft(got))
	}

	// On its date: it bills no usage, so there's none to wait for.
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", got.Status.Phase)
	}

	// The next one bills January's usage, the first billing priced.
	reconcileRun(t, cl, usage, "2027-01-15T01:00:01Z")
	next := getDraft(t, cl, "acme-2027-02-15")
	want = strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Usage Compute 20.00 2027-01-15/2027-02-15",
	}, "\n")
	if got := showDraft(next); got != want {
		t.Fatalf("next draft:\n%s\nwant:\n%s", got, want)
	}

	// On its date, usage isn't complete yet: it waits.
	usage.complete = runDay("2027-02-14")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft {
		t.Fatalf("phase = %s before usage was complete, want Draft", got.Status.Phase)
	}

	// Usage is complete: it's frozen.
	usage.complete = runDay("2027-02-15T02:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-15T04:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", got.Status.Phase)
	}
}

// TestInvoiceRunSwitchesWhereNoPeriodRunsAcross: with power billed
// quarterly from 15 December, on a contract billed from its start, the
// switch date is the first billing day that starts a new quarter.
func TestInvoiceRunSwitchesWhereNoPeriodRunsAcross(t *testing.T) {
	cl := runWorld(t, 15, &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay("2026-12-15"))})
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings = append(offer.Spec.ServicePricings, billingv1alpha1.ServicePricingSnapshot{
		Name: "power-v1", Key: "power", Quantity: 1, Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalQuarterly,
			Amount: "900", DisplayName: "Power",
		},
	})
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonSynced)

	// Its Offer is locked from switching to the switch date, so it waits
	// until the billing day before.
	res := reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
	be := getEntitlement(t, cl)
	if _, ok := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; ok {
		t.Fatal("switched two months ahead of its switch date")
	}
	if c := apimeta.FindStatusCondition(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil ||
		c.Reason != "WaitingForSwitchDate" || !strings.Contains(c.Message, "2027-03-15") {
		t.Errorf("InvoiceRun condition = %+v, want WaitingForSwitchDate for 2027-03-15", c)
	}
	if want := runDay("2027-02-15").Sub(runDay("2027-01-10")) + time.Minute; res.RequeueAfter != want {
		t.Errorf("requeue after %s, want %s, on 15 February", res.RequeueAfter, want)
	}

	reconcileRun(t, cl, &fakeUsage{}, "2027-02-15T00:01:00Z")
	if got := getEntitlement(t, cl).Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; got != "2027-03-15" {
		t.Errorf("switch date = %q, want 2027-03-15, when the next quarter starts", got)
	}
}

// TestInvoiceRunKeepsOpenMetersFeePeriods: a contract from 20 November
// billed on the 15th. OpenMeter renews its quarterly fee on 15 January, so
// the account switches there, and billing's first invoice starts the next
// quarter.
func TestInvoiceRunKeepsOpenMetersFeePeriods(t *testing.T) {
	const anchor = billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation
	ctx := context.Background()
	cl := runWorld(t, 15, &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay("2026-11-20")),
		BillingDay: billingv1alpha1.ContractBillingDayDayOfMonth, BillingDayOfMonth: 15})
	var offer billingv1alpha1.Offer
	if err := cl.Get(ctx, types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings = append(offer.Spec.ServicePricings, billingv1alpha1.ServicePricingSnapshot{
		Name: "power-v1", Key: "power", Quantity: 1, Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalQuarterly,
			Amount: "900", DisplayName: "Power",
		},
	})
	if err := cl.Update(ctx, &offer); err != nil {
		t.Fatal(err)
	}
	be := getEntitlement(t, cl)
	be.Status.Offers[0].From = metav1.NewTime(runDay("2026-11-20"))
	if err := cl.Status().Update(ctx, be); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonSynced)

	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
	be = getEntitlement(t, cl)
	if got := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; got != "2027-01-15" {
		t.Fatalf("switch date = %q, want 2027-01-15, when OpenMeter renews both fees", got)
	}
	if got := be.Annotations[anchor]; got != "2025-01-15" {
		t.Errorf("period anchor = %q, want 2025-01-15", got)
	}
	want := strings.Join([]string{
		"Service Power 900.00 2027-01-15/2027-04-15",
		"Service Colocation Rack 2000.00 2027-01-15/2027-02-15",
	}, "\n")
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:01Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); got != want {
		t.Fatalf("draft:\n%s\nwant:\n%s", got, want)
	}

	// Payment terms that change later don't move the fees.
	var account billingv1alpha1.BillingAccount
	if err := cl.Get(ctx, types.NamespacedName{Namespace: runNS, Name: "acme"}, &account); err != nil {
		t.Fatal(err)
	}
	account.Spec.PaymentTerms.InvoiceDayOfMonth = 3
	if err := cl.Update(ctx, &account); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-11T00:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-01-15")); got != want {
		t.Fatalf("draft after a change of invoice day:\n%s\nwant:\n%s", got, want)
	}

	// An account switched before billing recorded the anchor gets it.
	be = getEntitlement(t, cl)
	delete(be.Annotations, anchor)
	if err := cl.Update(ctx, be); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-11T00:00:01Z")
	if got := getEntitlement(t, cl).Annotations[anchor]; got != "2025-01-15" {
		t.Errorf("period anchor = %q, want it recorded as 2025-01-15", got)
	}
}

// TestInvoiceRunSwitchesAfterAContractStopped: a contract from 3 November,
// billed on the 3rd, has stopped. OpenMeter bills the account on its
// invoice day, the 15th, again.
func TestInvoiceRunSwitchesAfterAContractStopped(t *testing.T) {
	cl := runWorld(t, 0, &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(runDay("2026-11-03"))})
	be := getEntitlement(t, cl)
	be.Annotations = map[string]string{billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation: "2026-12-03T00:00:00Z"}
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:01Z")
	be = getEntitlement(t, cl)
	if got := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; be.Spec.InvoiceDay != 15 || got != "2027-01-15" {
		t.Errorf("invoice day %d, switch date %q, want 15 and 2027-01-15", be.Spec.InvoiceDay, got)
	}
	if got := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation]; got != "2025-01-15" {
		t.Errorf("period anchor = %q, want 2025-01-15", got)
	}
}

func TestInvoiceRunDoesNotSwitchAcrossAServicesPeriods(t *testing.T) {
	cl := runWorld(t, 15)
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	// A cross connect renewing on the 5th never starts a period on the 15th.
	offer.Spec.ServicePricings = append(offer.Spec.ServicePricings, billingv1alpha1.ServicePricingSnapshot{
		Name: "xc-v1", Key: "xc", Quantity: 1, StartsAt: ptrTime("2026-12-05"), BillingStartsAt: ptrTime("2026-12-05"),
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
			Amount: "300", DisplayName: "Cross Connect",
		},
	})
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-10T00:00:00Z")
	be := getEntitlement(t, cl)
	if _, ok := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]; ok {
		t.Error("switched")
	}
	if c := apimeta.FindStatusCondition(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun); c == nil ||
		c.Reason != "ServicesRenewOnOtherDays" || !strings.Contains(c.Message, "xc") {
		t.Errorf("InvoiceRun condition = %+v, want ServicesRenewOnOtherDays naming xc", c)
	}
}

// TestInvoiceRunFirstDraftWaitsForOpenMeterToStop: the first draft isn't
// frozen until openmeter-provider reports OpenMeter's subscription ends
// on the switch date, and is held if it hasn't by the usage wait.
func TestInvoiceRunFirstDraftWaitsForOpenMeterToStop(t *testing.T) {
	cl := switched(t)
	openMeterReports(t, cl, openMeterReasonSynced)
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft {
		t.Fatalf("phase = %s before OpenMeter's subscription was set to end, want Draft", got.Status.Phase)
	}
	// The switch was missed, and OpenMeter's subscription still runs: the
	// hold says not to release until the live condition says what to
	// credit, and doesn't quote what openmeter-provider says now.
	openMeterReportsWith(t, cl, openMeterReasonSwitchMissed,
		"OpenMeter's subscription sub-1 still runs past the switch date; once it has ended and sent its last invoice, this says what to credit")
	reconcileRun(t, cl, &fakeUsage{}, "2027-01-17T02:00:00Z")
	got := getDraft(t, cl, "acme-2027-01-15")
	if got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Status.Holds) != 1 || got.Status.Holds[0].Check != InvoiceDraftHoldOpenMeterNotStopped {
		t.Fatalf("status = %+v, want Held for OpenMeterNotStopped", got.Status)
	}
	if msg := got.Status.Holds[0].Message; !strings.Contains(msg, "bills them twice") || !strings.Contains(msg, "Wait until") ||
		strings.Contains(msg, "still runs") {
		t.Errorf("hold = %q, want it to wait for the live condition, without quoting openmeter-provider", msg)
	}

	// The next one waits too: OpenMeter would bill that month as well.
	usage := &fakeUsage{complete: runDay("2027-02-15T02:00:00Z")}
	reconcileRun(t, cl, usage, "2027-02-15T04:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft {
		t.Fatalf("phase = %s for the second draft before OpenMeter stopped, want Draft", got.Status.Phase)
	}

	// Once openmeter-provider reports it, it's frozen.
	openMeterReports(t, cl, openMeterReasonInvoicedByBilling)
	reconcileRun(t, cl, usage, "2027-02-15T05:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", got.Status.Phase)
	}
}

func ptrTime(s string) *metav1.Time {
	t := metav1.NewTime(runDay(s))
	return &t
}

func TestInvoiceRunHoldsWithoutUsage(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-01-15")}
	// The first invoice bills no usage, and is frozen on its date.
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")
	usage.err = errors.New("usage provider unavailable")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft {
		t.Fatalf("phase = %s on its date without usage, want Draft while it waits", got.Status.Phase)
	}
	reconcileRun(t, cl, usage, "2027-02-17T02:00:00Z")
	got := getDraft(t, cl, "acme-2027-02-15")
	if got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Status.Holds) != 1 || got.Status.Holds[0].Check != "MissingDays" {
		t.Errorf("status = %+v, want Held for MissingDays", got.Status)
	}
}

func TestOffersOver(t *testing.T) {
	history := []billingv1alpha1.OfferPeriod{
		{Name: "payg-v6", From: metav1.NewTime(runDay("2026-10-01"))},
		{Name: "payg-v7", From: metav1.NewTime(runDay("2026-12-20"))},
	}
	var got []string
	for _, o := range offersOver(history, invoicerun.Period{Start: runDay("2026-12-15"), End: runDay("2027-01-15")}) {
		got = append(got, o.Name+" "+o.StartTime.UTC().Format(time.DateOnly)+"/"+o.EndTime.UTC().Format(time.DateOnly))
	}
	want := "payg-v6 2026-12-15/2026-12-20 payg-v7 2026-12-20/2027-01-15"
	if strings.Join(got, " ") != want {
		t.Errorf("offersOver = %v, want %s", got, want)
	}
}

// An account's entitlement stays when the account is deleted, and its drafts
// don't. The run doesn't start its invoices again.
func TestInvoiceRunLeavesADeletedAccount(t *testing.T) {
	for name, finalizers := range map[string][]string{"gone": nil, "being deleted": {"test/keep"}} {
		t.Run(name, func(t *testing.T) {
			cl := switched(t)
			ctx := context.Background()
			reconcileRun(t, cl, &fakeUsage{}, "2027-01-15T01:00:00Z")
			var account billingv1alpha1.BillingAccount
			if err := cl.Get(ctx, types.NamespacedName{Namespace: runNS, Name: "acme"}, &account); err != nil {
				t.Fatal(err)
			}
			account.Finalizers = finalizers
			if err := cl.Update(ctx, &account); err != nil {
				t.Fatal(err)
			}
			if err := cl.Delete(ctx, &account); err != nil {
				t.Fatal(err)
			}
			if err := cl.DeleteAllOf(ctx, &billingv1alpha1.InvoiceDraft{}, client.InNamespace(runNS)); err != nil {
				t.Fatal(err)
			}
			reconcileRun(t, cl, &fakeUsage{}, "2027-01-16T00:00:00Z")
			var drafts billingv1alpha1.InvoiceDraftList
			if err := cl.List(ctx, &drafts); err != nil {
				t.Fatal(err)
			}
			if len(drafts.Items) > 0 {
				t.Errorf("built %s for an account that's %s", drafts.Items[0].Name, name)
			}
		})
	}
}
