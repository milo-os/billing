// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// PaymentMethodReconciler keeps the billing-service-owned state on a
// PaymentMethod consistent. It deliberately does not drive the provider
// flow — that is the provider controller's responsibility (e.g.
// stripe-provider watching for PaymentMethods whose paymentMethodClassRef
// it owns).
//
// Responsibilities:
//   - Set the initial Pending phase when an admitted resource has no
//     status yet.
//   - Surface a "RequiresProvider" condition if no provider controller
//     has taken ownership after the initial reconcile (informational
//     only — diagnostics).
//   - Update ObservedGeneration so consumers can tell when their spec
//     changes have been observed.
//   - Keep a PaymentMethodSetupLink for each Hosted payment method while
//     it waits for an instrument, for the provider to put the hosted
//     page's link on, and delete it once the payment method is Active or
//     Failed.
//   - Record PaymentMethodExpiringSoon and PaymentMethodExpired on Active
//     cards for the activity timeline. Billing does this rather than the
//     provider because the expiry is already on status, whichever
//     provider confirmed the card.
type PaymentMethodReconciler struct {
	client   client.Client
	recorder record.EventRecorder
	now      func() time.Time
}

// expiryNoticeAnnotation records the last card expiry event recorded for a
// PaymentMethod (PaymentMethodExpiringSoon or PaymentMethodExpired), so a
// requeue or restart doesn't record it again.
const expiryNoticeAnnotation = "billing.miloapis.com/expiry-notice"

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=paymentmethods,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=paymentmethods/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=paymentmethodclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=paymentmethodsetuplinks,verbs=get;list;watch;create;delete

func (r *PaymentMethodReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var pm billingv1alpha1.PaymentMethod
	if err := r.client.Get(ctx, req.NamespacedName, &pm); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Skip when the resource is being deleted — let the provider
	// finalizer drive cleanup.
	if !pm.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	if pm.Status.Phase == "" {
		base := pm.DeepCopy()
		pm.Status.Phase = billingv1alpha1.PaymentMethodPhasePending
		apimeta.SetStatusCondition(&pm.Status.Conditions, metav1.Condition{
			Type:               billingv1alpha1.PaymentMethodConditionInstrumentReady,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: pm.Generation,
			Reason:             "Pending",
			Message:            "Awaiting provider controller to take ownership.",
		})
		pm.Status.ObservedGeneration = pm.Generation
		if err := r.client.Status().Patch(ctx, &pm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to set initial Pending status: %w", err)
		}
		logger.Info("set initial Pending phase", "namespace", pm.Namespace, "name", pm.Name)
		return ctrl.Result{}, nil
	}

	// Mirror provider-driven phase onto the InstrumentReady condition so
	// downstream services only need to read a single signal.
	desired := metav1.Condition{
		Type:               billingv1alpha1.PaymentMethodConditionInstrumentReady,
		ObservedGeneration: pm.Generation,
	}
	switch pm.Status.Phase {
	case billingv1alpha1.PaymentMethodPhaseActive:
		desired.Status = metav1.ConditionTrue
		desired.Reason = "Active"
		desired.Message = "Payment method has been confirmed by the provider."
	case billingv1alpha1.PaymentMethodPhaseFailed:
		desired.Status = metav1.ConditionFalse
		desired.Reason = stringOr(pm.Status.FailureReason, "Failed")
		desired.Message = stringOr(pm.Status.FailureMessage, "Provider reported a setup failure.")
	default:
		desired.Status = metav1.ConditionFalse
		desired.Reason = string(pm.Status.Phase)
		desired.Message = "Provider has not yet confirmed the payment method."
	}

	if !conditionMatches(pm.Status.Conditions, desired) || pm.Status.ObservedGeneration != pm.Generation {
		base := pm.DeepCopy()
		apimeta.SetStatusCondition(&pm.Status.Conditions, desired)
		pm.Status.ObservedGeneration = pm.Generation
		if err := r.client.Status().Patch(ctx, &pm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to patch InstrumentReady condition: %w", err)
		}
	}

	if err := r.reconcileSetupLink(ctx, &pm); err != nil {
		return ctrl.Result{}, err
	}

	return r.reconcileCardExpiry(ctx, &pm)
}

// reconcileSetupLink keeps a Hosted payment method's PaymentMethodSetupLink
// while it waits for an instrument and deletes it afterwards. The link is
// named after the payment method and owned by it, so deleting the payment
// method deletes the link too.
func (r *PaymentMethodReconciler) reconcileSetupLink(ctx context.Context, pm *billingv1alpha1.PaymentMethod) error {
	if pm.Spec.Collection != billingv1alpha1.PaymentMethodCollectionHosted {
		return nil
	}
	link := &billingv1alpha1.PaymentMethodSetupLink{
		ObjectMeta: metav1.ObjectMeta{Name: pm.Name, Namespace: pm.Namespace},
	}

	if !setupLinkWanted(pm.Status.Phase) {
		if err := r.client.Delete(ctx, link); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete setup link: %w", err)
		}
		return nil
	}

	link.Spec.PaymentMethodRef = billingv1alpha1.PaymentMethodSetupLinkPaymentMethodRef{Name: pm.Name}
	if err := ctrl.SetControllerReference(pm, link, r.client.Scheme()); err != nil {
		return fmt.Errorf("failed to own setup link: %w", err)
	}
	if err := r.client.Create(ctx, link); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create setup link: %w", err)
	}
	return nil
}

// setupLinkWanted reports whether a Hosted payment method in this phase
// still needs its setup link: until the provider confirms an instrument or
// gives up.
func setupLinkWanted(phase billingv1alpha1.PaymentMethodPhase) bool {
	return phase != billingv1alpha1.PaymentMethodPhaseActive && phase != billingv1alpha1.PaymentMethodPhaseFailed
}

// reconcileCardExpiry records PaymentMethodExpiringSoon when an Active
// card's expiry month begins and PaymentMethodExpired once it has ended,
// each once, and requeues for the next of those boundaries.
func (r *PaymentMethodReconciler) reconcileCardExpiry(ctx context.Context, pm *billingv1alpha1.PaymentMethod) (ctrl.Result, error) {
	now := nowFrom(r.now)
	reason, next := cardExpiryNotice(pm, now)
	if reason != "" && pm.Annotations[expiryNoticeAnnotation] != reason {
		base := pm.DeepCopy()
		if pm.Annotations == nil {
			pm.Annotations = map[string]string{}
		}
		pm.Annotations[expiryNoticeAnnotation] = reason
		// The optimistic lock makes a concurrent reconcile that already
		// recorded this notice fail here instead of recording it again.
		if err := r.client.Patch(ctx, pm, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, fmt.Errorf("recording %s: %w", reason, err)
		}
		detail := cardEventDetail(pm)
		detail[billingv1alpha1.EventAnnotationBillingAccount] = pm.Spec.BillingAccountRef.Name
		message := "Card expires at the end of this month."
		if reason == billingv1alpha1.EventReasonPaymentMethodExpired {
			message = "Card has expired."
		}
		recordTimelineEvent(r.recorder, pm, detail, corev1.EventTypeWarning, reason, message)
	}
	return requeueAt(next, now), nil
}

// cardExpiryNotice returns the expiry event an Active card is due at now
// (PaymentMethodExpiringSoon from the first day of its expiry month,
// PaymentMethodExpired from the first day after it) and when the next one
// becomes due. Anything other than an Active card with details gets
// neither.
func cardExpiryNotice(pm *billingv1alpha1.PaymentMethod, now time.Time) (string, time.Time) {
	if pm.Status.Phase != billingv1alpha1.PaymentMethodPhaseActive ||
		pm.Status.Details == nil || pm.Status.Details.Card == nil {
		return "", time.Time{}
	}
	card := pm.Status.Details.Card
	if card.ExpiryYear <= 0 || card.ExpiryMonth < 1 || card.ExpiryMonth > 12 {
		return "", time.Time{}
	}
	expiryMonth := cardExpiryMonth(card)
	expired := expiryMonth.AddDate(0, 1, 0)
	switch {
	case !now.Before(expired):
		return billingv1alpha1.EventReasonPaymentMethodExpired, time.Time{}
	case !now.Before(expiryMonth):
		return billingv1alpha1.EventReasonPaymentMethodExpiringSoon, expired
	default:
		return "", expiryMonth
	}
}

func stringOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func conditionMatches(conds []metav1.Condition, target metav1.Condition) bool {
	c := apimeta.FindStatusCondition(conds, target.Type)
	if c == nil {
		return false
	}
	return c.Status == target.Status && c.Reason == target.Reason && c.Message == target.Message
}

// SetupWithManager wires the reconciler into the controller-runtime manager.
func (r *PaymentMethodReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.recorder = mgr.GetEventRecorderFor(eventRecorderName) //nolint:staticcheck // SA1019: the events/v1 recorder can't set annotations, which timeline events need.
	return ctrl.NewControllerManagedBy(mgr).
		Named("paymentmethod").
		For(&billingv1alpha1.PaymentMethod{}).
		Owns(&billingv1alpha1.PaymentMethodSetupLink{}).
		Complete(r)
}
