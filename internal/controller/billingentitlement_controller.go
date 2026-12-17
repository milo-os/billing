// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// BillingEntitlementReconciler reconciles a BillingEntitlement object.
type BillingEntitlementReconciler struct {
	client   client.Client
	recorder record.EventRecorder
	now      func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements/finalizers,verbs=update
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch

func (r *BillingEntitlementReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var be billingv1alpha1.BillingEntitlement
	if err := r.client.Get(ctx, req.NamespacedName, &be); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	newStatus := be.Status.DeepCopy()
	if newStatus == nil {
		newStatus = &billingv1alpha1.BillingEntitlementStatus{}
	}
	newStatus.ObservedGeneration = be.Generation

	var account billingv1alpha1.BillingAccount
	accountKey := types.NamespacedName{
		Namespace: be.Namespace,
		Name:      be.Spec.BillingAccountRef.Name,
	}
	accountErr := r.client.Get(ctx, accountKey, &account)

	var offer billingv1alpha1.Offer
	offerErr := r.client.Get(ctx, types.NamespacedName{Name: be.Spec.OfferRef.Name}, &offer)

	// Move the account onto the Offer its contract stops to, at the stop.
	// Everything that reads offerRef then follows the Offer the account is
	// billed on.
	var stopRequeue ctrl.Result
	if accountErr == nil {
		moved, result, err := r.reconcileContractStop(ctx, &be, &account)
		if err != nil {
			return ctrl.Result{}, err
		}
		if moved {
			// The patch changes the generation; the next reconcile sets
			// status against the new Offer.
			return ctrl.Result{}, nil
		}
		stopRequeue = result

		moved, nextRequeue, err := r.reconcileNextOffer(ctx, &be, newStatus)
		if err != nil {
			return ctrl.Result{}, err
		}
		if moved {
			return ctrl.Result{}, nil
		}
		if after := nextRequeue.RequeueAfter; after > 0 && (stopRequeue.RequeueAfter == 0 || after < stopRequeue.RequeueAfter) {
			stopRequeue = nextRequeue
		}
	}

	baReady := accountErr == nil && account.DeletionTimestamp.IsZero()
	offerAssignable := offerErr == nil && validation.OfferIsAssignable(&offer)

	switch {
	case accountErr != nil:
		reason := "BillingAccountNotFound"
		msg := fmt.Sprintf("BillingAccount %q was not found.", be.Spec.BillingAccountRef.Name)
		if !apierrors.IsNotFound(accountErr) {
			return ctrl.Result{}, fmt.Errorf("getting billing account: %w", accountErr)
		}
		setBEConditions(newStatus, be.Generation, false, reason, msg)

	case !baReady:
		setBEConditions(newStatus, be.Generation, false, "BillingAccountDeleting",
			fmt.Sprintf("BillingAccount %q is being deleted.", account.Name))

	case offerErr != nil:
		if !apierrors.IsNotFound(offerErr) {
			return ctrl.Result{}, fmt.Errorf("getting offer: %w", offerErr)
		}
		setBEConditions(newStatus, be.Generation, false, "OfferNotFound",
			fmt.Sprintf("Offer %q was not found.", be.Spec.OfferRef.Name))

	case offer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA:
		setBEConditions(newStatus, be.Generation, false, "OfferNotGA",
			fmt.Sprintf("Offer %q has launchStage %q; GA is required.", offer.Name, offer.Spec.LaunchStage))

	case !offerAssignable:
		setBEConditions(newStatus, be.Generation, false, "OfferSnapshotPending",
			fmt.Sprintf("Offer %q is GA but has no servicePricings snapshot yet.", offer.Name))

	default:
		recordOffer(newStatus, &be, nowFrom(r.now))
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: be.Generation,
			Reason:             "BillingEntitlementReady",
			Message:            fmt.Sprintf("BillingAccount %q is bound to published Offer %q.", account.Name, offer.Name),
		})
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               billingv1alpha1.BillingEntitlementConditionOfferAssigned,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: be.Generation,
			Reason:             "OfferAssigned",
			Message:            fmt.Sprintf("Offer %q is GA with a rate snapshot and assigned.", offer.Name),
		})
	}

	if billingEntitlementStatusEqual(be.Status, *newStatus) {
		return stopRequeue, nil
	}
	be.Status = *newStatus
	if err := r.client.Status().Update(ctx, &be); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update status: %w", err)
	}

	logger.Info("reconciled billing entitlement",
		"billingAccount", be.Spec.BillingAccountRef.Name,
		"offer", be.Spec.OfferRef.Name,
	)
	return stopRequeue, nil
}

// reconcileContractStop sets offerRef to the contract's offerAfterRef once
// a contract set to stop has stopped, and records when on the entitlement
// so it's done once. Before the stop, it returns a result that requeues for
// it. It reports whether it changed the entitlement.
func (r *BillingEntitlementReconciler) reconcileContractStop(
	ctx context.Context,
	be *billingv1alpha1.BillingEntitlement,
	account *billingv1alpha1.BillingAccount,
) (bool, ctrl.Result, error) {
	contract := be.Spec.Contract
	stop := validation.ContractStopDate(contract, validation.AccountInvoiceDay(account))
	if stop.IsZero() || contract.Term.OfferAfterRef == nil || !be.DeletionTimestamp.IsZero() {
		return false, ctrl.Result{}, nil
	}
	if _, done := be.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation]; done {
		return false, ctrl.Result{}, nil
	}
	now := nowFrom(r.now)
	if now.Before(stop) {
		return false, requeueAt(stop, now), nil
	}

	base := be.DeepCopy()
	if be.Annotations == nil {
		be.Annotations = map[string]string{}
	}
	be.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation] = billingv1alpha1.EventTime(stop)
	be.Spec.OfferRef = *contract.Term.OfferAfterRef.DeepCopy()
	if err := r.client.Patch(ctx, be, client.MergeFrom(base)); err != nil {
		offerName := contract.Term.OfferAfterRef.Name
		if !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
			return false, ctrl.Result{}, fmt.Errorf("moving the account onto offer %q at the contract's stop: %w", offerName, err)
		}
		// The webhook refused the Offer, typically because it was retired
		// or gained a one-time fee since the term was set to stop. Retrying
		// soon won't help: tell staff, who pick another Offer, and look
		// again in an hour. The account's ContractRenewalDue condition says
		// the same while it lasts.
		log.FromContext(ctx).Error(err, "contract stop refused", "offer", offerName)
		if r.recorder != nil {
			r.recorder.AnnotatedEventf(account, map[string]string{
				billingv1alpha1.EventAnnotationEndsAt: billingv1alpha1.EventTime(stop),
				billingv1alpha1.EventAnnotationOffer:  offerName,
			}, corev1.EventTypeWarning, billingv1alpha1.EventReasonContractStopBlocked,
				"The contract was due to stop on %s, but the account can't move onto offer %q: %s",
				formatEventDate(stop), offerName, err.Error())
		}
		return false, ctrl.Result{RequeueAfter: contractStopRecheck}, nil
	}
	log.FromContext(ctx).Info("contract stopped: moved the account onto its next offer",
		"billingAccount", be.Spec.BillingAccountRef.Name, "offer", be.Spec.OfferRef.Name, "stoppedAt", stop)
	return true, ctrl.Result{}, nil
}

// reconcileNextOffer moves the account onto its nextOffer once it's due: it
// sets offerRef to it, records when it applies from, and clears nextOffer,
// in one write. Before then, it returns a result that requeues for it. It
// reports whether it changed the entitlement.
func (r *BillingEntitlementReconciler) reconcileNextOffer(
	ctx context.Context,
	be *billingv1alpha1.BillingEntitlement,
	status *billingv1alpha1.BillingEntitlementStatus,
) (bool, ctrl.Result, error) {
	next := be.Spec.NextOffer
	now := nowFrom(r.now)
	if next == nil || !be.DeletionTimestamp.IsZero() {
		apimeta.RemoveStatusCondition(&status.Conditions, billingv1alpha1.BillingEntitlementConditionNextOffer)
		return false, ctrl.Result{}, nil
	}
	if now.Before(next.From.Time) {
		apimeta.RemoveStatusCondition(&status.Conditions, billingv1alpha1.BillingEntitlementConditionNextOffer)
		return false, requeueAt(next.From.Time, now), nil
	}

	moved := be.DeepCopy()
	if moved.Annotations == nil {
		moved.Annotations = map[string]string{}
	}
	moved.Annotations[billingv1alpha1.BillingEntitlementOfferAppliesFromAnnotation] =
		next.From.UTC().Format(time.RFC3339) + "/" + next.Name
	moved.Spec.OfferRef = billingv1alpha1.OfferReference{Name: next.Name}
	moved.Spec.NextOffer = nil
	if err := r.client.Patch(ctx, moved, client.MergeFromWithOptions(be, client.MergeFromWithOptimisticLock{})); err != nil {
		if !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
			return false, ctrl.Result{}, fmt.Errorf("moving the account onto offer %q: %w", next.Name, err)
		}
		// The webhook refused it, typically because the Offer was retired
		// since. Trying again soon won't help: say so for staff, who pick
		// another, and look again in an hour. The account stays on the
		// Offer it has.
		log.FromContext(ctx).Error(err, "next offer refused", "offer", next.Name)
		apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type:               billingv1alpha1.BillingEntitlementConditionNextOffer,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: be.Generation,
			Reason:             "Refused",
			Message: fmt.Sprintf("The account was due to move onto Offer %q on %s, and can't: %s",
				next.Name, formatEventDate(next.From.Time), err.Error()),
		})
		return false, ctrl.Result{RequeueAfter: contractStopRecheck}, nil
	}
	log.FromContext(ctx).Info("moved the account onto its next offer",
		"billingAccount", be.Spec.BillingAccountRef.Name, "offer", next.Name, "from", next.From.UTC())
	return true, ctrl.Result{}, nil
}

// offerAppliesFrom is when the entitlement's Offer applies from, when
// billing moved the account onto it as its nextOffer. Once the account has
// been on another Offer since and come back to it, it's out of date: it's
// before that one in status.offers.
func offerAppliesFrom(be *billingv1alpha1.BillingEntitlement) (time.Time, bool) {
	at, name, ok := strings.Cut(be.Annotations[billingv1alpha1.BillingEntitlementOfferAppliesFromAnnotation], "/")
	if !ok || name != be.Spec.OfferRef.Name {
		return time.Time{}, false
	}
	from, err := time.Parse(time.RFC3339, at)
	return from, err == nil
}

func setBEConditions(status *billingv1alpha1.BillingEntitlementStatus, generation int64, ready bool, reason, msg string) {
	readyStatus := metav1.ConditionFalse
	if ready {
		readyStatus = metav1.ConditionTrue
	}
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type:               ConditionTypeReady,
		Status:             readyStatus,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            msg,
	})
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type:               billingv1alpha1.BillingEntitlementConditionOfferAssigned,
		Status:             readyStatus,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            msg,
	})
}

// recordOffer adds the entitlement's Offer to status.offers when it isn't
// the last one there, from when it started applying:
//   - one the account was moved onto as its nextOffer, from the date that
//     gave;
//   - the first, from the contract's start, or when the entitlement was
//     made;
//   - one that came with a contract, from the contract's start, before or
//     after now;
//   - one a contract stopped onto, from the stop;
//   - any other change, from now, when staff made it.
//
// An Offer replaced before it started applying never applied, so the new
// one takes its place, from the same time.
func recordOffer(status *billingv1alpha1.BillingEntitlementStatus, be *billingv1alpha1.BillingEntitlement, now time.Time) {
	name := be.Spec.OfferRef.Name
	n := len(status.Offers)
	if n > 0 && status.Offers[n-1].Name == name {
		return
	}
	contract := be.Spec.Contract
	from := now
	applies, moved := offerAppliesFrom(be)
	if moved && n > 0 && applies.Before(status.Offers[n-1].From.Time) {
		// From an earlier time on this Offer: it's been on another since, and
		// staff have moved it back. nextOffer can't be from before the Offer
		// the account was on.
		moved = false
	}
	switch {
	case moved:
		from = applies
	case n == 0 && contract != nil:
		from = contract.StartsAt.Time
	case n == 0:
		from = be.CreationTimestamp.Time
	case contract != nil && contract.Term != nil && contract.Term.OfferAfterRef != nil && contract.Term.OfferAfterRef.Name == name:
		if stopped, err := time.Parse(time.RFC3339, be.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation]); err == nil {
			from = stopped
		}
	case contract != nil && status.Offers[n-1].From.Before(&contract.StartsAt):
		// The Offer before this one applied before the contract: this is
		// the contract's.
		from = contract.StartsAt.Time
	}
	if from.IsZero() {
		from = now
	}
	if n > 0 && !from.After(status.Offers[n-1].From.Time) {
		from = status.Offers[n-1].From.Time
		status.Offers = status.Offers[:n-1]
	}
	madeAt := metav1.NewTime(now.UTC())
	status.Offers = append(status.Offers, billingv1alpha1.OfferPeriod{Name: name, From: metav1.NewTime(from.UTC()), MadeAt: &madeAt})
}

func billingEntitlementStatusEqual(a, b billingv1alpha1.BillingEntitlementStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || !apiequality.Semantic.DeepEqual(a.Offers, b.Offers) {
		return false
	}
	if len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		ac, bc := a.Conditions[i], b.Conditions[i]
		if ac.Type != bc.Type || ac.Status != bc.Status ||
			ac.Reason != bc.Reason || ac.ObservedGeneration != bc.ObservedGeneration ||
			ac.Message != bc.Message {
			return false
		}
	}
	return true
}

// SetupWithManager sets up the controller with the Manager.
func (r *BillingEntitlementReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.recorder = mgr.GetEventRecorderFor(eventRecorderName) //nolint:staticcheck // SA1019: the events/v1 recorder can't set annotations, which timeline events need.
	return ctrl.NewControllerManagedBy(mgr).
		Named("billing-billingentitlement").
		For(&billingv1alpha1.BillingEntitlement{}).
		Watches(&billingv1alpha1.Offer{},
			handler.EnqueueRequestsFromMapFunc(r.mapOfferToBillingEntitlements),
		).
		Watches(&billingv1alpha1.BillingAccount{},
			handler.EnqueueRequestsFromMapFunc(r.mapBillingAccountToBillingEntitlements),
		).
		Complete(r)
}

func (r *BillingEntitlementReconciler) mapOfferToBillingEntitlements(ctx context.Context, obj client.Object) []reconcile.Request {
	offer, ok := obj.(*billingv1alpha1.Offer)
	if !ok {
		return nil
	}
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list,
		client.MatchingFields{BillingEntitlementOfferRefField: offer.Name},
	); err != nil {
		log.FromContext(ctx).Error(err, "listing BillingEntitlements for Offer", "offer", offer.Name)
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: list.Items[i].Namespace,
				Name:      list.Items[i].Name,
			},
		})
	}
	return reqs
}

func (r *BillingEntitlementReconciler) mapBillingAccountToBillingEntitlements(ctx context.Context, obj client.Object) []reconcile.Request {
	account, ok := obj.(*billingv1alpha1.BillingAccount)
	if !ok {
		return nil
	}
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list,
		client.InNamespace(account.Namespace),
		client.MatchingFields{BillingEntitlementBillingAccountRefField: account.Name},
	); err != nil {
		log.FromContext(ctx).Error(err, "listing BillingEntitlements for BillingAccount",
			"billingAccount", account.Name, "namespace", account.Namespace)
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: list.Items[i].Namespace,
				Name:      list.Items[i].Name,
			},
		})
	}
	return reqs
}
