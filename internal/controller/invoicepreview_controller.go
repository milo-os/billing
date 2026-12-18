// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// InvoicePreviewReconciler answers the InvoiceRequest Previews of accounts
// billing invoices: the account's upcoming invoice, as the invoice run builds
// it, with any change of Offer asked about made. It writes nothing but the
// request. The invoicing provider then works out the tax and completes it.
//
// Other accounts' requests are the invoicing provider's.
type InvoicePreviewReconciler struct {
	// Run builds the invoices.
	Run *InvoiceRunReconciler

	client client.Client
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicerequests,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicerequests/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=servicepricings,verbs=get;list;watch

// previewReasonWaitingForTax is the Completed condition's reason while a
// preview has its lines and waits for the invoicing provider's tax.
const previewReasonWaitingForTax = "WaitingForTax"

// Reconcile works out one preview, once.
func (r *InvoicePreviewReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	var ir billingv1alpha1.InvoiceRequest
	if err := r.client.Get(ctx, req.NamespacedName, &ir); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ir.DeletionTimestamp.IsZero() || ir.Status.InvoiceDate != nil ||
		ir.Status.Phase == billingv1alpha1.InvoiceRequestPhaseSucceeded || ir.Status.Phase == billingv1alpha1.InvoiceRequestPhaseFailed {
		return ctrl.Result{}, nil
	}
	if ir.Spec.Mode != billingv1alpha1.InvoiceRequestModePreview {
		return ctrl.Result{}, r.fail(ctx, &ir, billingv1alpha1.InvoiceRequestReasonUnsupported, fmt.Sprintf(
			"%s isn't supported: billing invoices each account on its invoice date. To invoice something now, put it on a separate invoice", ir.Spec.Mode))
	}

	be, err := r.entitlement(ctx, ir.Namespace, ir.Spec.BillingAccountRef.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if be == nil || !apimeta.IsStatusConditionTrue(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun) {
		if ir.Spec.OfferChange != nil {
			return ctrl.Result{}, r.fail(ctx, &ir, billingv1alpha1.InvoiceRequestReasonUnsupported,
				"billing doesn't invoice this account yet, so there's no upcoming invoice to preview the offer on")
		}
		return ctrl.Result{}, r.finish(ctx, &ir, billingv1alpha1.InvoiceRequestPhaseSucceeded, billingv1alpha1.InvoiceRequestReasonNothingToInvoice,
			"billing doesn't invoice this account yet, so it has no upcoming invoice")
	}

	now := nowFrom(r.Run.now).UTC()
	change, problem, err := r.change(ctx, &ir, be, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	if problem != "" {
		return ctrl.Result{}, r.fail(ctx, &ir, billingv1alpha1.InvoiceRequestReasonFailed, problem)
	}
	inv, staff, retry, err := r.upcoming(ctx, be, now, change)
	if err != nil || retry > 0 {
		return ctrl.Result{RequeueAfter: retry}, err
	}

	date := metav1.NewTime(inv.date)
	ir.Status.InvoiceDate = &date
	ir.Status.InvoiceLines = append(inv.draftLines, staff...)
	ir.Status.CurrencyCode = "USD"
	ir.Status.Total = draftTotal(ir.Status.InvoiceLines)
	msg := fmt.Sprintf("The invoice of %s as it stands", inv.date.Format(time.DateOnly))
	if inv.usageErr != nil {
		msg += ", without its usage, which can't be priced right now"
	}
	log.FromContext(ctx).Info("previewed an invoice", "invoiceRequest", ir.Name, "lines", len(ir.Status.InvoiceLines), "total", ir.Status.Total)
	if len(ir.Status.InvoiceLines) == 0 {
		return ctrl.Result{}, r.finish(ctx, &ir, billingv1alpha1.InvoiceRequestPhaseSucceeded,
			billingv1alpha1.InvoiceRequestReasonNothingToInvoice, msg+": it has nothing on it, so it wouldn't be sent")
	}
	return ctrl.Result{}, r.setStatus(ctx, &ir, billingv1alpha1.InvoiceRequestPhasePending, metav1.ConditionFalse, previewReasonWaitingForTax, msg)
}

// upcoming builds the account's upcoming invoice with change made, and
// returns the staff lines on its draft too.
func (r *InvoicePreviewReconciler) upcoming(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time, change *invoicerun.OfferAt) (
	inv *builtInvoice, staff []billingv1alpha1.InvoiceLine, retry time.Duration, err error) {
	start := accountStart{}
	if start.since, start.own, err = invoicedSince(be); err != nil {
		return nil, nil, 0, err
	}
	switchDate := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
	if start.first, err = time.Parse(time.DateOnly, switchDate); err != nil {
		return nil, nil, 0, fmt.Errorf("reading the account's switch date %q: %w", switchDate, err)
	}
	drafts, separate, err := r.Run.drafts(ctx, be.Namespace, be.Spec.BillingAccountRef.Name)
	if err != nil {
		return nil, nil, 0, err
	}
	run, retry, err := r.Run.accountRun(ctx, be, now, start, separate, change)
	if err != nil || retry > 0 {
		return nil, nil, retry, err
	}
	if inv, err = r.Run.build(ctx, run, drafts, nextInvoiceDate(drafts, start.first, int(be.Spec.InvoiceDay), now)); err != nil {
		return nil, nil, 0, err
	}
	if draft := upcomingDraft(drafts); draft != nil {
		for _, l := range draft.Spec.Lines {
			if !validation.IsBillingLine(l) {
				staff = append(staff, l)
			}
		}
	}
	return inv, staff, 0, nil
}

// change is the move onto another Offer the request asks about, nil when it
// asks about none, or what's wrong with it.
func (r *InvoicePreviewReconciler) change(ctx context.Context, ir *billingv1alpha1.InvoiceRequest, be *billingv1alpha1.BillingEntitlement, now time.Time) (
	change *invoicerun.OfferAt, problem string, err error) {
	if ir.Spec.OfferChange == nil {
		return nil, "", nil
	}
	name := ir.Spec.OfferChange.OfferRef.Name
	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Sprintf("Offer %q not found", name), nil
		}
		return nil, "", fmt.Errorf("reading offer %s: %w", name, err)
	}
	// Another customer's Offer has their prices on it.
	if account := offer.Labels[billingv1alpha1.ContractBillingAccountLabel]; account != "" && account != ir.Spec.BillingAccountRef.Name {
		return nil, fmt.Sprintf("Offer %q is another billing account's", name), nil
	}
	if len(offer.Spec.ServicePricings) == 0 {
		snapshots, err := offerSnapshots(ctx, r.client, &offer)
		if err != nil {
			return nil, fmt.Sprintf("the offer's prices can't be read: %v", err), nil
		}
		offer.Spec.ServicePricings = snapshots
	}
	from := now
	if at := ir.Spec.OfferChange.From; at != nil {
		from = at.UTC()
	}
	if last := be.Status.Offers[len(be.Status.Offers)-1]; !last.From.Time.Before(from) {
		return nil, fmt.Sprintf("the account was on another offer until %s, so this one can't apply from before then", last.From.UTC().Format(time.DateOnly)), nil
	}
	// A change of Offer is made when it applies, or now when that's gone by.
	madeAt := from
	if now.After(madeAt) {
		madeAt = now
	}
	return &invoicerun.OfferAt{Offer: &offer, From: from, MadeAt: madeAt}, "", nil
}

// entitlement is the account's BillingEntitlement, once it has been on an
// Offer.
func (r *InvoicePreviewReconciler) entitlement(ctx context.Context, namespace, account string) (*billingv1alpha1.BillingEntitlement, error) {
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace),
		client.MatchingFields{BillingEntitlementBillingAccountRefField: account}); err != nil {
		return nil, fmt.Errorf("listing billing entitlements: %w", err)
	}
	for i := range list.Items {
		if be := &list.Items[i]; be.DeletionTimestamp.IsZero() && len(be.Status.Offers) > 0 {
			return be, nil
		}
	}
	return nil, nil
}

func (r *InvoicePreviewReconciler) fail(ctx context.Context, ir *billingv1alpha1.InvoiceRequest, reason, msg string) error {
	return r.finish(ctx, ir, billingv1alpha1.InvoiceRequestPhaseFailed, reason, msg)
}

func (r *InvoicePreviewReconciler) finish(ctx context.Context, ir *billingv1alpha1.InvoiceRequest, phase billingv1alpha1.InvoiceRequestPhase, reason, msg string) error {
	at := metav1.NewTime(nowFrom(r.Run.now))
	ir.Status.CompletedAt = &at
	return r.setStatus(ctx, ir, phase, metav1.ConditionTrue, reason, msg)
}

func (r *InvoicePreviewReconciler) setStatus(ctx context.Context, ir *billingv1alpha1.InvoiceRequest, phase billingv1alpha1.InvoiceRequestPhase,
	completed metav1.ConditionStatus, reason, msg string) error {
	ir.Status.Phase, ir.Status.ObservedGeneration = phase, ir.Generation
	apimeta.SetStatusCondition(&ir.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.InvoiceRequestConditionCompleted, Status: completed, Reason: reason, Message: msg, ObservedGeneration: ir.Generation,
	})
	if err := r.client.Status().Update(ctx, ir); err != nil {
		return fmt.Errorf("updating InvoiceRequest %s: %w", ir.Name, err)
	}
	return nil
}

// SetupWithManager wires the reconciler, after Run's.
func (r *InvoicePreviewReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicepreview").
		For(&billingv1alpha1.InvoiceRequest{}).
		Complete(r)
}
