// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// invoiceStatus has the provider report on the invoice sent from a draft.
func invoiceStatus(t *testing.T, cl client.Client, name string, s billingv1alpha1.InvoiceStatus) {
	t.Helper()
	inv, ok := getInvoice(t, cl, name)
	if !ok {
		t.Fatalf("no invoice %s", name)
	}
	inv.Status = s
	if err := cl.Status().Update(context.Background(), inv); err != nil {
		t.Fatal(err)
	}
}

var voided = billingv1alpha1.InvoiceStatus{Phase: billingv1alpha1.InvoicePhaseVoid, Total: "2020.00", AmountPaid: "0", AmountDue: "0"}

// invoicedIn runs and sends the account's invoices up to a month.
func invoicedIn(t *testing.T, dates ...string) (client.Client, *fakeUsage) {
	t.Helper()
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2028-01-01"), amounts: map[string]string{
		"2027-01-15": "20", "2027-02-15": "21", "2027-03-15": "22", "2027-04-15": "23",
	}}
	invoiceOn(t, cl, usage, dates...)
	return cl, usage
}

func invoiceOn(t *testing.T, cl client.Client, usage UsagePricer, dates ...string) {
	t.Helper()
	for _, date := range dates {
		reconcileRun(t, cl, usage, date+"T01:00:00Z")
		if err := reconcileSend(t, cl, "acme-"+date); err != nil {
			t.Fatal(err)
		}
		reconcileRun(t, cl, usage, date+"T01:00:01Z")
	}
}

// What a voided invoice billed is on the next one, once: the racks' period,
// and its usage, as ordinary usage rather than usage that came late.
func TestInvoiceRunBillsAVoidedInvoiceAgain(t *testing.T) {
	cl, usage := invoicedIn(t, "2027-01-15", "2027-02-15")
	before := showDraft(getDraft(t, cl, "acme-2027-03-15"))
	invoiceStatus(t, cl, "acme-2027-02-15", voided)
	reconcileRun(t, cl, usage, "2027-02-20T09:00:00Z")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Compute 20.00 2027-01-15/2027-02-15",
		"Usage Compute 21.00 2027-02-15/2027-03-15",
	}, "\n")
	if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != want {
		t.Fatalf("the next invoice:\n%s\nwant:\n%s\nbefore it was voided:\n%s", got, want, before)
	}
	invoiceOn(t, cl, usage, "2027-03-15")
	if got, want := showDraft(getDraft(t, cl, "acme-2027-04-15")), "Service Colocation Rack 2000.00 2027-04-15/2027-05-15\nUsage Compute 22.00 2027-03-15/2027-04-15"; got != want {
		t.Errorf("the one after:\n%s\nwant:\n%s", got, want)
	}
}

// Usage is priced again even once its period is closed to late usage, and
// only until it's billed.
func TestInvoiceRunBillsAVoidedInvoicesOldUsageAgain(t *testing.T) {
	cl, usage := invoicedIn(t, "2027-01-15", "2027-02-15", "2027-03-15", "2027-04-15")
	invoiceStatus(t, cl, "acme-2027-02-15", voided)
	usage.queries = nil
	reconcileRun(t, cl, usage, "2027-04-20T09:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-05-15")); !strings.Contains(got, "Usage Compute 20.00 2027-01-15/2027-02-15") || !strings.Contains(got, "2000.00 2027-02-15/2027-03-15") {
		t.Errorf("the next invoice doesn't bill what was voided:\n%s", got)
	}
	if got := strings.Join(usage.queries, " "); strings.Contains(got, "2027-02-15/2027-03-15") {
		t.Errorf("priced %s: February's isn't reopened", got)
	}
	invoiceOn(t, cl, usage, "2027-05-15")
	usage.queries = nil
	reconcileRun(t, cl, usage, "2027-05-20T09:00:00Z")
	if got := strings.Join(usage.queries, " "); strings.Contains(got, "2027-01-15/2027-02-15") {
		t.Errorf("priced %s: January's has been billed again", got)
	}

	// The invoice that billed it again is voided too.
	invoiceStatus(t, cl, "acme-2027-05-15", voided)
	reconcileRun(t, cl, usage, "2027-05-21T09:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-06-15")); !strings.Contains(got, "Usage Compute 20.00 2027-01-15/2027-02-15") {
		t.Errorf("after the second was voided:\n%s", got)
	}
}

// One written off was owed, and one part paid has been paid for: neither is
// billed again.
func TestInvoiceRunKeepsWhatWasOwed(t *testing.T) {
	for name, s := range map[string]billingv1alpha1.InvoiceStatus{
		"written off": {Phase: billingv1alpha1.InvoicePhaseVoid, AmountPaid: "0", AmountDue: "2020.00"},
		"part paid":   {Phase: billingv1alpha1.InvoicePhaseVoid, AmountPaid: "500.00", AmountDue: "0"},
		"no amounts":  {Phase: billingv1alpha1.InvoicePhaseVoid},
		"paid":        {Phase: billingv1alpha1.InvoicePhasePaid, AmountPaid: "2020.00", AmountDue: "0"},
	} {
		t.Run(name, func(t *testing.T) {
			cl, usage := invoicedIn(t, "2027-01-15", "2027-02-15")
			before := showDraft(getDraft(t, cl, "acme-2027-03-15"))
			invoiceStatus(t, cl, "acme-2027-02-15", s)
			reconcileRun(t, cl, usage, "2027-02-20T09:00:00Z")
			if got := showDraft(getDraft(t, cl, "acme-2027-03-15")); got != before {
				t.Errorf("the next invoice:\n%s\nwant it as it was:\n%s", got, before)
			}
		})
	}
}

// Staff void a service they invoiced by mistake: the account's own invoice
// bills it, as if they never had.
func TestInvoiceRunServiceInvoiceVoided(t *testing.T) {
	cl, usage := invoicedIn(t, "2027-01-15")
	before := showDraft(getDraft(t, cl, "acme-2027-02-15"))
	rackNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	sendNow(t, cl, "acme-now")
	reconcileRun(t, cl, usage, "2027-01-20T09:01:00Z")
	if err := reconcileSend(t, cl, "acme-now"); err != nil {
		t.Fatal(err)
	}
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); strings.Contains(got, "Rack") {
		t.Fatalf("the upcoming invoice bills the racks again:\n%s", got)
	}
	invoiceStatus(t, cl, "acme-now", voided)
	reconcileRun(t, cl, usage, "2027-01-21T09:00:00Z")
	if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != before {
		t.Errorf("the upcoming invoice:\n%s\nwant:\n%s", got, before)
	}
}

// Only an invoice being voided builds the account's next one again.
func TestVoidedNow(t *testing.T) {
	cl, _ := invoicedIn(t, "2027-01-15")
	open, _ := getInvoice(t, cl, "acme-2027-01-15")
	gone := open.DeepCopy()
	gone.Status = voided
	p := voidedNow()
	if !p.Update(event.UpdateEvent{ObjectOld: open, ObjectNew: gone}) {
		t.Error("ignored an invoice being voided")
	}
	if p.Update(event.UpdateEvent{ObjectOld: gone, ObjectNew: gone}) || p.Update(event.UpdateEvent{ObjectOld: open, ObjectNew: open}) || p.Create(event.CreateEvent{Object: gone}) {
		t.Error("passed on an invoice that wasn't just voided")
	}
	r := &InvoiceRunReconciler{client: cl, now: time.Now}
	if got := r.mapInvoiceToEntitlement(context.Background(), gone); len(got) != 1 || got[0].Name != "acme" {
		t.Errorf("requests = %v, want the account's entitlement", got)
	}
}
