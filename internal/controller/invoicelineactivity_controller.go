// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// InvoiceLineActivityReconciler puts staff's changes to an invoice draft's
// lines on the billing account's timeline, for staff only. The webhook notes
// each change on the draft; this takes the notes off and then records them,
// so one is never recorded twice. If billing stops between the two, that
// event is lost: the draft still says who added each line.
type InvoiceLineActivityReconciler struct {
	client   client.Client
	recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch

// Reconcile records the line changes waiting on one draft.
func (r *InvoiceLineActivityReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	var draft billingv1alpha1.InvoiceDraft
	if err := r.client.Get(ctx, req.NamespacedName, &draft); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if draft.Annotations[validation.StaffLineChangesAnnotation] == "" {
		return ctrl.Result{}, nil
	}
	changes, err := validation.StaffLineChanges(&draft)
	if err != nil {
		// Not something the webhook wrote, and trying again won't help.
		log.FromContext(ctx).Error(err, "dropping line changes that can't be read", "invoiceDraft", draft.Name)
	}

	var account billingv1alpha1.BillingAccount
	err = r.client.Get(ctx, types.NamespacedName{Namespace: draft.Namespace, Name: draft.Spec.BillingAccountRef.Name}, &account)
	if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("reading billing account %s: %w", draft.Spec.BillingAccountRef.Name, err)
	}
	accountGone := err != nil

	// Only if the draft is as it was read: a change noted since would be
	// taken off without being recorded.
	base := draft.DeepCopy()
	delete(draft.Annotations, validation.StaffLineChangesAnnotation)
	if err := r.client.Patch(ctx, &draft, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if accountGone || r.recorder == nil {
		return ctrl.Result{}, nil
	}
	for n, c := range changes {
		detail := map[string]string{
			billingv1alpha1.EventAnnotationLine:     c.Description,
			billingv1alpha1.EventAnnotationCurrency: "USD",
		}
		if c.By != "" {
			detail[billingv1alpha1.EventAnnotationActor] = c.By
		}
		if c.Amount != "" {
			detail[billingv1alpha1.EventAnnotationAmount] = c.Amount
		}
		if !validation.IsSeparateInvoice(&draft) {
			detail[billingv1alpha1.EventAnnotationInvoiceDate] = billingv1alpha1.EventTime(draft.Spec.Date.Time)
		}
		// For staff only: no organization scope, so it reaches the platform
		// timeline and not the customer's.
		//
		// The message is different each time, or the recorder would count two
		// changes as one event seen twice, and lose the second's detail.
		r.recorder.AnnotatedEventf(&account, detail, corev1.EventTypeNormal, c.Reason,
			"Staff line %q on invoice draft %s (change %s.%d).", c.Description, draft.Name, base.ResourceVersion, n+1)
	}
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *InvoiceLineActivityReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.recorder = mgr.GetEventRecorderFor(eventRecorderName) //nolint:staticcheck // SA1019: the events/v1 recorder can't set annotations, which timeline events need.
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicelineactivity").
		For(&billingv1alpha1.InvoiceDraft{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			return obj.GetAnnotations()[validation.StaffLineChangesAnnotation] != ""
		}))).
		Complete(r)
}
