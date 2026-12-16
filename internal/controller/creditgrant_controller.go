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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
	"go.miloapis.com/billing/pkg/credits"
)

// CreditGrantReconciler keeps each credit's status: whether it's active,
// and what invoices have used of it. There's no separate ledger: every
// Invoice records the credit it used, and this adds them up.
type CreditGrantReconciler struct {
	client client.Client
	now    func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=creditgrants,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=creditgrants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoices,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch

// Reconcile works out one credit's status.
func (r *CreditGrantReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	var grant billingv1alpha1.CreditGrant
	if err := r.client.Get(ctx, req.NamespacedName, &grant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !grant.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	var invoices billingv1alpha1.InvoiceList
	if err := r.client.List(ctx, &invoices, client.InNamespace(grant.Namespace),
		client.MatchingFields{InvoiceBillingAccountRefField: grant.Spec.BillingAccountRef.Name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing invoices: %w", err)
	}
	ledger, err := ledgerOf(&grant, invoices.Items)
	if err != nil {
		return ctrl.Result{}, err
	}

	base := grant.DeepCopy()
	now := nowFrom(r.now)
	expiry := grantExpiry(&grant)
	s := &grant.Status
	s.ObservedGeneration = grant.Generation
	s.EffectiveAt = grant.CreationTimestamp.DeepCopy()
	s.ExpiresAt = nil
	if !expiry.IsZero() {
		at := metav1.NewTime(expiry)
		s.ExpiresAt = &at
	}
	s.Used = credits.Format(ledger.used)
	s.Remaining = credits.Format(ledger.left())

	var result ctrl.Result
	ready := metav1.Condition{
		Type: billingv1alpha1.CreditGrantConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: grant.Generation,
	}
	switch {
	case grant.Spec.Voided:
		s.Phase = billingv1alpha1.CreditGrantPhaseVoided
		s.Remaining = credits.Format(0)
		ready.Message = "The credit was voided. What invoices had used of it stays used."
	case !expiry.IsZero() && !now.Before(expiry):
		s.Phase = billingv1alpha1.CreditGrantPhaseExpired
		ready.Message = "The credit has expired"
		pending, err := r.invoiceStillToCome(ctx, &grant, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		if pending {
			ready.Message = "The credit has expired. What's left can pay for the invoice for the period it expired in."
		} else {
			s.Remaining = credits.Format(0)
		}
	default:
		s.Phase = billingv1alpha1.CreditGrantPhaseActive
		ready.Message = "The credit comes off the account's next invoice"
		if ledger.left() == 0 {
			ready.Message = "The credit has been used up"
		}
		if !expiry.IsZero() {
			result.RequeueAfter = expiry.Sub(now) + time.Second
		}
	}
	ready.Reason = string(s.Phase)
	apimeta.SetStatusCondition(&s.Conditions, ready)
	if apiequality.Semantic.DeepEqual(base.Status, grant.Status) {
		return result, nil
	}
	if err := r.client.Status().Update(ctx, &grant); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("updating credit grant %s: %w", grant.Name, err)
	}
	return result, nil
}

// invoiceStillToCome reports whether the account's monthly invoice for the
// period an expired grant was still good in hasn't been sent.
func (r *CreditGrantReconciler) invoiceStillToCome(ctx context.Context, g *billingv1alpha1.CreditGrant, now time.Time) (bool, error) {
	var drafts billingv1alpha1.InvoiceDraftList
	if err := r.client.List(ctx, &drafts, client.InNamespace(g.Namespace)); err != nil {
		return false, fmt.Errorf("listing invoice drafts: %w", err)
	}
	for i := range drafts.Items {
		d := &drafts.Items[i]
		if d.Spec.BillingAccountRef.Name != g.Spec.BillingAccountRef.Name || validation.IsSeparateInvoice(d) {
			continue
		}
		switch d.Status.Phase {
		case billingv1alpha1.InvoiceDraftPhaseSent, billingv1alpha1.InvoiceDraftPhaseSkipped:
		default:
			if paysFor(g, d, now) {
				return true, nil
			}
		}
	}
	return false, nil
}

// grantsOfAccount is the requests for every grant of the account an object
// belongs to.
func (r *CreditGrantReconciler) grantsOfAccount(accountOf func(client.Object) string) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		account := accountOf(obj)
		if account == "" {
			return nil
		}
		var grants billingv1alpha1.CreditGrantList
		if err := r.client.List(ctx, &grants, client.InNamespace(obj.GetNamespace())); err != nil {
			log.FromContext(ctx).Error(err, "listing an account's credit grants", "billingAccount", account)
			return nil
		}
		var out []reconcile.Request
		for _, g := range grants.Items {
			if g.Spec.BillingAccountRef.Name == account {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: g.Namespace, Name: g.Name}})
			}
		}
		return out
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *CreditGrantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("creditgrant").
		For(&billingv1alpha1.CreditGrant{}).
		Watches(&billingv1alpha1.Invoice{}, handler.EnqueueRequestsFromMapFunc(r.grantsOfAccount(func(obj client.Object) string {
			if inv, ok := obj.(*billingv1alpha1.Invoice); ok && len(inv.Spec.Credits) > 0 {
				return inv.Spec.BillingAccountRef.Name
			}
			return ""
		}))).
		Watches(&billingv1alpha1.InvoiceDraft{}, handler.EnqueueRequestsFromMapFunc(r.grantsOfAccount(func(obj client.Object) string {
			// Only once it's sent: that's when an expired credit is forfeited.
			d, ok := obj.(*billingv1alpha1.InvoiceDraft)
			if ok && (d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseSent || d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseSkipped) {
				return d.Spec.BillingAccountRef.Name
			}
			return ""
		}))).
		Complete(r)
}
