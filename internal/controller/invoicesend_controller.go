// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// InvoiceDraftLabel names, on an Invoice billing sent, the InvoiceDraft it
// was sent from.
const InvoiceDraftLabel = "billing.miloapis.com/invoice-draft"

const (
	// MaxInvoiceLines is the most lines an Invoice has: the most a Stripe
	// invoice takes.
	MaxInvoiceLines = 250
	// InvoiceDraftHoldTooManyLines holds a draft with more lines than an
	// Invoice takes.
	InvoiceDraftHoldTooManyLines = "TooManyLines"
)

// InvoiceSendReconciler sends invoice drafts. Once a draft is frozen, or
// held and then released by staff, it creates the customer's Invoice from
// it, under the draft's name, with its lines and without staff notes, and
// marks the draft Sent. The invoicing provider writes the Invoice to
// Stripe and reports back on its status. A frozen draft with no lines is
// Skipped: there's nothing to invoice. One with more lines than a Stripe
// invoice takes is held, and stays held even if released: Stripe would
// refuse it, and there's no way yet to split it.
//
// Sending is safe to repeat: the Invoice has the draft's name, so a send
// that's retried finds the Invoice it made.
type InvoiceSendReconciler struct {
	client client.Client
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoices,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch

// Reconcile sends a draft that's ready to go.
func (r *InvoiceSendReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	var draft billingv1alpha1.InvoiceDraft
	if err := r.client.Get(ctx, req.NamespacedName, &draft); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !draft.DeletionTimestamp.IsZero() || !readyToSend(&draft) {
		return ctrl.Result{}, nil
	}

	if len(draft.Spec.Lines) == 0 {
		draft.Status.Phase = billingv1alpha1.InvoiceDraftPhaseSkipped
		if err := r.client.Status().Update(ctx, &draft); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
		}
		log.FromContext(ctx).Info("skipped an invoice with no lines", "invoiceDraft", draft.Name)
		return ctrl.Result{}, nil
	}

	if n := len(draft.Spec.Lines); n > MaxInvoiceLines {
		if draft.Status.Phase == billingv1alpha1.InvoiceDraftPhaseHeld && hasHold(&draft, InvoiceDraftHoldTooManyLines) {
			return ctrl.Result{}, nil
		}
		draft.Status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
		draft.Status.Holds = append(draft.Status.Holds, billingv1alpha1.InvoiceDraftHold{
			Check:   InvoiceDraftHoldTooManyLines,
			Message: fmt.Sprintf("it has %d lines; an invoice takes %d", n, MaxInvoiceLines),
		})
		if err := r.client.Status().Update(ctx, &draft); err != nil {
			return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
		}
		log.FromContext(ctx).Info("held an invoice with too many lines", "invoiceDraft", draft.Name, "lines", n)
		return ctrl.Result{}, nil
	}

	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: draft.Namespace, Name: draft.Spec.BillingAccountRef.Name}, &account); err != nil {
		return ctrl.Result{}, fmt.Errorf("reading billing account %s: %w", draft.Spec.BillingAccountRef.Name, err)
	}
	invoice := invoiceFromDraft(&draft, &account)
	if err := r.client.Create(ctx, invoice); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, fmt.Errorf("creating invoice %s: %w", invoice.Name, err)
		}
		var existing billingv1alpha1.Invoice
		if err := r.client.Get(ctx, client.ObjectKeyFromObject(invoice), &existing); err != nil {
			return ctrl.Result{}, fmt.Errorf("reading invoice %s: %w", invoice.Name, err)
		}
		if existing.Labels[InvoiceDraftLabel] != draft.Name {
			return ctrl.Result{}, fmt.Errorf("invoice %s already exists and wasn't sent from invoice draft %s", invoice.Name, draft.Name)
		}
	}

	draft.Status.Phase = billingv1alpha1.InvoiceDraftPhaseSent
	draft.Status.InvoiceRef = &billingv1alpha1.LocalInvoiceReference{Name: invoice.Name}
	if err := r.client.Status().Update(ctx, &draft); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
	}
	log.FromContext(ctx).Info("sent an invoice", "invoiceDraft", draft.Name, "invoice", invoice.Name,
		"lines", len(invoice.Spec.Lines), "total", draft.Status.Total)
	return ctrl.Result{}, nil
}

// readyToSend reports whether a draft is to be sent now: it's frozen, or
// it was held and staff released it.
func readyToSend(d *billingv1alpha1.InvoiceDraft) bool {
	switch d.Status.Phase {
	case billingv1alpha1.InvoiceDraftPhaseFrozen:
		return true
	case billingv1alpha1.InvoiceDraftPhaseHeld:
		return d.Spec.Release
	}
	return false
}

func hasHold(d *billingv1alpha1.InvoiceDraft, check string) bool {
	for _, h := range d.Status.Holds {
		if h.Check == check {
			return true
		}
	}
	return false
}

// invoiceFromDraft is the customer's Invoice for a draft: its lines without
// staff notes, owned by the billing account as a provider's invoices are.
func invoiceFromDraft(d *billingv1alpha1.InvoiceDraft, account *billingv1alpha1.BillingAccount) *billingv1alpha1.Invoice {
	lines := make([]billingv1alpha1.InvoiceLine, len(d.Spec.Lines))
	for i, l := range d.Spec.Lines {
		l.Note = ""
		lines[i] = l
	}
	return &billingv1alpha1.Invoice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: d.Namespace,
			Name:      d.Name,
			Labels: map[string]string{
				InvoiceRunAccountLabel: account.Name,
				InvoiceDraftLabel:      d.Name,
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion:         billingv1alpha1.GroupVersion.String(),
				Kind:               "BillingAccount",
				Name:               account.Name,
				UID:                account.UID,
				Controller:         ptr.To(false),
				BlockOwnerDeletion: ptr.To(false),
			}},
		},
		Spec: billingv1alpha1.InvoiceSpec{
			BillingAccountRef: d.Spec.BillingAccountRef,
			Period:            invoicePeriod(d),
			Lines:             lines,
		},
	}
}

// invoicePeriod is the period an Invoice sent from a draft covers, with an
// inclusive end as on a provider's invoices: the month up to the draft's
// date for the account's invoice, whose usage it bills, or just its date
// for a separate invoice sent straight away.
func invoicePeriod(d *billingv1alpha1.InvoiceDraft) billingv1alpha1.InvoicePeriod {
	date := d.Spec.Date.UTC()
	if d.Spec.Send == billingv1alpha1.InvoiceDraftSendNow {
		return billingv1alpha1.InvoicePeriod{Start: metav1.NewTime(date), End: metav1.NewTime(date)}
	}
	return billingv1alpha1.InvoicePeriod{
		Start: metav1.NewTime(date.AddDate(0, -1, 0)),
		End:   metav1.NewTime(date.Add(-time.Second)),
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *InvoiceSendReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicesend").
		For(&billingv1alpha1.InvoiceDraft{}).
		Complete(r)
}
