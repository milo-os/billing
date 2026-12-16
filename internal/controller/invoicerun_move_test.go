// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// moveDay moves the account's invoice day, as staff do.
func moveDay(t *testing.T, cl client.Client, day int32) {
	t.Helper()
	be := getEntitlement(t, cl)
	be.Spec.InvoiceDay = day
	if err := cl.Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
}

// onlyUpcoming checks the account has one draft billing is still building,
// and returns it.
func onlyUpcoming(t *testing.T, cl client.Client, date string) *billingv1alpha1.InvoiceDraft {
	t.Helper()
	var list billingv1alpha1.InvoiceDraftList
	if err := cl.List(context.Background(), &list, client.InNamespace(runNS)); err != nil {
		t.Fatal(err)
	}
	var out *billingv1alpha1.InvoiceDraft
	for i := range list.Items {
		if building(&list.Items[i]) {
			if out != nil {
				t.Fatalf("two upcoming drafts, %s and %s", out.Name, list.Items[i].Name)
			}
			out = &list.Items[i]
		}
	}
	if out == nil {
		t.Fatal("no upcoming draft")
	}
	if got := out.Spec.Date.UTC().Format(time.DateOnly); got != date {
		t.Fatalf("upcoming draft %s is dated %s, want %s", out.Name, got, date)
	}
	return out
}

// invoicedOnce is an account invoiced on 15 January, the first time by
// billing, with its upcoming draft for 15 February.
func invoicedOnce(t *testing.T) (client.Client, *fakeUsage) {
	t.Helper()
	cl := switched(t)
	usage := &fakeUsage{amounts: map[string]string{"2027-01-15": "20", "2027-02-01": "30"}, complete: runDay("2028-01-01")}
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-01-15T01:00:01Z")
	onlyUpcoming(t, cl, "2027-02-15")
	return cl, usage
}

// Moving the day brings the upcoming invoice forward to it, with the lines
// staff had added, and the next ones follow the new day.
func TestInvoiceRunMovesTheInvoiceDay(t *testing.T) {
	cl, usage := invoicedOnce(t)
	draft := onlyUpcoming(t, cl, "2027-02-15")
	draft.Spec.Lines = append(draft.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00", Note: "ticket 123", AddedBy: "jo@example.com",
	})
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}

	moveDay(t, cl, 1)
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	moved := onlyUpcoming(t, cl, "2027-02-01")
	want := strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-02-15/2027-03-15",
		"Usage Compute 20.00 2027-01-15/2027-02-01",
		"Staff Remote hands 150.00",
	}, "\n")
	if got := showDraft(moved); got != want {
		t.Fatalf("moved draft:\n%s\nwant:\n%s", got, want)
	}
	if l := moved.Spec.Lines[2]; moved.Name != draft.Name || l.AddedBy != "jo@example.com" || l.Note != "ticket 123" {
		t.Errorf("draft %s with staff line %+v, want the same draft with the line as it was", moved.Name, l)
	}
	// The account's schedule says so too, for customers to see.
	schedule := getEntitlement(t, cl).Status.InvoiceSchedule
	if schedule == nil || schedule.Day != 1 || !schedule.PeriodStart.Time.Equal(runDay("2027-01-15")) || !schedule.NextInvoiceDate.Time.Equal(runDay("2027-02-01")) {
		t.Errorf("status.invoiceSchedule = %+v, want the 1st, from 15 January to 1 February", schedule)
	}
	if from := moved.Status.PeriodStart; from == nil || !from.Time.Equal(runDay("2027-01-15")) {
		t.Errorf("periodStart = %v, want 15 January, the invoice before it", from)
	}
	if p := invoicePeriod(moved); !p.Start.Time.Equal(runDay("2027-01-15")) || !p.End.Time.Equal(runDay("2027-02-01").Add(-time.Second)) {
		t.Errorf("the invoice covers %s to %s, want 15 to 31 January", p.Start, p.End)
	}

	// From there it's monthly on the new day. The rack renews on the 15th
	// as before, and nothing is billed twice.
	reconcileRun(t, cl, usage, "2027-02-01T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-01T01:00:01Z")
	next := onlyUpcoming(t, cl, "2027-03-01")
	want = strings.Join([]string{
		"Service Colocation Rack 2000.00 2027-03-15/2027-04-15",
		"Usage Compute 30.00 2027-02-01/2027-03-01",
	}, "\n")
	if got := showDraft(next); got != want {
		t.Fatalf("next draft:\n%s\nwant:\n%s", got, want)
	}
	var days []int32
	for _, d := range getEntitlement(t, cl).Status.InvoiceDays {
		days = append(days, d.Day)
	}
	if len(days) != 2 || days[0] != 15 || days[1] != 1 {
		t.Errorf("status.invoiceDays = %v, want 15 then 1", days)
	}
}

// The new day has already gone by since the last invoice: the upcoming one
// goes out when it was going to, and the next on the new day.
func TestInvoiceRunMovedTooLate(t *testing.T) {
	cl, usage := invoicedOnce(t)
	moveDay(t, cl, 20)
	reconcileRun(t, cl, usage, "2027-01-25T09:00:00Z")
	onlyUpcoming(t, cl, "2027-02-15")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-15T01:00:01Z")
	onlyUpcoming(t, cl, "2027-02-20")
}

// Before billing's first invoice, the switch date stays: OpenMeter's last
// invoice goes up to it.
func TestInvoiceRunMovedBeforeTheSwitchDate(t *testing.T) {
	cl := switched(t)
	usage := &fakeUsage{complete: runDay("2028-01-01")}
	reconcileRun(t, cl, usage, "2027-01-05T09:00:00Z")
	moveDay(t, cl, 1)
	reconcileRun(t, cl, usage, "2027-01-05T10:00:00Z")
	onlyUpcoming(t, cl, "2027-01-15")
	reconcileRun(t, cl, usage, "2027-01-15T01:00:00Z")
	reconcileRun(t, cl, usage, "2027-01-15T01:00:01Z")
	onlyUpcoming(t, cl, "2027-02-01")
}

// Billing was down over the moved date: the invoice is still for that date,
// late, rather than skipped.
func TestInvoiceRunDownOverAMovedDate(t *testing.T) {
	cl, usage := invoicedOnce(t)
	moveDay(t, cl, 1)
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	onlyUpcoming(t, cl, "2027-02-01")
	reconcileRun(t, cl, usage, "2027-02-03T09:00:00Z")
	if got := getDraft(t, cl, "acme-2027-02-15"); got.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen || !got.Spec.Date.Time.Equal(runDay("2027-02-01")) {
		t.Fatalf("draft is %s for %s, want Frozen for 1 February", got.Status.Phase, got.Spec.Date)
	}
}

// Moved there and back, an invoice can have the name another one kept when
// it moved.
func TestInvoiceRunNameTaken(t *testing.T) {
	cl, usage := invoicedOnce(t)
	moveDay(t, cl, 1)
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	reconcileRun(t, cl, usage, "2027-02-01T01:00:00Z")
	moveDay(t, cl, 15)
	reconcileRun(t, cl, usage, "2027-02-01T02:00:00Z")
	if got := onlyUpcoming(t, cl, "2027-02-15"); got.Name != "acme-2027-02-15-2" {
		t.Errorf("draft is named %s, want acme-2027-02-15-2", got.Name)
	}
}

// A switched account from before billing recorded invoice days starts from
// its switch date's, even when its day has since moved.
func TestInvoiceRunRecordsTheDayItSwitchedOn(t *testing.T) {
	cl, usage := invoicedOnce(t)
	be := getEntitlement(t, cl)
	be.Status.InvoiceDays = nil
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	moveDay(t, cl, 1)
	reconcileRun(t, cl, usage, "2027-01-20T09:00:00Z")
	days := getEntitlement(t, cl).Status.InvoiceDays
	from := metav1.NewTime(runDay("2027-01-20T09:00:00Z"))
	if len(days) != 2 || days[0].Day != 15 || days[1].Day != 1 || !days[1].From.Equal(&from) {
		t.Errorf("status.invoiceDays = %+v, want 15, then 1 from 20 January", days)
	}
}
