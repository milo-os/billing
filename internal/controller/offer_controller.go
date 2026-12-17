// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// OfferReconciler reconciles an Offer object.
type OfferReconciler struct {
	client client.Client
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers/finalizers,verbs=update
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=servicepricings,verbs=get;list;watch

func (r *OfferReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, req.NamespacedName, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	newStatus := offer.Status.DeepCopy()
	if newStatus == nil {
		newStatus = &billingv1alpha1.OfferStatus{}
	}
	newStatus.ObservedGeneration = offer.Generation

	switch offer.Spec.LaunchStage {
	case billingv1alpha1.OfferLaunchStageDraft:
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: offer.Generation,
			Reason:             "OfferDraft",
			Message:            "Offer is in Draft launch stage and not yet published.",
		})
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypePublished,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: offer.Generation,
			Reason:             "OfferDraft",
			Message:            "Offer has not been published yet.",
		})

	case billingv1alpha1.OfferLaunchStageGA:
		if len(offer.Spec.ServicePricings) == 0 {
			snapshots, err := offerSnapshots(ctx, r.client, &offer)
			if err != nil {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "ServicePricingResolveFailed",
					Message:            err.Error(),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "SnapshotPending",
					Message:            "Waiting for ServicePricing snapshot before the Offer can be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}

			// Two pricings on one meter would bill the same usage
			// twice, so the Offer isn't published.
			if dups := validation.UsageMetersPricedTwice(snapshots); len(dups) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "MeterPricedTwice",
					Message:            meterPricedTwiceMessage(dups),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "MeterPricedTwice",
					Message:            "Offer prices a meter more than once and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}

			// Only fees have a quantity: a Usage pricing is charged
			// for what was used.
			if names := validation.UsagePricingsWithQuantity(snapshots); len(names) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "QuantityOnUsage",
					Message: "quantity is only allowed for OneTime and Recurring fees; set on Usage pricings: " +
						strings.Join(names, ", "),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "QuantityOnUsage",
					Message:            "Offer sets a quantity on a Usage pricing and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}

			// Only Recurring fees have a billing timing: a OneTime fee
			// is invoiced when it's charged and usage in arrears.
			if names := validation.PricingsWithBillingTimingNotRecurring(snapshots); len(names) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "BillingTimingNotRecurring",
					Message: "billingTiming is only allowed for Recurring fees; set on: " +
						strings.Join(names, ", "),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "BillingTimingNotRecurring",
					Message:            "Offer sets a billing timing on a pricing that isn't a Recurring fee and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}

			// Only Recurring fees run for a number of periods: a OneTime
			// fee is charged once, and a Usage pricing for what was used.
			if names := validation.PricingsWithPeriodsNotRecurring(snapshots); len(names) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "PeriodsNotRecurring",
					Message: "periods is only allowed for Recurring fees; set on: " +
						strings.Join(names, ", "),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "PeriodsNotRecurring",
					Message:            "Offer sets periods on a pricing that isn't a Recurring fee and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}
			// Only OneTime fees have a supply date: a Recurring fee's
			// period is the one it pays for, and usage's when it was used.
			if names := validation.PricingsWithServicePeriodNotOneTime(snapshots); len(names) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "ServicePeriodNotOneTime",
					Message: "servicePeriod is only allowed for OneTime fees; set on: " +
						strings.Join(names, ", "),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "ServicePeriodNotOneTime",
					Message:            "Offer sets a supply date on a pricing that isn't a OneTime fee and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}
			// Service dates fit only Recurring fees, and a child
			// service must be usage under a Recurring fee.
			if problems := validation.ServiceLineProblems(snapshots); len(problems) > 0 {
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypeReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "ServiceLineInvalid",
					Message:            strings.Join(problems, "; "),
				})
				apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
					Type:               ConditionTypePublished,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: offer.Generation,
					Reason:             "ServiceLineInvalid",
					Message:            "Offer has a service line that doesn't fit its pricing and can't be published.",
				})
				return r.updateStatusIfNeeded(ctx, &offer, newStatus)
			}
			offer.Spec.ServicePricings = snapshots
			if err := r.client.Update(ctx, &offer); err != nil {
				return ctrl.Result{}, fmt.Errorf("writing servicePricings snapshot: %w", err)
			}
			logger.Info("wrote Offer servicePricings snapshot", "count", len(snapshots))
			return ctrl.Result{}, nil
		}

		if missing := chargeTypesMissingFromSnapshot(&offer); len(missing) > 0 {
			apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
				Type:               ConditionTypeReady,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: offer.Generation,
				Reason:             "ChargeTypesIncomplete",
				Message:            fmt.Sprintf("chargeTypes is missing %v present in servicePricings snapshot", missing),
			})
			apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
				Type:               ConditionTypePublished,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: offer.Generation,
				Reason:             "ChargeTypesIncomplete",
				Message:            "Offer snapshot is present but chargeTypes does not cover all snapshotted charge types.",
			})
			return r.updateStatusIfNeeded(ctx, &offer, newStatus)
		}

		if newStatus.PublishedAt == nil {
			now := metav1.Now()
			newStatus.PublishedAt = &now
		}

		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: offer.Generation,
			Reason:             "OfferReady",
			Message:            "Offer is GA with a complete servicePricings snapshot.",
		})
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypePublished,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: offer.Generation,
			Reason:             "OfferPublished",
			Message:            "Offer has been published.",
		})

	default:
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: offer.Generation,
			Reason:             "UnknownLaunchStage",
			Message:            fmt.Sprintf("Unknown launchStage %q.", offer.Spec.LaunchStage),
		})
		apimeta.SetStatusCondition(&newStatus.Conditions, metav1.Condition{
			Type:               ConditionTypePublished,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: offer.Generation,
			Reason:             "UnknownLaunchStage",
			Message:            fmt.Sprintf("Unknown launchStage %q.", offer.Spec.LaunchStage),
		})
	}

	return r.updateStatusIfNeeded(ctx, &offer, newStatus)
}

// offerSnapshots is what an Offer's servicePricings are when it's published:
// each pricing it refers to, with the reference's terms.
func offerSnapshots(ctx context.Context, c client.Reader, offer *billingv1alpha1.Offer) ([]billingv1alpha1.ServicePricingSnapshot, error) {
	if len(offer.Spec.ServicePricingRefs) == 0 {
		return nil, fmt.Errorf("GA Offer has no servicePricingRefs to snapshot")
	}

	snapshots := make([]billingv1alpha1.ServicePricingSnapshot, 0, len(offer.Spec.ServicePricingRefs))
	for _, ref := range offer.Spec.ServicePricingRefs {
		key := validation.ServicePricingRefKey(ref)
		var sp billingv1alpha1.ServicePricing
		if err := c.Get(ctx, key, &sp); err != nil {
			return nil, fmt.Errorf("resolving servicePricingRef %s: %w", key, err)
		}
		var discount *billingv1alpha1.Discount
		if ref.Discount != nil {
			discount = ref.Discount.DeepCopy()
		} else if offer.Spec.Discount != nil {
			discount = offer.Spec.Discount.DeepCopy()
		}

		// Fees are charged quantity times, 1 unless the ref says. A
		// quantity on a Usage pricing is kept so publishing can refuse it.
		quantity := ref.Quantity
		if quantity == 0 && sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
			quantity = 1
		}
		// The timing is copied only when the ref sets it: a Recurring fee
		// without one is billed in advance (validation.SnapshotBillingTiming),
		// as providers that don't read billingTiming bill every fee, so a
		// snapshot never says InArrears for a fee already billed in advance.
		// A timing on any other pricing is kept so publishing can refuse it.
		timing := ref.BillingTiming
		snapshots = append(snapshots, billingv1alpha1.ServicePricingSnapshot{
			Name:          sp.Name,
			Location:      ref.Location,
			Discount:      discount,
			Quantity:      quantity,
			BillingTiming: timing,
			// Kept on any pricing so publishing can refuse it where it
			// isn't a Recurring fee.
			Periods: ref.Periods,
			// Kept on any pricing so publishing can refuse it where it
			// isn't a OneTime fee.
			ServicePeriod: ref.ServicePeriod.DeepCopy(),
			// The service fields are kept on any pricing so publishing
			// can refuse them where they don't fit its charge type.
			Key:                validation.ServiceKey(ref),
			StartsAt:           ref.StartsAt.DeepCopy(),
			BillingStartsAt:    ref.BillingStartsAt.DeepCopy(),
			EndsAt:             ref.EndsAt.DeepCopy(),
			AlignToInvoiceDate: ref.AlignToInvoiceDate,
			ParentKey:          ref.ParentKey,
			Spec:               snapshotSpec(sp.Spec),
		})
	}
	return snapshots, nil
}

// snapshotSpec is the copy of a pricing's spec an Offer keeps: all of it
// but its notes, which are for staff only, while customers can read their
// Offer.
func snapshotSpec(spec billingv1alpha1.ServicePricingSpec) billingv1alpha1.ServicePricingSpec {
	out := *spec.DeepCopy()
	out.Notes = ""
	return out
}

func meterPricedTwiceMessage(dups []validation.MeterPricedTwice) string {
	parts := make([]string, 0, len(dups))
	for _, d := range dups {
		parts = append(parts, fmt.Sprintf("meter %q by %s", d.Metric, strings.Join(d.Pricings, ", ")))
	}
	return "Each meter may be priced once per Offer; priced more than once: " + strings.Join(parts, "; ")
}

func chargeTypesMissingFromSnapshot(offer *billingv1alpha1.Offer) []billingv1alpha1.ChargeType {
	declared := make(map[billingv1alpha1.ChargeType]struct{}, len(offer.Spec.ChargeTypes))
	for _, ct := range offer.Spec.ChargeTypes {
		declared[ct] = struct{}{}
	}

	var missing []billingv1alpha1.ChargeType
	seen := make(map[billingv1alpha1.ChargeType]struct{})
	for _, snap := range offer.Spec.ServicePricings {
		ct := snap.Spec.ChargeType
		if ct == "" {
			continue
		}
		if _, ok := declared[ct]; ok {
			continue
		}
		if _, already := seen[ct]; already {
			continue
		}
		seen[ct] = struct{}{}
		missing = append(missing, ct)
	}
	return missing
}

func (r *OfferReconciler) updateStatusIfNeeded(ctx context.Context, offer *billingv1alpha1.Offer, newStatus *billingv1alpha1.OfferStatus) (ctrl.Result, error) {
	if offerStatusEqual(offer.Status, *newStatus) {
		return ctrl.Result{}, nil
	}
	offer.Status = *newStatus
	if err := r.client.Status().Update(ctx, offer); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update status: %w", err)
	}
	return ctrl.Result{}, nil
}

func offerStatusEqual(a, b billingv1alpha1.OfferStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration {
		return false
	}
	if (a.PublishedAt == nil) != (b.PublishedAt == nil) {
		return false
	}
	if a.PublishedAt != nil && b.PublishedAt != nil && !a.PublishedAt.Equal(b.PublishedAt) {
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
func (r *OfferReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("billing-offer").
		For(&billingv1alpha1.Offer{}).
		Complete(r)
}
