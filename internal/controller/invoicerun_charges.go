// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

const (
	// InvoiceDraftChargesAnnotation lists, by UID, the Charges whose lines
	// billing moved onto a draft. It's written with the lines, before the
	// charges are deleted, so a move that's interrupted never adds a charge
	// twice.
	InvoiceDraftChargesAnnotation = "billing.miloapis.com/moved-charges"

	// chargeReasonInvoicedByBilling is the reason openmeter-provider gives,
	// on a charge's Ready condition, when the charge would be invoiced after
	// its account's switch date: OpenMeter won't invoice it, so billing has
	// to.
	chargeReasonInvoicedByBilling = "InvoicedByBilling"
)

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=charges,verbs=get;list;watch;delete

// moveCharges turns the account's charges that OpenMeter won't invoice into
// staff lines, and deletes them: onto upcoming, for a charge due on the next
// invoice, or a separate invoice sent straight away for one invoiced now,
// together with its invoice group. One that can't be moved stays as it is,
// and doesn't stop the rest or the account's invoice.
func (r *InvoiceRunReconciler) moveCharges(ctx context.Context, account string, upcoming *billingv1alpha1.InvoiceDraft, drafts []billingv1alpha1.InvoiceDraft) error {
	var list billingv1alpha1.ChargeList
	if err := r.client.List(ctx, &list, client.InNamespace(upcoming.Namespace)); err != nil {
		return fmt.Errorf("listing charges: %w", err)
	}
	waiting := slices.DeleteFunc(list.Items, func(c billingv1alpha1.Charge) bool {
		return c.Spec.BillingAccountRef.Name != account || !billingInvoicesCharge(&c)
	})
	if len(waiting) == 0 {
		return nil
	}
	sort.Slice(waiting, func(i, j int) bool {
		a, b := &waiting[i], &waiting[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})

	moved := map[string]bool{}
	for _, d := range append(slices.Clone(drafts), *upcoming) {
		for _, uid := range movedCharges(&d) {
			moved[uid] = true
		}
	}
	now := map[string][]*billingv1alpha1.Charge{}
	for i := range waiting {
		c := &waiting[i]
		if c.Spec.Invoice == billingv1alpha1.ChargeInvoiceNow {
			key := "charge/" + c.Name
			if g := c.Spec.InvoiceGroup; g != nil {
				key = "group/" + g.Name
			}
			now[key] = append(now[key], c)
			continue
		}
		if !moved[string(c.UID)] {
			ok, err := r.moveToUpcoming(ctx, c, upcoming)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
		}
		if err := r.deleteMovedCharge(ctx, c, upcoming.Name); err != nil {
			return err
		}
	}
	for _, charges := range now {
		if err := r.moveToSeparateInvoice(ctx, account, charges); err != nil {
			return err
		}
	}
	return nil
}

// billingInvoicesCharge reports whether a charge is billing's to invoice:
// openmeter-provider says OpenMeter won't, and it isn't on an invoice there.
func billingInvoicesCharge(c *billingv1alpha1.Charge) bool {
	if !c.DeletionTimestamp.IsZero() || c.Status.Phase != billingv1alpha1.ChargePhasePending || validation.ChargeOnInvoice(c) {
		return false
	}
	ready := apimeta.FindStatusCondition(c.Status.Conditions, billingv1alpha1.ChargeConditionReady)
	return ready != nil && ready.Reason == chargeReasonInvoicedByBilling
}

// moveToUpcoming adds a charge's line to the account's upcoming invoice. It
// returns false when the line was refused.
func (r *InvoiceRunReconciler) moveToUpcoming(ctx context.Context, c *billingv1alpha1.Charge, upcoming *billingv1alpha1.InvoiceDraft) (bool, error) {
	line, err := chargeStaffLine(c)
	if err != nil {
		log.FromContext(ctx).Error(err, "a charge can't be moved onto the account's invoice", "charge", c.Name)
		return false, nil
	}
	changed := upcoming.DeepCopy()
	changed.Spec.Lines = append(changed.Spec.Lines, line)
	addMovedCharge(changed, c)
	if err := r.client.Update(ctx, changed); err != nil {
		if apierrors.IsInvalid(err) {
			log.FromContext(ctx).Error(err, "a charge can't be moved onto the account's invoice", "charge", c.Name)
			return false, nil
		}
		return false, fmt.Errorf("adding charge %s to invoice draft %s: %w", c.Name, upcoming.Name, err)
	}
	*upcoming = *changed
	return true, nil
}

// moveToSeparateInvoice puts charges that were to be invoiced now, one or a
// whole invoice group, on a separate invoice and sends it. The invoice is
// named after its first charge, so a move that's interrupted finds it.
func (r *InvoiceRunReconciler) moveToSeparateInvoice(ctx context.Context, account string, charges []*billingv1alpha1.Charge) error {
	first := charges[0]
	draft := &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: first.Namespace},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: account},
			Date:              metav1.NewTime(nowFrom(r.now).UTC().Truncate(24 * time.Hour)),
			Send:              billingv1alpha1.InvoiceDraftSendNow,
			DaysUntilDue:      first.Spec.DaysUntilDue,
		},
	}
	// Charges left over from a move that was interrupted are on an invoice
	// already, and only need deleting.
	var rest []*billingv1alpha1.Charge
	done, err := r.separateInvoicesByCharge(ctx, first.Namespace)
	if err != nil {
		return err
	}
	for _, c := range charges {
		if on, ok := done[string(c.UID)]; ok {
			if err := r.deleteMovedCharge(ctx, c, on); err != nil {
				return err
			}
			continue
		}
		rest = append(rest, c)
	}
	if len(rest) == 0 {
		return nil
	}
	// openmeter-provider lets a group's charges go only once they've all
	// been added, but reports each on its own.
	if g := first.Spec.InvoiceGroup; g != nil && int32(len(rest)) < g.Size {
		return nil
	}
	for _, c := range rest {
		line, err := chargeStaffLine(c)
		if err != nil {
			log.FromContext(ctx).Error(err, "a charge can't be moved onto a separate invoice", "charge", c.Name)
			return nil
		}
		draft.Spec.Lines = append(draft.Spec.Lines, line)
		addMovedCharge(draft, c)
	}
	draft.Name = "charge-" + string(rest[0].UID)
	if err := r.client.Create(ctx, draft); err != nil {
		if apierrors.IsInvalid(err) {
			log.FromContext(ctx).Error(err, "a charge can't be moved onto a separate invoice", "charge", rest[0].Name)
			return nil
		}
		return fmt.Errorf("creating invoice draft %s for charge %s: %w", draft.Name, rest[0].Name, err)
	}
	for _, c := range rest {
		if err := r.deleteMovedCharge(ctx, c, draft.Name); err != nil {
			return err
		}
	}
	return nil
}

// separateInvoicesByCharge is the separate invoice each moved charge is on,
// by the charge's UID.
func (r *InvoiceRunReconciler) separateInvoicesByCharge(ctx context.Context, namespace string) (map[string]string, error) {
	var list billingv1alpha1.InvoiceDraftList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing invoice drafts: %w", err)
	}
	out := map[string]string{}
	for i := range list.Items {
		for _, uid := range movedCharges(&list.Items[i]) {
			out[uid] = list.Items[i].Name
		}
	}
	return out, nil
}

// deleteMovedCharge deletes a charge whose line is on draft, only if it's
// still as it was when it was moved.
func (r *InvoiceRunReconciler) deleteMovedCharge(ctx context.Context, c *billingv1alpha1.Charge, draft string) error {
	if err := r.client.Delete(ctx, c, client.Preconditions{UID: &c.UID}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("deleting charge %s, moved to invoice draft %s: %w", c.Name, draft, err)
	}
	log.FromContext(ctx).Info("moved a charge onto an invoice billing sends", "charge", c.Name, "invoiceDraft", draft,
		"amountDue", c.Status.AmountDue)
	return nil
}

// movedCharges is the UIDs of the charges moved onto a draft.
func movedCharges(d *billingv1alpha1.InvoiceDraft) []string {
	if v := d.Annotations[InvoiceDraftChargesAnnotation]; v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

func addMovedCharge(d *billingv1alpha1.InvoiceDraft, c *billingv1alpha1.Charge) {
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[InvoiceDraftChargesAnnotation] = strings.Join(append(movedCharges(d), string(c.UID)), ",")
}

// chargeStaffLine is a charge as a staff line: what the customer was going
// to be charged, with its note and who added it.
func chargeStaffLine(c *billingv1alpha1.Charge) (billingv1alpha1.InvoiceLine, error) {
	line := billingv1alpha1.InvoiceLine{
		Source:          billingv1alpha1.InvoiceLineSourceStaff,
		Description:     c.Spec.Description,
		Quantity:        c.Spec.Quantity,
		UnitAmount:      c.Spec.UnitAmount,
		Unit:            c.Spec.PricingUnit,
		DiscountPercent: c.Spec.DiscountPercent,
		Note:            c.Spec.Note,
		AddedBy:         c.Annotations[billingv1alpha1.ChargeAddedByAnnotation],
	}
	if ref := c.Spec.ServicePricingRef; ref != nil {
		line.ServicePricing = ref.Name
	}
	if tax := c.Spec.Tax; tax != nil {
		line.TaxCode = tax.Code
		if !tax.IsTaxable() {
			line.TaxCode = billingv1alpha1.NontaxableTaxCode
		}
	}
	if c.Spec.ServicePeriod == nil {
		return line, fmt.Errorf("charge %s has no service period", c.Name)
	}
	start, err := time.Parse(validation.ChargeDateLayout, c.Spec.ServicePeriod.Start)
	if err != nil {
		return line, fmt.Errorf("charge %s: service period start: %w", c.Name, err)
	}
	last, err := time.Parse(validation.ChargeDateLayout, c.Spec.ServicePeriod.End)
	if err != nil {
		return line, fmt.Errorf("charge %s: service period end: %w", c.Name, err)
	}
	line.Period = &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(start), End: metav1.NewTime(last.AddDate(0, 0, 1))}
	if errs := validation.CompleteStaffLine(&line, nil, nil, time.Time{}, field.NewPath("line")); len(errs) > 0 {
		return line, fmt.Errorf("charge %s: %w", c.Name, errs.ToAggregate())
	}
	return line, nil
}

// mapChargeToEntitlement moves a charge once openmeter-provider says
// OpenMeter won't invoice it.
func (r *InvoiceRunReconciler) mapChargeToEntitlement(ctx context.Context, obj client.Object) []reconcile.Request {
	c, ok := obj.(*billingv1alpha1.Charge)
	if !ok || !billingInvoicesCharge(c) {
		return nil
	}
	return r.entitlementsOf(ctx, c.Namespace, c.Spec.BillingAccountRef.Name)
}
