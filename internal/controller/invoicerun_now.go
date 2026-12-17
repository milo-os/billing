// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// sendingServices reports whether a separate invoice that bills services is
// being sent and isn't known to be frozen yet.
func sendingServices(d billingv1alpha1.InvoiceDraft) bool {
	return d.Spec.Send == billingv1alpha1.InvoiceDraftSendNow && building(&d) && d.DeletionTimestamp.IsZero()
}

// buildServiceInvoices keeps the service lines of the account's separate
// invoices up to date while staff prepare them, and freezes the ones staff
// have sent. It runs in the same pass as the account's own invoice and
// before it, and one account's passes never overlap, so a period goes on
// one or the other: whichever is frozen first has billed it. date is the
// account's next invoice date.
//
// A problem with one is returned once the rest are done. One being sent may
// have been frozen even so, so nothing after it is sent in the same pass: it
// could bill the same periods.
func (r *InvoiceRunReconciler) buildServiceInvoices(ctx context.Context, run *accountRun, drafts []billingv1alpha1.InvoiceDraft, date time.Time) error {
	var errs []error
	for i := range run.separate {
		if !building(&run.separate[i]) || !run.separate[i].DeletionTimestamp.IsZero() {
			continue
		}
		if sendingServices(run.separate[i]) && slices.ContainsFunc(run.separate[:i], sendingServices) {
			continue
		}
		if err := r.buildServiceInvoice(ctx, run, drafts, &run.separate[i], date); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *InvoiceRunReconciler) buildServiceInvoice(ctx context.Context, run *accountRun, drafts []billingv1alpha1.InvoiceDraft,
	current *billingv1alpha1.InvoiceDraft, date time.Time) error {
	keys := make([]string, 0, len(current.Spec.Services))
	for _, s := range current.Spec.Services {
		keys = append(keys, s.Key)
	}
	lines, err := invoicerun.NowLines(invoicerun.Input{
		Date:         date,
		InvoiceDay:   int(run.be.Spec.InvoiceDay),
		EarlierDays:  earlierDays(run.be),
		Services:     run.services,
		Billed:       append(billedLines(drafts, time.Time{}), billedLines(run.separate, time.Time{})...),
		BilledBefore: run.billedBefore,
	}, keys)
	if err != nil {
		return fmt.Errorf("working out separate invoice %s: %w", current.Name, err)
	}
	want := invoiceLines(lines, run.services, run.pricings, nil)

	draft := current.DeepCopy()
	if draft.Spec.Send == billingv1alpha1.InvoiceDraftSendNow {
		switch {
		case !apiequality.Semantic.DeepEqual(want, validation.BillingLines(draft.Spec.Lines)):
			return r.putBack(ctx, current, "what its services owe changed as it was being sent; look at it again, then send it")
		case !openMeterStops(run.be):
			return r.putBack(ctx, current, "OpenMeter may still invoice these services: openmeter-provider hasn't reported that the account's subscription has ended, or ends on the switch date")
		}
	} else {
		for _, l := range draft.Spec.Lines {
			if !validation.IsBillingLine(l) {
				want = append(want, l)
			}
		}
		if n := len(want); n > validation.MaxInvoiceLines {
			return fmt.Errorf("separate invoice %s would have %d lines, and an invoice takes %d: take services or lines off it", draft.Name, n, validation.MaxInvoiceLines)
		}
		if !apiequality.Semantic.DeepEqual(want, draft.Spec.Lines) {
			draft.Spec.Lines = want
			if err := r.client.Update(ctx, draft); err != nil {
				return fmt.Errorf("updating separate invoice %s: %w", draft.Name, err)
			}
		}
		if !validation.BillsServicesNow(draft) {
			// Its last service was taken off. InvoiceSendReconciler has it
			// from here, as any separate invoice.
			*current = *draft
			return nil
		}
	}

	status := draft.Status.DeepCopy()
	status.Phase = billingv1alpha1.InvoiceDraftPhaseDraft
	if draft.Spec.Send == billingv1alpha1.InvoiceDraftSendNow {
		status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
	}
	status.Total = draftTotal(draft.Spec.Lines)
	status.ObservedGeneration = draft.Generation
	if !apiequality.Semantic.DeepEqual(*status, draft.Status) {
		built := metav1.NewTime(run.now)
		status.BuiltAt = &built
		draft.Status = *status
		if err := r.client.Status().Update(ctx, draft); err != nil {
			return fmt.Errorf("updating separate invoice %s: %w", draft.Name, err)
		}
		if status.Phase == billingv1alpha1.InvoiceDraftPhaseFrozen {
			log.FromContext(ctx).Info("froze a separate invoice for services to send", "invoiceDraft", draft.Name,
				"billingAccount", draft.Spec.BillingAccountRef.Name, "services", len(keys), "lines", len(draft.Spec.Lines), "total", status.Total)
		}
	}
	*current = *draft
	return nil
}

// putBack makes a separate invoice staff sent Manual again, and says why,
// rather than send something they didn't see. The change to the draft
// builds it again.
func (r *InvoiceRunReconciler) putBack(ctx context.Context, d *billingv1alpha1.InvoiceDraft, why string) error {
	draft := d.DeepCopy()
	draft.Spec.Send, draft.Spec.SendGeneration = billingv1alpha1.InvoiceDraftSendManual, 0
	if err := r.client.Update(ctx, draft); err != nil {
		return fmt.Errorf("putting separate invoice %s back: %w", d.Name, err)
	}
	*d = *draft
	apimeta.SetStatusCondition(&d.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.InvoiceDraftConditionSent, Status: metav1.ConditionFalse, Reason: billingv1alpha1.InvoiceDraftReasonPutBack,
		Message: "It wasn't sent: " + why, ObservedGeneration: d.Generation,
	})
	if err := r.client.Status().Update(ctx, d); err != nil {
		return fmt.Errorf("updating separate invoice %s: %w", d.Name, err)
	}
	log.FromContext(ctx).Info("put a separate invoice back for staff to look at", "invoiceDraft", d.Name, "reason", why)
	return nil
}
