// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

// invoiceVoided reports whether an invoice was voided with nothing paid on
// it, so it billed nothing and its periods are owed again.
//
// Providers report one written off as uncollectible as Void too, with the
// unpaid balance still due. That one was owed, so it stays billed. So does
// one that was part paid: billing its periods again would charge for them
// twice.
func invoiceVoided(inv *billingv1alpha1.Invoice) bool {
	if inv.Status.Phase != billingv1alpha1.InvoicePhaseVoid {
		return false
	}
	due, ok1 := new(big.Rat).SetString(inv.Status.AmountDue)
	paid, ok2 := new(big.Rat).SetString(inv.Status.AmountPaid)
	return ok1 && ok2 && due.Sign() == 0 && paid.Sign() == 0
}

// voidedDrafts is the names of the drafts in a namespace whose Invoice was
// voided.
func (r *InvoiceRunReconciler) voidedDrafts(ctx context.Context, namespace string) (map[string]bool, error) {
	var list billingv1alpha1.InvoiceList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace), client.HasLabels{InvoiceDraftLabel}); err != nil {
		return nil, fmt.Errorf("listing invoices: %w", err)
	}
	out := map[string]bool{}
	for i := range list.Items {
		if invoiceVoided(&list.Items[i]) {
			out[list.Items[i].Labels[InvoiceDraftLabel]] = true
		}
	}
	return out, nil
}

// billed is what the account's frozen drafts before date billed, or all of
// them without a date, and the separate ones that bill services. Voided
// ones billed nothing.
func (run *accountRun) billed(drafts []billingv1alpha1.InvoiceDraft, date time.Time) []invoicerun.BilledLine {
	return append(billedLines(drafts, date, run.voided), billedLines(run.separate, time.Time{}, run.voided)...)
}

// reopened is the usage on voided invoices before date that no invoice since
// has billed. It's priced again however long ago it was: by then its period
// is usually closed to late usage.
func (run *accountRun) reopened(drafts []billingv1alpha1.InvoiceDraft, date time.Time) []invoicerun.Period {
	open := run.reopenedLines(drafts, date)
	out := make([]invoicerun.Period, 0, len(open))
	for _, l := range open {
		out = append(out, l.period)
	}
	return out
}

// reopenedOverage is the overage on voided invoices before date that no
// invoice since has billed, by child: billed again, it isn't late.
func (run *accountRun) reopenedOverage(drafts []billingv1alpha1.InvoiceDraft, date time.Time) map[string][]invoicerun.Period {
	out := map[string][]invoicerun.Period{}
	for _, l := range run.reopenedLines(drafts, date) {
		if l.overage {
			out[l.key] = append(out[l.key], l.period)
		}
	}
	return out
}

type reopenedLine struct {
	key     string
	period  invoicerun.Period
	overage bool
}

func (run *accountRun) reopenedLines(drafts []billingv1alpha1.InvoiceDraft, date time.Time) map[string]reopenedLine {
	usageOf := func(d *billingv1alpha1.InvoiceDraft) map[string]reopenedLine {
		out := map[string]reopenedLine{}
		for _, l := range d.Spec.Lines {
			if l.Source == billingv1alpha1.InvoiceLineSourceUsage && l.Period != nil {
				p := invoicerun.Period{Start: l.Period.Start.UTC(), End: l.Period.End.UTC()}
				overage := l.ParentKey != ""
				id := l.ServiceKey + "/" + l.Rate + "@" + p.String()
				if overage {
					id = overageKey(l.ServiceKey) + "@" + p.String()
				}
				out[id] = reopenedLine{key: l.ServiceKey, period: p, overage: overage}
			}
		}
		return out
	}
	// By date, so an invoice only settles what earlier ones reopened.
	open := map[string]reopenedLine{}
	for i := range drafts {
		d := &drafts[i]
		if building(d) || !d.Spec.Date.Time.Before(date) {
			continue
		}
		for k, l := range usageOf(d) {
			if run.voided[d.Name] {
				open[k] = l
			} else {
				delete(open, k)
			}
		}
	}
	return open
}

// voidedNow passes an invoice on when it's voided, and nothing else about it.
func voidedNow() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			before, ok1 := e.ObjectOld.(*billingv1alpha1.Invoice)
			after, ok2 := e.ObjectNew.(*billingv1alpha1.Invoice)
			return ok1 && ok2 && !invoiceVoided(before) && invoiceVoided(after)
		},
	}
}

// mapInvoiceToEntitlement builds an account's upcoming invoice again when one
// it was sent is voided.
func (r *InvoiceRunReconciler) mapInvoiceToEntitlement(ctx context.Context, obj client.Object) []reconcile.Request {
	inv, ok := obj.(*billingv1alpha1.Invoice)
	if !ok || inv.Labels[InvoiceDraftLabel] == "" {
		return nil
	}
	return r.entitlementsOf(ctx, inv.Namespace, inv.Spec.BillingAccountRef.Name)
}
