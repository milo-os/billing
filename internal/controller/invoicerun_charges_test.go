// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// waitingCharge is a charge of 2 × $150.00 less 10% that openmeter-provider
// says is billing's to invoice.
func waitingCharge(name string, change ...func(*billingv1alpha1.Charge)) *billingv1alpha1.Charge {
	c := &billingv1alpha1.Charge{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: runNS, Name: name, UID: types.UID(name + "-uid"),
			Annotations: map[string]string{billingv1alpha1.ChargeAddedByAnnotation: "sam@example.com"},
		},
		Spec: billingv1alpha1.ChargeSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: "remote-hands-v1", Namespace: "milo-system"},
			Description:       "Remote hands", Quantity: "2", UnitAmount: "150.00", DiscountPercent: "10",
			Tax:           &billingv1alpha1.PricingTax{Code: "txcd_10000000"},
			ServicePeriod: &billingv1alpha1.ServicePeriod{Start: "2027-01-04", End: "2027-01-05"},
			Note:          "ticket 123", Invoice: billingv1alpha1.ChargeInvoiceNext,
		},
		Status: billingv1alpha1.ChargeStatus{
			Phase: billingv1alpha1.ChargePhasePending,
			Conditions: []metav1.Condition{{
				Type: billingv1alpha1.ChargeConditionReady, Status: metav1.ConditionFalse, Reason: chargeReasonInvoicedByBilling,
			}},
		},
	}
	for _, f := range change {
		f(c)
	}
	return c
}

func chargeNow(group string, size int32) func(*billingv1alpha1.Charge) {
	return func(c *billingv1alpha1.Charge) {
		c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNow
		c.Spec.DaysUntilDue = ptr.To[int32](45)
		if group != "" {
			c.Spec.InvoiceGroup = &billingv1alpha1.ChargeInvoiceGroup{Name: group, Size: size}
		}
	}
}

func createCharges(t *testing.T, cl client.Client, charges ...*billingv1alpha1.Charge) {
	t.Helper()
	for _, c := range charges {
		if err := cl.Create(context.Background(), c.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
}

func chargeNames(t *testing.T, cl client.Client) string {
	t.Helper()
	var list billingv1alpha1.ChargeList
	if err := cl.List(context.Background(), &list, client.InNamespace(runNS)); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range list.Items {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func staffLines(d *billingv1alpha1.InvoiceDraft) []billingv1alpha1.InvoiceLine {
	var out []billingv1alpha1.InvoiceLine
	for _, l := range d.Spec.Lines {
		if l.Source == billingv1alpha1.InvoiceLineSourceStaff {
			out = append(out, l)
		}
	}
	return out
}

func TestInvoiceRunMovesWaitingCharges(t *testing.T) {
	cl := switched(t)
	createCharges(t, cl,
		waitingCharge("hands"),
		// OpenMeter's, still: one it holds for its last invoice, and one on it.
		waitingCharge("openmeters", func(c *billingv1alpha1.Charge) {
			c.Status.Phase = billingv1alpha1.ChargePhaseScheduled
			c.Status.Conditions[0].Reason = "Scheduled"
		}),
		waitingCharge("on-invoice", func(c *billingv1alpha1.Charge) {
			c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: billingv1alpha1.ChargeConditionOnInvoice, Status: metav1.ConditionTrue})
		}),
		waitingCharge("another-accounts", func(c *billingv1alpha1.Charge) { c.Spec.BillingAccountRef.Name = "other" }),
	)
	usage := &fakeUsage{complete: runDay("2027-01-15")}
	for range 2 {
		reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	}
	if got := chargeNames(t, cl); got != "another-accounts on-invoice openmeters" {
		t.Errorf("charges left = %s", got)
	}
	draft := getDraft(t, cl, "acme-2027-01-15")
	lines := staffLines(draft)
	if len(lines) != 1 {
		t.Fatalf("draft has %d staff lines, want the charge once: %s", len(lines), showDraft(draft))
	}
	l := lines[0]
	if l.Description != "Remote hands" || l.Quantity != "2" || l.UnitAmount != "150.00" || l.Amount != "300.00" || l.Discount != "30.00" ||
		l.DiscountPercent != "10" || l.ServicePricing != "remote-hands-v1" || l.TaxCode != "txcd_10000000" || l.Note != "ticket 123" || l.AddedBy != "sam@example.com" {
		t.Errorf("line = %+v", l)
	}
	if !l.Period.Start.Time.Equal(runDay("2027-01-04")) || !l.Period.End.Time.Equal(runDay("2027-01-06")) {
		t.Errorf("period = %s to %s, want both of the charge's days", l.Period.Start, l.Period.End)
	}
	if want := draftTotal(draft.Spec.Lines); draft.Status.Total != want {
		t.Errorf("total = %s, want %s with the charge on it", draft.Status.Total, want)
	}
}

// A charge whose delete fails after its line is written is deleted on the
// next pass, not added again.
func TestInvoiceRunMovesAChargeOnce(t *testing.T) {
	for name, change := range map[string]func(*billingv1alpha1.Charge){
		"next invoice": func(*billingv1alpha1.Charge) {},
		"now":          chargeNow("", 0),
	} {
		t.Run(name, func(t *testing.T) {
			cl := switched(t)
			createCharges(t, cl, waitingCharge("hands", change))
			fail := true
			flaky := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if fail {
						fail = false
						return errors.New("connection lost")
					}
					return c.Delete(ctx, obj, opts...)
				},
			})
			r := &InvoiceRunReconciler{client: flaky, Usage: &fakeUsage{complete: runDay("2027-01-15")}, now: func() time.Time { return runDay("2027-01-10T09:00:00Z") }}
			request := reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: "acme"}}
			if _, err := r.Reconcile(context.Background(), request); err == nil {
				t.Fatal("the failed delete wasn't reported")
			}
			if _, err := r.Reconcile(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			if got := chargeNames(t, cl); got != "" {
				t.Errorf("charges left = %s", got)
			}
			var list billingv1alpha1.InvoiceDraftList
			if err := cl.List(context.Background(), &list); err != nil {
				t.Fatal(err)
			}
			n := 0
			for i := range list.Items {
				n += len(staffLines(&list.Items[i]))
			}
			if n != 1 {
				t.Errorf("the charge is on %d lines, want 1", n)
			}
		})
	}
}

func TestInvoiceRunMovesChargesInvoicedNow(t *testing.T) {
	cl := switched(t)
	createCharges(t, cl, waitingCharge("alone", chargeNow("", 0)), waitingCharge("group-a", chargeNow("build", 2)))
	usage := &fakeUsage{complete: runDay("2027-01-15")}
	reconcileRun(t, cl, usage, "2027-01-10T09:00:00Z")
	if got := chargeNames(t, cl); got != "group-a" {
		t.Fatalf("charges left = %s, want the group's waiting for its other charge", got)
	}
	alone := getDraft(t, cl, "charge-alone-uid")
	if alone.Spec.Send != billingv1alpha1.InvoiceDraftSendNow || len(alone.Spec.Lines) != 1 || ptr.Deref(alone.Spec.DaysUntilDue, 0) != 45 ||
		!alone.Spec.Date.Time.Equal(runDay("2027-01-10")) {
		t.Errorf("separate invoice = %+v", alone.Spec)
	}
	if err := reconcileSend(t, cl, alone.Name); err != nil {
		t.Fatal(err)
	}
	if inv, ok := getInvoice(t, cl, alone.Name); !ok || ptr.Deref(inv.Spec.DaysUntilDue, 0) != 45 {
		t.Errorf("invoice = %+v, want it due in 45 days", inv)
	}

	createCharges(t, cl, waitingCharge("group-b", chargeNow("build", 2)))
	reconcileRun(t, cl, usage, "2027-01-10T10:00:00Z")
	if got := chargeNames(t, cl); got != "" {
		t.Errorf("charges left = %s", got)
	}
	if d := getDraft(t, cl, "charge-group-a-uid"); len(d.Spec.Lines) != 2 {
		t.Errorf("the group's invoice has %d lines, want both charges", len(d.Spec.Lines))
	}
	if n := len(staffLines(getDraft(t, cl, "acme-2027-01-15"))); n != 0 {
		t.Errorf("the upcoming invoice has %d staff lines, want none", n)
	}
}

// A charge admission refuses stays where it is, and the account's invoice
// is still built.
func TestInvoiceRunLeavesAChargeItCantMove(t *testing.T) {
	cl := switched(t)
	createCharges(t, cl, waitingCharge("refused"), waitingCharge("taken", func(c *billingv1alpha1.Charge) { c.Spec.Description = "Cable" }))
	strict := interceptor.NewClient(cl.(client.WithWatch), interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if d, ok := obj.(*billingv1alpha1.InvoiceDraft); ok && slices.ContainsFunc(d.Spec.Lines, func(l billingv1alpha1.InvoiceLine) bool { return l.Description == "Remote hands" }) {
				return apierrors.NewInvalid(billingv1alpha1.GroupVersion.WithKind("InvoiceDraft").GroupKind(), d.Name, nil)
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	reconcileRun(t, strict, &fakeUsage{complete: runDay("2027-01-15")}, "2027-01-10T09:00:00Z")
	if got := chargeNames(t, cl); got != "refused" {
		t.Errorf("charges left = %s, want the refused one", got)
	}
	if d := getDraft(t, cl, "acme-2027-01-15"); len(staffLines(d)) != 1 || d.Status.Total == "" {
		t.Errorf("draft = %s", showDraft(d))
	}
}
