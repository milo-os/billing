// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// InvoiceDraftLabel names, on an Invoice billing sent, the InvoiceDraft it
// was sent from.
const InvoiceDraftLabel = "billing.miloapis.com/invoice-draft"

// InvoiceDraftHoldTooManyLines holds a draft with more lines than an
// Invoice takes.
const InvoiceDraftHoldTooManyLines = "TooManyLines"

// InvoiceSendReconciler sends invoice drafts. A separate invoice staff make
// is kept a Draft, with its total, until they send it (spec.send Now), and
// then frozen here; the invoice run freezes the upcoming one, and a separate
// one that bills services. Once a draft is frozen, or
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
//
// The Invoice names the account's credits it may use. The provider works
// out how much, so while one of the account's invoices might use a credit,
// the next isn't sent: it would be offered the same credit.
type InvoiceSendReconciler struct {
	client client.Client
	// live reads past the cache, which may not hold the last Invoice sent
	// yet.
	live client.Reader
	now  func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoices,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=creditgrants,verbs=get;list;watch

// Reconcile sends a draft that's ready to go.
func (r *InvoiceSendReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	var draft billingv1alpha1.InvoiceDraft
	if err := r.client.Get(ctx, req.NamespacedName, &draft); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !draft.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if err := r.prepareSeparateInvoice(ctx, &draft); err != nil {
		return ctrl.Result{}, err
	}
	if !readyToSend(&draft) {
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

	if n := len(draft.Spec.Lines); n > validation.MaxInvoiceLines {
		if draft.Status.Phase == billingv1alpha1.InvoiceDraftPhaseHeld && hasHold(&draft, InvoiceDraftHoldTooManyLines) {
			return ctrl.Result{}, nil
		}
		draft.Status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
		draft.Status.Holds = append(draft.Status.Holds, tooManyLines(n))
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
	credits, waitingFor, err := r.invoiceCredits(ctx, &draft)
	if err != nil {
		return ctrl.Result{}, err
	}
	if waitingFor != "" {
		return ctrl.Result{RequeueAfter: creditWaitRequeue}, r.waitForCredit(ctx, &draft, waitingFor)
	}
	invoice.Spec.Credits = credits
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
	apimeta.SetStatusCondition(&draft.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.InvoiceDraftConditionSent, Status: metav1.ConditionTrue, Reason: billingv1alpha1.InvoiceDraftReasonSent,
		Message: "Sent as invoice " + invoice.Name, ObservedGeneration: draft.Generation,
	})
	if err := r.client.Status().Update(ctx, &draft); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
	}
	log.FromContext(ctx).Info("sent an invoice", "invoiceDraft", draft.Name, "invoice", invoice.Name,
		"lines", len(invoice.Spec.Lines), "total", draft.Status.Total, "credits", len(invoice.Spec.Credits))
	return ctrl.Result{}, nil
}

// prepareSeparateInvoice keeps the status of a separate invoice staff are
// preparing, and freezes it once they send it. One that bills services is
// the invoice run's, which knows what they owe. The write fails if the draft
// changed since it was read, so what's frozen is what was sent.
func (r *InvoiceSendReconciler) prepareSeparateInvoice(ctx context.Context, d *billingv1alpha1.InvoiceDraft) error {
	if !validation.IsSeparateInvoice(d) || validation.BillsServicesNow(d) || (d.Status.Phase != "" && d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft) {
		return nil
	}
	status := d.Status.DeepCopy()
	status.Phase = billingv1alpha1.InvoiceDraftPhaseDraft
	if d.Spec.Send == billingv1alpha1.InvoiceDraftSendNow {
		status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
	}
	status.Total = draftTotal(d.Spec.Lines)
	status.ObservedGeneration = d.Generation
	if apiequality.Semantic.DeepEqual(*status, d.Status) {
		return nil
	}
	built := metav1.NewTime(nowFrom(r.now).UTC())
	status.BuiltAt = &built
	d.Status = *status
	if err := r.client.Status().Update(ctx, d); err != nil {
		return fmt.Errorf("updating invoice draft %s: %w", d.Name, err)
	}
	if status.Phase == billingv1alpha1.InvoiceDraftPhaseFrozen {
		log.FromContext(ctx).Info("froze a separate invoice to send", "invoiceDraft", d.Name,
			"billingAccount", d.Spec.BillingAccountRef.Name, "lines", len(d.Spec.Lines), "total", status.Total)
	}
	return nil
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

// tooManyLines is the hold of a draft with n lines, more than an invoice
// takes.
func tooManyLines(n int) billingv1alpha1.InvoiceDraftHold {
	return billingv1alpha1.InvoiceDraftHold{
		Check:   InvoiceDraftHoldTooManyLines,
		Message: fmt.Sprintf("it has %d lines; an invoice takes %d", n, validation.MaxInvoiceLines),
	}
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
// staff notes or who added them, owned by the billing account as a provider's invoices are.
func invoiceFromDraft(d *billingv1alpha1.InvoiceDraft, account *billingv1alpha1.BillingAccount) *billingv1alpha1.Invoice {
	lines := make([]billingv1alpha1.InvoiceLine, len(d.Spec.Lines))
	for i, l := range d.Spec.Lines {
		l.Note, l.AddedBy = "", ""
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
			DaysUntilDue:      d.Spec.DaysUntilDue,
			Lines:             lines,
		},
	}
}

// invoicePeriod is the period an Invoice sent from a draft covers, with an
// inclusive end as on a provider's invoices: from the invoice before it up
// to the draft's date for the account's invoice, whose usage it bills, or
// the month from that date for one that bills no usage; or from the first
// to the last day its lines are for, for a separate invoice.
func invoicePeriod(d *billingv1alpha1.InvoiceDraft) billingv1alpha1.InvoicePeriod {
	date := d.Spec.Date.UTC()
	if !validation.IsSeparateInvoice(d) {
		start := date.AddDate(0, -1, 0)
		if from := d.Status.PeriodStart; from != nil {
			start = from.UTC()
		}
		if !start.Before(date) {
			// The account's first invoice, for the month ahead.
			return billingv1alpha1.InvoicePeriod{Start: metav1.NewTime(date), End: metav1.NewTime(date.AddDate(0, 1, 0).Add(-time.Second))}
		}
		return billingv1alpha1.InvoicePeriod{
			Start: metav1.NewTime(start),
			End:   metav1.NewTime(date.Add(-time.Second)),
		}
	}
	var start, end time.Time
	for _, l := range d.Spec.Lines {
		if l.Period == nil {
			continue
		}
		if s := l.Period.Start.UTC(); start.IsZero() || s.Before(start) {
			start = s
		}
		if e := l.Period.End.UTC(); e.After(end) {
			end = e
		}
	}
	if start.IsZero() {
		return billingv1alpha1.InvoicePeriod{Start: metav1.NewTime(date), End: metav1.NewTime(date)}
	}
	return billingv1alpha1.InvoicePeriod{Start: metav1.NewTime(start), End: metav1.NewTime(end.Add(-time.Second))}
}

// SetupWithManager sets up the controller with the Manager.
func (r *InvoiceSendReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.live = mgr.GetAPIReader()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicesend").
		For(&billingv1alpha1.InvoiceDraft{}).
		// A draft waiting for credit goes once the invoice before it settles.
		Watches(&billingv1alpha1.Invoice{}, handler.EnqueueRequestsFromMapFunc(r.draftsWaitingForCredit)).
		// One at a time: two invoices sent at once would each be offered the
		// account's whole credit.
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Complete(r)
}
