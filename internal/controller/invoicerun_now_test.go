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
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// rackNow is a separate invoice staff make for the account's racks.
func rackNow(t *testing.T, cl client.Client, name string, lines ...billingv1alpha1.InvoiceLine) {
	t.Helper()
	if err := cl.Create(context.Background(), &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: name},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Date:              metav1.NewTime(runDay("2027-01-20")),
			Send:              billingv1alpha1.InvoiceDraftSendManual,
			Services:          []billingv1alpha1.InvoiceDraftService{{Key: "rack"}},
			Lines:             lines,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func sendNow(t *testing.T, cl client.Client, name string) {
	t.Helper()
	d := getDraft(t, cl, name)
	d.Spec.Send = billingv1alpha1.InvoiceDraftSendNow
	if err := cl.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func expectDraft(t *testing.T, cl client.Client, name string, phase billingv1alpha1.InvoiceDraftPhase, want ...string) {
	t.Helper()
	d := getDraft(t, cl, name)
	if d.Status.Phase != phase {
		t.Errorf("%s is %s, want %s", name, d.Status.Phase, phase)
	}
	if got, want := showDraft(d), strings.Join(want, "\n"); got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
	}
}

// Staff invoice the racks' next period now, with a line of their own. Until
// it's sent it's on the account's upcoming invoice too, and then it isn't.
func TestInvoiceRunInvoicesAServiceNow(t *testing.T) {
	cl, usage := invoicedOnce(t)
	const feb, mar = "Service Colocation Rack 2000.00 2027-02-15/2027-03-15", "Service Colocation Rack 2000.00 2027-03-15/2027-04-15"
	staff := separateInvoice(billingv1alpha1.InvoiceDraftSendManual).Spec.Lines[0]
	rackNow(t, cl, "acme-now", staff)

	for range 2 {
		reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
		if err := reconcileSend(t, cl, "acme-now"); err != nil {
			t.Fatal(err)
		}
	}
	remote := "Staff Remote hands 150.00 2027-01-20/2027-01-21"
	expectDraft(t, cl, "acme-now", billingv1alpha1.InvoiceDraftPhaseDraft, feb, remote)
	d := getDraft(t, cl, "acme-now")
	if d.Status.Total != "2150.00" {
		t.Errorf("total = %s, want 2150.00", d.Status.Total)
	}
	if l := d.Spec.Lines[0]; l.ServiceKey != "rack" || l.SKU != "COLO-RACK" || l.Quantity != "2" || l.UnitAmount != "1000.00" {
		t.Errorf("rack line = %+v", l)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); !strings.Contains(got, feb) {
		t.Errorf("the upcoming invoice before it's sent:\n%s\nwant it to bill %s", got, feb)
	}

	sendNow(t, cl, "acme-now")
	// The send step leaves it to the run, which checks what's owed first.
	if err := reconcileSend(t, cl, "acme-now"); err != nil {
		t.Fatal(err)
	}
	if _, ok := getInvoice(t, cl, "acme-now"); ok {
		t.Fatal("sent before the run froze it")
	}
	reconcileRun(t, cl, usage, "2027-01-20T09:05:00Z")
	expectDraft(t, cl, "acme-now", billingv1alpha1.InvoiceDraftPhaseFrozen, feb, remote)
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Rack") {
		t.Errorf("the upcoming invoice still bills the racks:\n%s", got)
	}
	if err := reconcileSend(t, cl, "acme-now"); err != nil {
		t.Fatal(err)
	}
	inv, ok := getInvoice(t, cl, "acme-now")
	if !ok || len(inv.Spec.Lines) != 2 || inv.Spec.Lines[0].Amount != "2000.00" {
		t.Fatalf("invoice = %+v", inv)
	}

	// The account's February invoice skips them, and March's doesn't.
	usage.complete = runDay("2027-03-15")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:01Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Rack") {
		t.Errorf("the February invoice bills the racks again:\n%s", got)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); !strings.Contains(got, mar) || strings.Contains(got, feb) {
		t.Errorf("the March invoice:\n%s\nwant it to bill only %s", got, mar)
	}
}

// Two invoices for the same service never bill the same period.
func TestInvoiceRunInvoicesAServiceNowTwice(t *testing.T) {
	cl, usage := invoicedOnce(t)
	rackNow(t, cl, "acme-now-1")
	rackNow(t, cl, "acme-now-2")
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	sendNow(t, cl, "acme-now-1")
	sendNow(t, cl, "acme-now-2")
	reconcileRun(t, cl, usage, "2027-01-20T09:05:00Z")
	expectDraft(t, cl, "acme-now-1", billingv1alpha1.InvoiceDraftPhaseFrozen, "Service Colocation Rack 2000.00 2027-02-15/2027-03-15")
	second := getDraft(t, cl, "acme-now-2")
	c := apimeta.FindStatusCondition(second.Status.Conditions, billingv1alpha1.InvoiceDraftConditionSent)
	if second.Spec.Send != billingv1alpha1.InvoiceDraftSendManual || second.Spec.SendGeneration != 0 || c == nil || c.Reason != billingv1alpha1.InvoiceDraftReasonPutBack {
		t.Fatalf("the second is %s with condition %+v, want it put back for staff to look at", second.Spec.Send, c)
	}
	reconcileRun(t, cl, usage, "2027-01-20T09:05:01Z")
	expectDraft(t, cl, "acme-now-2", billingv1alpha1.InvoiceDraftPhaseDraft, "Service Colocation Rack 2000.00 2027-03-15/2027-04-15")
}

// The account's own invoice goes out while staff are still looking: the
// separate one moves on to the next period, and one sent at that moment is
// put back rather than billing what they didn't see.
func TestInvoiceRunInvoicesAServiceNowAfterTheAccountWasInvoiced(t *testing.T) {
	cl, usage := invoicedOnce(t)
	rackNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-02-14T09:00:00Z")
	usage.complete = runDay("2027-02-15")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	sendNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:01Z")
	if got := getDraft(t, cl, "acme-now").Spec.Send; got != billingv1alpha1.InvoiceDraftSendManual {
		t.Fatalf("send = %s, want it put back", got)
	}
	reconcileRun(t, cl, usage, "2027-02-15T01:00:02Z")
	expectDraft(t, cl, "acme-now", billingv1alpha1.InvoiceDraftPhaseDraft, "Service Colocation Rack 2000.00 2027-03-15/2027-04-15")
}

// Nothing is sent while OpenMeter may still invoice the account.
func TestInvoiceRunInvoicesNoServiceBeforeOpenMeterStops(t *testing.T) {
	cl := switched(t)
	openMeterReports(t, cl, openMeterReasonSwitchMissed)
	usage := &fakeUsage{complete: runDay("2027-01-10")}
	rackNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	sendNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-01-10T09:00:01Z")
	d := getDraft(t, cl, "acme-now")
	if c := apimeta.FindStatusCondition(d.Status.Conditions, billingv1alpha1.InvoiceDraftConditionSent); d.Spec.Send != billingv1alpha1.InvoiceDraftSendManual || c == nil || !strings.Contains(c.Message, "OpenMeter") {
		t.Fatalf("send = %s, condition = %+v, want it put back because of OpenMeter", d.Spec.Send, c)
	}
}

// Taking the last service off takes its lines off, and leaves an invoice of
// staff's own lines, which is sent as any other.
func TestInvoiceRunServiceTakenOff(t *testing.T) {
	cl, usage := invoicedOnce(t)
	rackNow(t, cl, "acme-now", separateInvoice(billingv1alpha1.InvoiceDraftSendManual).Spec.Lines[0])
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	d := getDraft(t, cl, "acme-now")
	d.Spec.Services = nil
	if err := cl.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, usage, "2027-01-20T09:01:00Z")
	if err := reconcileSend(t, cl, "acme-now"); err != nil {
		t.Fatal(err)
	}
	expectDraft(t, cl, "acme-now", billingv1alpha1.InvoiceDraftPhaseDraft, "Staff Remote hands 150.00 2027-01-20/2027-01-21")
	if got := getDraft(t, cl, "acme-now").Status.Total; got != "150.00" {
		t.Errorf("total = %s, want 150.00", got)
	}
}

// A separate invoice that can't be written doesn't stop the account's own.
func TestInvoiceRunSeparateInvoiceFails(t *testing.T) {
	cl, usage := invoicedOnce(t)
	rackNow(t, cl, "acme-now")
	broken := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if obj.GetName() == "acme-now" {
				return errors.New("refused")
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	usage.complete = runDay("2027-02-15")
	r := &InvoiceRunReconciler{client: broken, Usage: usage, now: func() time.Time { return runDay("2027-02-15T01:00:00Z") }}
	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("err = %v, want it reported", err)
	}
	if got := getDraft(t, cl, "acme-2027-02-15").Status.Phase; got != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Errorf("the account's invoice is %s, want Frozen", got)
	}
}

// A held invoice keeps the period it bills while it's kept up to date: one
// made now bills the next.
func TestInvoiceRunInvoicesAServiceNowBesideAHeldInvoice(t *testing.T) {
	cl, usage := heldInvoice(t)
	var held string
	var list billingv1alpha1.InvoiceDraftList
	if err := cl.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	for _, d := range list.Items {
		if d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseHeld {
			held = d.Name
		}
	}
	before := getDraft(t, cl, held)
	rack := before.Spec.Lines[0]
	rackNow(t, cl, "acme-now")
	at := before.Spec.Date.UTC().Format(time.DateOnly) + "T03:00:00Z"
	checkedRun(t, cl, usage, at)
	sendNow(t, cl, "acme-now")
	checkedRun(t, cl, usage, at)
	checkedRun(t, cl, usage, at)
	now := getDraft(t, cl, "acme-now")
	if now.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen || len(now.Spec.Lines) != 1 || !now.Spec.Lines[0].Period.Start.Equal(&rack.Period.End) {
		t.Errorf("acme-now is %s:\n%s\nwant the period after the held invoice's", now.Status.Phase, showDraft(now))
	}
	if got, want := showDraft(getDraft(t, cl, held)), showDraft(before); got != want {
		t.Errorf("the held invoice:\n%s\nwant it as it was:\n%s", got, want)
	}
}

// The cache can be behind: it still shows the account's invoice as a draft
// after a pass froze it, as staff send the racks. They're put back, not
// billed on both.
func TestInvoiceRunInvoicesAServiceNowReadsPastTheCache(t *testing.T) {
	cl, usage := invoicedOnce(t)
	usage.complete = runDay("2027-02-15")
	rackNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-02-14T23:00:00Z")
	stale := getDraft(t, cl, "acme-2027-02-15")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	expectPhase(t, cl, "acme-2027-02-15", billingv1alpha1.InvoiceDraftPhaseFrozen)
	sendNow(t, cl, "acme-now")

	behind := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if l, ok := list.(*billingv1alpha1.InvoiceDraftList); ok {
				for i := range l.Items {
					if l.Items[i].Name == stale.Name {
						l.Items[i] = *stale
					}
				}
			}
			return nil
		},
	})
	r := &InvoiceRunReconciler{client: behind, live: cl, Usage: usage, now: func() time.Time { return runDay("2027-02-15T01:00:01Z") }}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}}); err != nil {
		t.Fatal(err)
	}
	if d := getDraft(t, cl, "acme-now"); d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft || d.Spec.Send != billingv1alpha1.InvoiceDraftSendManual {
		t.Errorf("acme-now is %s, sent %s: it bills a period the account's invoice has:\n%s", d.Status.Phase, d.Spec.Send, showDraft(d))
	}
}

// Freezing one can fail after it was written. Until that's known, the
// account's invoice for the same period waits, and so does another separate
// one.
func TestInvoiceRunWaitsForAServiceInvoiceBeingSent(t *testing.T) {
	cl, usage := invoicedOnce(t)
	usage.complete = runDay("2027-02-15")
	rackNow(t, cl, "acme-now")
	rackNow(t, cl, "acme-now-too")
	reconcileRun(t, cl, usage, "2027-02-14T23:00:00Z")
	sendNow(t, cl, "acme-now")
	sendNow(t, cl, "acme-now-too")
	lost := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			err := c.SubResource(sub).Update(ctx, obj, opts...)
			if obj.GetName() == "acme-now" {
				return errors.New("connection lost")
			}
			return err
		},
	})
	r := &InvoiceRunReconciler{client: lost, Usage: usage, now: func() time.Time { return runDay("2027-02-15T01:00:00Z") }}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}}); err == nil {
		t.Fatal("the failure wasn't reported")
	}
	expectPhase(t, cl, "acme-2027-02-15", billingv1alpha1.InvoiceDraftPhaseDraft)
	expectPhase(t, cl, "acme-now-too", billingv1alpha1.InvoiceDraftPhaseDraft)
	reconcileRun(t, cl, usage, "2027-02-15T01:00:01Z")
	expectPhase(t, cl, "acme-2027-02-15", billingv1alpha1.InvoiceDraftPhaseFrozen)
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Rack") {
		t.Errorf("both invoices bill the racks:\n%s", got)
	}
}

func expectPhase(t *testing.T, cl client.Client, name string, want billingv1alpha1.InvoiceDraftPhase) {
	t.Helper()
	if got := getDraft(t, cl, name).Status.Phase; got != want {
		t.Fatalf("%s is %s, want %s", name, got, want)
	}
}
