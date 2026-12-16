// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

func reconcileSend(t *testing.T, cl client.Client, name string) error {
	t.Helper()
	r := &InvoiceSendReconciler{client: cl}
	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: name}})
	return err
}

func getInvoice(t *testing.T, cl client.Client, name string) (*billingv1alpha1.Invoice, bool) {
	t.Helper()
	var inv billingv1alpha1.Invoice
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: runNS, Name: name}, &inv); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return nil, false
		}
		t.Fatal(err)
	}
	return &inv, true
}

// setDraftPhase gives a draft a phase, as the invoice run would.
func setDraftPhase(t *testing.T, cl client.Client, d *billingv1alpha1.InvoiceDraft, phase billingv1alpha1.InvoiceDraftPhase) {
	t.Helper()
	d.Status.Phase = phase
	if err := cl.Status().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func TestInvoiceSend(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{
		amounts:  map[string]string{"2026-12-15": "12.345", "2027-01-15": "20"},
		complete: runDay("2027-01-15T02:00:00Z"),
	}
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	draft := getDraft(t, cl, "acme-2027-01-15")
	draft.Spec.Lines = append(draft.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00", Note: "ticket 123", AddedBy: "sam@example.com",
	})
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}

	// While it's a draft, nothing is sent.
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if _, ok := getInvoice(t, cl, "acme-2027-01-15"); ok {
		t.Fatal("an invoice was sent from a draft that isn't frozen")
	}

	// Frozen on its date, it's sent.
	reconcileRun(t, cl, usage, "2027-01-15T04:00:00Z")
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	draft = getDraft(t, cl, "acme-2027-01-15")
	if draft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseSent || draft.Status.InvoiceRef == nil || draft.Status.InvoiceRef.Name != "acme-2027-01-15" {
		t.Fatalf("draft status = %s %+v, want Sent with its invoice", draft.Status.Phase, draft.Status.InvoiceRef)
	}
	inv, ok := getInvoice(t, cl, "acme-2027-01-15")
	if !ok {
		t.Fatal("no invoice was sent")
	}
	if len(inv.Spec.Lines) != 2 {
		t.Fatalf("invoice has %d lines, want the draft's 2", len(inv.Spec.Lines))
	}
	for i, l := range inv.Spec.Lines {
		want := draft.Spec.Lines[i]
		want.Note, want.AddedBy = "", ""
		if !apiequality.Semantic.DeepEqual(l, want) {
			t.Errorf("invoice line %d = %+v, want %+v", i, l, want)
		}
	}
	if note := inv.Spec.Lines[1].Note; note != "" {
		t.Errorf("staff note %q was copied to the invoice", note)
	}
	if draft.Spec.Lines[1].Note != "ticket 123" {
		t.Error("the staff note left the draft")
	}
	if inv.Spec.BillingAccountRef.Name != "acme" || inv.Labels[InvoiceDraftLabel] != "acme-2027-01-15" || inv.Labels[InvoiceRunAccountLabel] != "acme" {
		t.Errorf("invoice = %+v %v", inv.Spec.BillingAccountRef, inv.Labels)
	}
	if len(inv.OwnerReferences) != 1 || inv.OwnerReferences[0].Kind != "BillingAccount" || inv.OwnerReferences[0].Name != "acme" {
		t.Errorf("owner references = %+v", inv.OwnerReferences)
	}
	// It bills no usage, so it's for the month ahead.
	wantPeriod := billingv1alpha1.InvoicePeriod{
		Start: metav1.NewTime(runDay("2027-01-15")),
		End:   metav1.NewTime(runDay("2027-02-14T23:59:59Z")),
	}
	if !inv.Spec.Period.Start.Equal(&wantPeriod.Start) || !inv.Spec.Period.End.Equal(&wantPeriod.End) {
		t.Errorf("period = %s to %s, want %s to %s", inv.Spec.Period.Start, inv.Spec.Period.End, wantPeriod.Start, wantPeriod.End)
	}

	// Sending again changes nothing.
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}

	// The next invoice doesn't bill what was sent again.
	reconcileRun(t, cl, usage, "2027-01-15T04:00:01Z")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Usage Compute 20.00 2027-01-15/2027-02-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != want {
		t.Fatalf("next draft:\n%s\nwant:\n%s", got, want)
	}
}

func TestInvoiceSendRetried(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-01-15T02:00:00Z")}
	reconcileRun(t, cl, usage, "2027-01-15T04:00:00Z")

	// The invoice was made, but the draft wasn't marked Sent.
	draft := getDraft(t, cl, "acme-2027-01-15")
	var account billingv1alpha1.BillingAccount
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: runNS, Name: "acme"}, &account); err != nil {
		t.Fatal(err)
	}
	if err := cl.Create(context.Background(), invoiceFromDraft(draft, &account)); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseSent {
		t.Fatalf("phase = %s, want Sent", got.Status.Phase)
	}
}

func TestInvoiceSendWontTakeAnotherInvoice(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-01-15T02:00:00Z")}
	reconcileRun(t, cl, usage, "2027-01-15T04:00:00Z")
	other := &billingv1alpha1.Invoice{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme-2027-01-15"},
		Spec:       billingv1alpha1.InvoiceSpec{BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"}},
	}
	if err := cl.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err == nil {
		t.Fatal("sent onto an invoice it didn't make")
	}
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen {
		t.Fatalf("phase = %s, want Frozen", got.Status.Phase)
	}
}

func TestInvoiceSendHeld(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2027-01-15T02:00:00Z")}
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	draft := getDraft(t, cl, "acme-2027-01-15")
	setDraftPhase(t, cl, draft, billingv1alpha1.InvoiceDraftPhaseHeld)

	// Held, it waits for staff.
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if _, ok := getInvoice(t, cl, "acme-2027-01-15"); ok {
		t.Fatal("a held draft was sent")
	}

	// Released, it's sent.
	draft = getDraft(t, cl, "acme-2027-01-15")
	draft.Spec.Release = true
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseSent {
		t.Fatalf("phase = %s, want Sent", got.Status.Phase)
	}
	if _, ok := getInvoice(t, cl, "acme-2027-01-15"); !ok {
		t.Fatal("no invoice was sent")
	}
}

func TestInvoiceSendSkipsAnEmptyDraft(t *testing.T) {
	cl := switched(t)
	draft := &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme-2027-01-15"},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Date:              metav1.NewTime(runDay("2027-01-15")),
		},
	}
	if err := cl.Create(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	setDraftPhase(t, cl, draft, billingv1alpha1.InvoiceDraftPhaseFrozen)
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseSkipped || got.Status.InvoiceRef != nil {
		t.Fatalf("status = %s %+v, want Skipped with no invoice", got.Status.Phase, got.Status.InvoiceRef)
	}
	if _, ok := getInvoice(t, cl, "acme-2027-01-15"); ok {
		t.Fatal("an invoice was sent with no lines")
	}
}

func TestInvoicePeriodSentNow(t *testing.T) {
	d := &billingv1alpha1.InvoiceDraft{Spec: billingv1alpha1.InvoiceDraftSpec{
		Date: metav1.NewTime(runDay("2027-01-20")), Send: billingv1alpha1.InvoiceDraftSendNow,
	}}
	p := invoicePeriod(d)
	if !p.Start.Time.Equal(runDay("2027-01-20")) || !p.End.Time.Equal(runDay("2027-01-20")) {
		t.Errorf("period = %s to %s, want the day it's sent", p.Start, p.End)
	}
	month := func(start, end string) billingv1alpha1.InvoiceLine {
		return billingv1alpha1.InvoiceLine{Period: &billingv1alpha1.BilledPeriod{
			Start: metav1.NewTime(runDay(start)), End: metav1.NewTime(runDay(end)),
		}}
	}
	d.Spec.Lines = []billingv1alpha1.InvoiceLine{month("2027-01-10", "2027-01-11"), month("2026-12-01", "2027-01-01")}
	if p := invoicePeriod(d); !p.Start.Time.Equal(runDay("2026-12-01")) || !p.End.Time.Equal(runDay("2027-01-11").Add(-time.Second)) {
		t.Errorf("period = %s to %s, want from the first to the last day its lines are for", p.Start, p.End)
	}
	d.Spec.Send = billingv1alpha1.InvoiceDraftSendOnDate
	if p := invoicePeriod(d); !p.Start.Time.Equal(runDay("2026-12-20")) || !p.End.Time.Equal(runDay("2027-01-20").Add(-time.Second)) {
		t.Errorf("period = %s to %s, want the month up to its date", p.Start, p.End)
	}
}

func TestInvoiceSendHoldsTooManyLines(t *testing.T) {
	cl := switched(t)
	draft := &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme-2027-01-15"},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Date:              metav1.NewTime(runDay("2027-01-15")),
		},
	}
	for i := 0; i <= validation.MaxInvoiceLines; i++ {
		draft.Spec.Lines = append(draft.Spec.Lines, billingv1alpha1.InvoiceLine{
			Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "1.00",
		})
	}
	if err := cl.Create(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	setDraftPhase(t, cl, draft, billingv1alpha1.InvoiceDraftPhaseFrozen)
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	got := getDraft(t, cl, "acme-2027-01-15")
	if got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Status.Holds) != 1 || got.Status.Holds[0].Check != InvoiceDraftHoldTooManyLines {
		t.Fatalf("status = %s %+v, want Held for TooManyLines", got.Status.Phase, got.Status.Holds)
	}

	// Released, it still isn't sent, and isn't held twice.
	got.Spec.Release = true
	if err := cl.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, "acme-2027-01-15"); err != nil {
		t.Fatal(err)
	}
	if got := getDraft(t, cl, "acme-2027-01-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || len(got.Status.Holds) != 1 {
		t.Fatalf("status = %s %+v after release, want still Held once", got.Status.Phase, got.Status.Holds)
	}
	if _, ok := getInvoice(t, cl, "acme-2027-01-15"); ok {
		t.Fatal("sent an invoice with too many lines")
	}
}

// separateInvoice is an invoice of $150.00 staff make for the account.
func separateInvoice(send billingv1alpha1.InvoiceDraftSend) *billingv1alpha1.InvoiceDraft {
	return &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: "acme-x7k2p"},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Date:              metav1.NewTime(runDay("2027-01-20")),
			Send:              send,
			Lines: []billingv1alpha1.InvoiceLine{{
				Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands",
				Quantity: "1", UnitAmount: "150.00", Amount: "150.00", Note: "ticket 123", AddedBy: "sam@example.com",
				Period: &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(runDay("2027-01-20")), End: metav1.NewTime(runDay("2027-01-21"))},
			}},
		},
	}
}

func TestInvoiceSendSeparateInvoice(t *testing.T) {
	cl := switched(t)
	if err := cl.Create(context.Background(), separateInvoice(billingv1alpha1.InvoiceDraftSendManual)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reconcileSend(t, cl, "acme-x7k2p"); err != nil {
			t.Fatal(err)
		}
	}
	draft := getDraft(t, cl, "acme-x7k2p")
	if draft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft || draft.Status.Total != "150.00" {
		t.Fatalf("status = %+v, want a Draft of 150.00", draft.Status)
	}
	if _, ok := getInvoice(t, cl, "acme-x7k2p"); ok {
		t.Fatal("sent before staff asked for it")
	}

	draft.Spec.Send = billingv1alpha1.InvoiceDraftSendNow
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, "acme-x7k2p"); err != nil {
		t.Fatal(err)
	}
	if draft = getDraft(t, cl, "acme-x7k2p"); draft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseSent {
		t.Fatalf("phase = %s, want Sent", draft.Status.Phase)
	}
	inv, ok := getInvoice(t, cl, "acme-x7k2p")
	if !ok || len(inv.Spec.Lines) != 1 || inv.Spec.Lines[0].Amount != "150.00" {
		t.Fatalf("invoice = %+v", inv)
	}
	if l := inv.Spec.Lines[0]; l.Note != "" || l.AddedBy != "" {
		t.Errorf("the customer's invoice has the note %q and who added it %q", l.Note, l.AddedBy)
	}
}

// A separate invoice, even a later one carrying the account's label, isn't
// one of the account's dated invoices: it doesn't move its next date.
func TestInvoiceRunIgnoresSeparateInvoices(t *testing.T) {
	cl := switched(t)
	separate := separateInvoice(billingv1alpha1.InvoiceDraftSendNow)
	separate.Labels = map[string]string{InvoiceRunAccountLabel: "acme"}
	if err := cl.Create(context.Background(), separate); err != nil {
		t.Fatal(err)
	}
	if err := reconcileSend(t, cl, separate.Name); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, cl, &fakeUsage{complete: runDay("2027-01-15")}, "2027-01-10T09:00:00Z")
	if d := getDraft(t, cl, "acme-2027-01-15"); d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft {
		t.Fatalf("upcoming invoice = %+v", d.Status)
	}
}
