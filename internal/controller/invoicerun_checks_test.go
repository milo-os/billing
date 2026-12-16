// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

func checkedRun(t *testing.T, cl client.Client, usage UsagePricer, now string) {
	t.Helper()
	r := &InvoiceRunReconciler{client: cl, Usage: usage, now: func() time.Time { return runDay(now) }, Limits: invoicerun.Limits{
		UsageChangePercent: 30, UsageChangeAmount: big.NewRat(100, 1), LateUsage: big.NewRat(100, 1), FirstInvoice: big.NewRat(5000, 1),
	}}
	res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}})
	if err != nil {
		t.Fatalf("reconcile at %s: %v", now, err)
	}
	if res.RequeueAfter == 0 {
		t.Errorf("reconcile at %s doesn't run again", now)
	}
}

// An invoice that looks wrong is held on its date with the reason, and
// billing starts the next one. The late usage isn't billed twice.
func TestInvoiceRunHoldsWhatLooksWrong(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-06-01"), amounts: map[string]string{"2027-01-15": "400"}}
	checkedRun(t, cl, usage, "2027-01-15T01:00:00Z")
	checkedRun(t, cl, usage, "2027-02-15T01:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15").Status; got.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen || len(got.Holds) != 0 {
		t.Fatalf("status = %+v, want an ordinary invoice Frozen", got)
	}

	// 150 more arrives for the period just invoiced.
	usage.amounts["2027-01-15"] = "550"
	checkedRun(t, cl, usage, "2027-02-15T01:00:01Z")
	if got := getDraft(t, cl, "acme-2027-03-15").Status; got.Phase != billingv1alpha1.InvoiceDraftPhaseDraft || len(got.Holds) != 0 {
		t.Fatalf("status = %+v before its date, want Draft", got)
	}
	checkedRun(t, cl, usage, "2027-03-15T01:00:00Z")
	held := getDraft(t, cl, "acme-2027-03-15")
	var checks []string
	for _, h := range held.Status.Holds {
		checks = append(checks, h.Check)
	}
	if held.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || strings.Join(checks, ",") != "UsageChange,LateUsage" {
		t.Fatalf("status = %+v, want Held for UsageChange and LateUsage", held.Status)
	}

	checkedRun(t, cl, usage, "2027-03-15T01:00:01Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-04-15")); strings.Contains(got, "Usage") {
		t.Errorf("the next draft bills the held one's usage again:\n%s", got)
	}
}

// A large first invoice is held, for an account billing has had from the
// start.
func TestInvoiceRunHoldsALargeFirstInvoice(t *testing.T) {
	cl := newAccount(t, "2026-12-15", contractFrom("2026-12-15"))
	var offer billingv1alpha1.Offer
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "acme-v1"}, &offer); err != nil {
		t.Fatal(err)
	}
	offer.Spec.ServicePricings[0].Quantity = 6
	if err := cl.Update(context.Background(), &offer); err != nil {
		t.Fatal(err)
	}
	checkedRun(t, cl, &usageAt{}, "2026-12-15T01:00:00Z")
	checkedRun(t, cl, &usageAt{}, "2026-12-15T01:00:01Z")
	got := getDraft(t, cl, "acme-2026-12-15").Status
	if got.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Holds) != 1 || got.Holds[0].Check != invoicerun.CheckLargeFirstInvoice {
		t.Errorf("status = %+v, want Held for LargeFirstInvoice", got)
	}
}

// heldInvoice is an account whose March invoice is held: its usage tripled.
func heldInvoice(t *testing.T) (client.Client, *fakeUsage) {
	t.Helper()
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-06-01"), amounts: map[string]string{"2027-01-15": "400", "2027-02-15": "4000"}}
	checkedRun(t, cl, usage, "2027-01-15T01:00:00Z")
	checkedRun(t, cl, usage, "2027-02-15T01:00:00Z")
	checkedRun(t, cl, usage, "2027-03-15T01:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-03-15")); got != "Held UsageChange" {
		t.Fatalf("the invoice is %s, want Held UsageChange", got)
	}
	return cl, usage
}

func holdsOf(d *billingv1alpha1.InvoiceDraft) string {
	out := []string{string(d.Status.Phase)}
	for _, h := range d.Status.Holds {
		out = append(out, h.Check)
	}
	return strings.Join(out, " ")
}

// Usage put right at its source is put right on the held invoice, next to
// the line staff added, and the next invoice follows on from it.
func TestInvoiceRunBringsAHeldInvoiceUpToDate(t *testing.T) {
	cl, usage := heldInvoice(t)
	held := getDraft(t, cl, "acme-2027-03-15")
	held.Spec.Lines = append(held.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Goodwill", Quantity: "1", Amount: "-50.00",
	})
	if err := cl.Update(context.Background(), held); err != nil {
		t.Fatal(err)
	}
	usage.amounts["2027-02-15"] = "420"
	checkedRun(t, cl, usage, "2027-03-16T01:00:00Z")

	held = getDraft(t, cl, "acme-2027-03-15")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Compute 420.00 2027-02-15/2027-03-15",
		"Staff Goodwill -50.00",
	}, "\n")
	if got := showDraft(held); got != want || held.Status.Total != "2370.00" {
		t.Errorf("held invoice, %s:\n%s\nwant 2370.00:\n%s", held.Status.Total, got, want)
	}
	// Nothing's wrong with it any more, and staff still release it.
	if got := holdsOf(held); got != "Held" {
		t.Errorf("the invoice is %s, want Held with no reason left", got)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-04-15")); got != "Service Colocation Rack 2000.00 2027-04-15/2027-05-15" {
		t.Errorf("the next draft bills what's on the held one, or misses something:\n%s", got)
	}

	// Once it's released, it's as staff saw it.
	held.Spec.Release = true
	if err := cl.Update(context.Background(), held); err != nil {
		t.Fatal(err)
	}
	usage.amounts["2027-02-15"] = "430"
	checkedRun(t, cl, usage, "2027-03-16T02:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Errorf("a released invoice changed:\n%s", got)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-04-15")); !strings.Contains(got, "Usage Compute, usage that arrived after its invoice 10.00") {
		t.Errorf("the next draft doesn't have what came after:\n%s", got)
	}
}

// Two held invoices are built one after the other: usage put right on the
// first isn't billed on the second as well.
func TestInvoiceRunBringsTwoHeldInvoicesUpToDate(t *testing.T) {
	cl, usage := heldInvoice(t)
	usage.amounts["2027-03-15"] = "100"
	checkedRun(t, cl, usage, "2027-04-15T01:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-04-15")); got != "Held UsageChange" {
		t.Fatalf("the second invoice is %s, want Held UsageChange", got)
	}
	usage.amounts["2027-02-15"] = "4100"
	checkedRun(t, cl, usage, "2027-04-16T01:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); !strings.Contains(got, "Usage Compute 4100.00") {
		t.Errorf("the first doesn't have its usage:\n%s", got)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-04-15")); strings.Contains(got, "arrived after") || !strings.Contains(got, "Usage Compute 100.00") {
		t.Errorf("the second isn't only its own usage:\n%s", got)
	}
}

// A held invoice keeps what's on it when its usage can't be read.
func TestInvoiceRunKeepsAHeldInvoiceWithoutUsage(t *testing.T) {
	cl, usage := heldInvoice(t)
	before := showDraft(getDraft(t, cl, "acme-2027-03-15"))
	usage.err = errors.New("usage provider unavailable")
	checkedRun(t, cl, usage, "2027-03-16T01:00:00Z")
	got := getDraft(t, cl, "acme-2027-03-15")
	if showDraft(got) != before || holdsOf(got) != "Held UsageChange" {
		t.Errorf("the invoice is %s:\n%s\nwant it as it was:\n%s", holdsOf(got), showDraft(got), before)
	}
}

// An invoice held for days of usage that weren't in goes out once they
// are, unless it then looks wrong.
func TestInvoiceRunSendsOnceTheMissingDaysAreIn(t *testing.T) {
	for name, tc := range map[string]struct{ amount, want string }{
		"an ordinary invoice": {"410", "Frozen"},
		"one that looks off":  {"4000", "Held UsageChange"},
	} {
		t.Run(name, func(t *testing.T) {
			cl := switched(t)
			usage := &fakeUsage{complete: runDay("2027-03-10"), amounts: map[string]string{"2027-01-15": "400", "2027-02-15": "300"}}
			checkedRun(t, cl, usage, "2027-01-15T01:00:00Z")
			checkedRun(t, cl, usage, "2027-02-15T01:00:00Z")
			checkedRun(t, cl, usage, "2027-03-17T01:00:00Z")
			if got := holdsOf(getDraft(t, cl, "acme-2027-03-15")); got != "Held MissingDays" {
				t.Fatalf("the invoice is %s, want Held MissingDays", got)
			}
			checkedRun(t, cl, usage, "2027-03-17T02:00:00Z")
			if got := holdsOf(getDraft(t, cl, "acme-2027-03-15")); got != "Held MissingDays" {
				t.Fatalf("the invoice is %s while days are missing, want Held MissingDays", got)
			}
			usage.complete, usage.amounts["2027-02-15"] = runDay("2027-03-17"), tc.amount
			checkedRun(t, cl, usage, "2027-03-17T03:00:00Z")
			got := getDraft(t, cl, "acme-2027-03-15")
			if holdsOf(got) != tc.want || !strings.Contains(showDraft(got), "Usage Compute "+tc.amount+".00") {
				t.Errorf("the invoice is %s, want %s:\n%s", holdsOf(got), tc.want, showDraft(got))
			}
		})
	}
}

// One held because OpenMeter hasn't stopped is left as it is, for staff.
func TestInvoiceRunLeavesAnInvoiceHeldForOpenMeter(t *testing.T) {
	cl := switched(t)
	openMeterReports(t, cl, openMeterReasonSynced)
	usage := &fakeUsage{complete: runDay("2027-06-01")}
	checkedRun(t, cl, usage, "2027-01-17T02:00:00Z")
	openMeterReports(t, cl, openMeterReasonInvoicedByBilling)
	checkedRun(t, cl, usage, "2027-01-17T03:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-01-15")); got != "Held OpenMeterNotStopped" {
		t.Errorf("the invoice is %s, want it still Held OpenMeterNotStopped", got)
	}

	// Its total follows the credit staff add.
	held := getDraft(t, cl, "acme-2027-01-15")
	held.Spec.Lines = append(held.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Already billed", Quantity: "1", Amount: "-500.00",
	})
	if err := cl.Update(context.Background(), held); err != nil {
		t.Fatal(err)
	}
	checkedRun(t, cl, usage, "2027-01-17T04:00:00Z")
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Total != "1500.00" || holdsOf(got) != "Held OpenMeterNotStopped" {
		t.Errorf("the invoice is %s for %s, want Held OpenMeterNotStopped for 1500.00", holdsOf(got), got.Status.Total)
	}
}

// When a held invoice can't be brought up to date, the next one doesn't go
// out: it would bill what arrived for the held one's period, which the held
// one then bills too.
func TestInvoiceRunWaitsForAHeldInvoiceItCouldNotRead(t *testing.T) {
	cl, usage := heldInvoice(t)
	usage.amounts["2027-02-15"], usage.amounts["2027-03-15"] = "4090", "4000"
	failing := &failingFirst{fakeUsage: usage, fails: 1}
	checkedRun(t, cl, failing, "2027-04-15T01:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-04-15")); got != "Draft" {
		t.Fatalf("the next invoice is %s, want Draft until the held one is up to date", got)
	}
	checkedRun(t, cl, failing, "2027-04-15T01:01:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-04-15")); got != "Frozen" {
		t.Fatalf("the next invoice is %s, want Frozen", got)
	}
	usageBilledOnce(t, cl, "2027-02-15", "4090.00")
}

// Usage for a held invoice's period that arrives part way through a run,
// after the held invoice is built and before the next, is billed once too.
func TestInvoiceRunUsageArrivingForAHeldInvoice(t *testing.T) {
	cl, usage := heldInvoice(t)
	usage.amounts["2027-03-15"] = "4000"
	arriving := &arrivingAfter{fakeUsage: usage, queries: 2, period: "2027-02-15", amount: "4090"}
	checkedRun(t, cl, arriving, "2027-04-15T01:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-04-15")); got != "Frozen" {
		t.Fatalf("the next invoice is %s, want Frozen", got)
	}
	checkedRun(t, cl, arriving, "2027-04-15T01:00:01Z")
	if usage.amounts["2027-02-15"] != "4090" {
		t.Fatal("the usage never arrived")
	}
	usageBilledOnce(t, cl, "2027-02-15", "4090.00")
}

// After a held invoice is waited for long enough, the next is held too.
func TestInvoiceRunHoldsTheNextBehindAHeldOne(t *testing.T) {
	cl, usage := heldInvoice(t)
	usage.amounts["2027-03-15"] = "4000"
	checkedRun(t, cl, &failingFirst{fakeUsage: usage, fails: 1}, "2027-04-17T02:00:00Z")
	got := getDraft(t, cl, "acme-2027-04-15")
	if holdsOf(got) != "Held MissingDays" || !strings.Contains(got.Status.Holds[0].Message, "2027-03-15") {
		t.Errorf("the next invoice is %s %+v, want it Held, naming the one before", holdsOf(got), got.Status.Holds)
	}
}

// A held invoice doesn't lose its reason, and go out by itself, when the
// usage provider stops saying how far usage is complete.
func TestInvoiceRunKeepsTheReasonWithoutCompleteness(t *testing.T) {
	cl, usage := heldInvoice(t)
	usage.complete = time.Time{}
	checkedRun(t, cl, usage, "2027-03-16T01:00:00Z")
	usage.complete, usage.amounts["2027-02-15"] = runDay("2027-06-01"), "410"
	checkedRun(t, cl, usage, "2027-03-16T02:00:00Z")
	if got := holdsOf(getDraft(t, cl, "acme-2027-03-15")); got != "Held" {
		t.Errorf("the invoice is %s, want it Held until staff release it", got)
	}
}

// usageBilledOnce checks what all the account's invoices bill for the usage
// period from start.
func usageBilledOnce(t *testing.T, cl client.Client, start, want string) {
	t.Helper()
	var drafts billingv1alpha1.InvoiceDraftList
	if err := cl.List(context.Background(), &drafts); err != nil {
		t.Fatal(err)
	}
	total := new(big.Rat)
	for _, d := range drafts.Items {
		for _, l := range d.Spec.Lines {
			if l.Source == billingv1alpha1.InvoiceLineSourceUsage && l.Period.Start.Time.Equal(runDay(start)) {
				amount, _ := new(big.Rat).SetString(l.Amount)
				total.Add(total, amount)
			}
		}
	}
	if got := total.FloatString(2); got != want {
		t.Errorf("the invoices bill %s for usage from %s, want %s", got, start, want)
	}
}

// failingFirst fails its first queries.
type failingFirst struct {
	*fakeUsage
	fails int
}

func (f *failingFirst) PriceUsage(ctx context.Context, account types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	if f.fails > 0 {
		f.fails--
		return nil, time.Time{}, errors.New("usage provider unavailable")
	}
	return f.fakeUsage.PriceUsage(ctx, account, p, offers)
}

// arrivingAfter has more usage for a period after a number of queries.
type arrivingAfter struct {
	*fakeUsage
	queries        int
	period, amount string
}

func (f *arrivingAfter) PriceUsage(ctx context.Context, account types.NamespacedName, p invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	if f.queries--; f.queries < 0 {
		f.amounts[f.period] = f.amount
	}
	return f.fakeUsage.PriceUsage(ctx, account, p, offers)
}
