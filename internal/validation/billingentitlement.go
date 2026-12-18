// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// MaxNextOfferLeadTime is how far ahead an account's next Offer may apply
// from.
const MaxNextOfferLeadTime = 366 * 24 * time.Hour

// ValidateBillingEntitlementCreate validates a BillingEntitlement on creation.
func ValidateBillingEntitlementCreate(
	ctx context.Context,
	c client.Client,
	be *billingv1alpha1.BillingEntitlement,
	now time.Time,
) field.ErrorList {
	var allErrs field.ErrorList

	allErrs = append(allErrs, validateBillingEntitlementOfferRef(ctx, c, be)...)
	allErrs = append(allErrs, validateSingleBillingEntitlementPerAccount(ctx, c, be)...)
	allErrs = append(allErrs, validateInvoiceDay(0, be.Spec.InvoiceDay)...)
	allErrs = append(allErrs, validateNextOffer(ctx, c, nil, be, now)...)

	return allErrs
}

// ValidateBillingEntitlementUpdate validates a BillingEntitlement on update.
// Changing offerRef is allowed (staff switch); uniqueness and GA checks still apply.
func ValidateBillingEntitlementUpdate(
	ctx context.Context,
	c client.Client,
	oldBE, newBE *billingv1alpha1.BillingEntitlement,
	now time.Time,
) field.ErrorList {
	var allErrs field.ErrorList

	allErrs = append(allErrs, validateBillingEntitlementOfferRef(ctx, c, newBE)...)
	allErrs = append(allErrs, validateSingleBillingEntitlementPerAccount(ctx, c, newBE)...)
	allErrs = append(allErrs, validateInvoiceDay(oldBE.Spec.InvoiceDay, newBE.Spec.InvoiceDay)...)
	allErrs = append(allErrs, validateSwitching(oldBE, newBE, now)...)
	allErrs = append(allErrs, validateNextOffer(ctx, c, oldBE, newBE, now)...)

	return allErrs
}

// validateSwitching keeps an account's Offer as it is between billing
// switching it and its switch date. OpenMeter's subscription bills the
// account until the switch date as it was when it switched, and stops
// changing then, so a change in between would reach neither OpenMeter nor
// billing for the days before the switch date. An account billing has
// invoiced from the start has no such days.
func validateSwitching(oldBE, newBE *billingv1alpha1.BillingEntitlement, now time.Time) field.ErrorList {
	v, ok := oldBE.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
	if _, own := oldBE.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation]; !ok || own {
		return nil
	}
	switchDate, err := time.Parse(time.DateOnly, v)
	if err != nil || !now.Before(switchDate) {
		return nil
	}
	msg := fmt.Sprintf("the account switches to invoices billing builds on %s; change it from then", v)
	var errs field.ErrorList
	if oldBE.Spec.OfferRef.Name != newBE.Spec.OfferRef.Name {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "offerRef"), msg))
	}
	if next := newBE.Spec.NextOffer; next != nil && next.From.Time.Before(switchDate) && !apiequality.Semantic.DeepEqual(oldBE.Spec.NextOffer, next) {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "nextOffer", "from"), msg))
	}
	return errs
}

// validateNextOffer checks an account can move onto its nextOffer when it's
// due. It's left alone once set and not changed, so one that's since been
// retired doesn't block every other change. oldBE is nil on create.
func validateNextOffer(ctx context.Context, c client.Client, oldBE, be *billingv1alpha1.BillingEntitlement, now time.Time) field.ErrorList {
	next := be.Spec.NextOffer
	if next == nil || (oldBE != nil && apiequality.Semantic.DeepEqual(oldBE.Spec.NextOffer, next)) {
		return nil
	}
	fldPath := field.NewPath("spec", "nextOffer")
	allErrs := validateAssignableOffer(ctx, c, next.Name, fldPath.Child("name"))
	if next.Name == be.Spec.OfferRef.Name {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("name"), next.Name, "the account is on this offer already"))
	}

	fromPath := fldPath.Child("from")
	from := next.From.UTC()
	value := next.From.Format(time.RFC3339)
	today := now.UTC().Truncate(24 * time.Hour)
	switch {
	case !from.Equal(from.Truncate(24 * time.Hour)):
		allErrs = append(allErrs, field.Invalid(fromPath, value, "must be midnight UTC"))
	case from.After(now.Add(MaxNextOfferLeadTime)):
		allErrs = append(allErrs, field.Invalid(fromPath, value, "must be no more than a year ahead"))
	case from.Before(today):
		earliest, ok := earliestNextOffer(oldBE, now)
		if !ok {
			allErrs = append(allErrs, field.Invalid(fromPath, value, "must be today or later, until billing invoices the account"))
		} else if from.Before(earliest) {
			allErrs = append(allErrs, field.Invalid(fromPath, value, fmt.Sprintf(
				"must be %s or later: the account was invoiced for its usage before then, or was on another offer", formatDate(earliest))))
		}
	}
	return allErrs
}

// earliestNextOffer is the earliest day before today an account's next Offer
// can apply from: the start of the billing period that hasn't been invoiced,
// or the day its Offer now started applying, if that's later. An account
// billing doesn't invoice yet can't have one.
func earliestNextOffer(be *billingv1alpha1.BillingEntitlement, now time.Time) (time.Time, bool) {
	if be == nil || be.Status.InvoiceSchedule == nil || len(be.Status.Offers) == 0 {
		return time.Time{}, false
	}
	earliest := be.Status.InvoiceSchedule.PeriodStart.UTC()
	if v, err := time.Parse(time.DateOnly, be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]); err == nil {
		if _, own := be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation]; !own && now.Before(v) {
			return time.Time{}, false
		}
	}
	for _, o := range be.Status.Offers {
		// The day after a change made part way through one.
		day := o.From.UTC().Truncate(24 * time.Hour)
		if day.Before(o.From.Time) {
			day = day.AddDate(0, 0, 1)
		}
		if day.After(earliest) {
			earliest = day
		}
	}
	return earliest, true
}

func validateBillingEntitlementOfferRef(
	ctx context.Context,
	c client.Client,
	be *billingv1alpha1.BillingEntitlement,
) field.ErrorList {
	return validateAssignableOffer(ctx, c, be.Spec.OfferRef.Name, field.NewPath("spec", "offerRef", "name"))
}

// validateAssignableOffer checks an account can be billed on an Offer: it's
// published, with its rates.
func validateAssignableOffer(ctx context.Context, c client.Client, name string, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	if name == "" {
		allErrs = append(allErrs, field.Required(fldPath, "the offer's name is required"))
		return allErrs
	}

	var offer billingv1alpha1.Offer
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			allErrs = append(allErrs, field.NotFound(fldPath, name))
		} else {
			allErrs = append(allErrs, field.InternalError(fldPath, fmt.Errorf("reading offer: %w", err)))
		}
		return allErrs
	}

	if offer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		allErrs = append(allErrs, field.Invalid(
			fldPath,
			name,
			fmt.Sprintf("offer %q has launchStage %q; only GA Offers may be assigned", offer.Name, offer.Spec.LaunchStage),
		))
		return allErrs
	}

	if len(offer.Spec.ServicePricings) == 0 {
		allErrs = append(allErrs, field.Invalid(
			fldPath,
			name,
			fmt.Sprintf("offer %q is GA but has no servicePricings snapshot yet; wait for the Offer controller to publish rates", offer.Name),
		))
	}

	return allErrs
}

// validateSingleBillingEntitlementPerAccount enforces at most one non-deleting
// BillingEntitlement per billingAccountRef in the same namespace.
func validateSingleBillingEntitlementPerAccount(
	ctx context.Context,
	c client.Client,
	be *billingv1alpha1.BillingEntitlement,
) field.ErrorList {
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "billingAccountRef", "name")

	if be.Spec.BillingAccountRef.Name == "" {
		return allErrs
	}

	var list billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &list, client.InNamespace(be.Namespace)); err != nil {
		allErrs = append(allErrs, field.InternalError(fldPath,
			fmt.Errorf("listing billing entitlements: %w", err)))
		return allErrs
	}

	for i := range list.Items {
		existing := &list.Items[i]
		if existing.UID == be.UID {
			continue
		}
		if !existing.DeletionTimestamp.IsZero() {
			continue
		}
		if existing.Spec.BillingAccountRef.Name != be.Spec.BillingAccountRef.Name {
			continue
		}
		allErrs = append(allErrs, field.Forbidden(
			fldPath,
			fmt.Sprintf("billing account %q already has billing entitlement %q",
				be.Spec.BillingAccountRef.Name, existing.Name),
		))
		break
	}

	return allErrs
}

// formatDate formats t as "18 April 2029".
func formatDate(t time.Time) string {
	return t.UTC().Format("2 January 2006")
}
