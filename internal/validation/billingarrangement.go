// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"net/mail"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// ValidateBillingArrangementCreate validates a BillingArrangement on
// creation. now stands in for spec.startsAt when the defaulting webhook
// hasn't set it.
//
// c should be an uncached reader: the overlap check must see
// arrangements admitted moments ago, which a cache may not have yet.
func ValidateBillingArrangementCreate(
	ctx context.Context,
	c client.Reader,
	arr *billingv1alpha1.BillingArrangement,
	now time.Time,
) field.ErrorList {
	var allErrs field.ErrorList

	start := ArrangementStart(arr, now)
	account, errs := getReferencedBillingAccount(ctx, c, arr.Namespace, arr.Spec.BillingAccountRef.Name)
	allErrs = append(allErrs, errs...)
	contractStop, contractErrs := validateArrangementContract(ctx, c, arr, account, arr.Spec.EndsWithContract, now)
	allErrs = append(allErrs, contractErrs...)
	allErrs = append(allErrs, validateBillingArrangementSpec(arr, start, false, now)...)
	allErrs = append(allErrs, validateNoOverlappingArrangement(ctx, c, arr, start, contractStop)...)
	allErrs = append(allErrs, validateArrangementApplicationRef(ctx, c, arr)...)

	return allErrs
}

// validateArrangementContract returns the stop date of the account's
// contract, which terms tied to it end on. When tying is true (the terms are
// being tied to the contract, on create or update), it checks the account
// has a contract and it hasn't stopped: tying terms to a stopped contract
// would end them at once. account is nil when it couldn't be read, which
// is reported elsewhere.
func validateArrangementContract(
	ctx context.Context,
	c client.Reader,
	arr *billingv1alpha1.BillingArrangement,
	account *billingv1alpha1.BillingAccount,
	tying bool,
	now time.Time,
) (time.Time, field.ErrorList) {
	fldPath := field.NewPath("spec", "endsWithContract")
	stop, hasContract, err := accountContract(ctx, c, arr.Namespace, arr.Spec.BillingAccountRef.Name, account)
	switch {
	case err != nil:
		return time.Time{}, field.ErrorList{field.InternalError(fldPath, err)}
	case !tying:
		return stop, nil
	case !hasContract:
		return stop, field.ErrorList{field.Invalid(fldPath, true, fmt.Sprintf(
			"billing account %q has no contract for the terms to end with", arr.Spec.BillingAccountRef.Name))}
	case !stop.IsZero() && !now.Before(stop):
		return stop, field.ErrorList{field.Invalid(fldPath, true, fmt.Sprintf(
			"billing account %q's contract stopped on %s, so terms can't be tied to it", arr.Spec.BillingAccountRef.Name, formatDate(stop)))}
	}
	return stop, nil
}

// ValidateBillingArrangementUpdate validates a BillingArrangement on
// update. billingAccountRef, type and applicationRef immutability are
// enforced by CEL rules on the CRD and repeated here for defence in
// depth.
//
// Two allowances keep staff able to end terms, which keeps the record
// rather than deleting it:
//   - endsAt may be at or before startsAt when it isn't in the future,
//     so scheduled terms can be withdrawn before they start.
//   - an update that only narrows the window skips the overlap check, so
//     arrangements that already overlap (admitted before this rule, or in
//     a race) can still be ended or edited.
func ValidateBillingArrangementUpdate(
	ctx context.Context,
	c client.Reader,
	oldArr, newArr *billingv1alpha1.BillingArrangement,
	now time.Time,
) field.ErrorList {
	var allErrs field.ErrorList

	if oldArr.Spec.BillingAccountRef.Name != newArr.Spec.BillingAccountRef.Name {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec", "billingAccountRef"), "billingAccountRef is immutable"))
	}
	if oldArr.Spec.Type != newArr.Spec.Type {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec", "type"), "type is immutable; end this arrangement and create a new one"))
	}
	if applicationRefName(oldArr) != applicationRefName(newArr) {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec", "applicationRef"), "applicationRef is immutable"))
	}

	start := ArrangementStart(newArr, newArr.CreationTimestamp.Time)
	allErrs = append(allErrs, validateBillingArrangementSpec(newArr, start, true, now)...)

	// The contract's stop date depends on the account's invoice day. An
	// account that can't be read (say, being deleted) falls back to the
	// standard one, so terms can still be ended.
	account, _ := getReferencedBillingAccount(ctx, c, newArr.Namespace, newArr.Spec.BillingAccountRef.Name)
	tying := newArr.Spec.EndsWithContract && !oldArr.Spec.EndsWithContract
	contractStop, contractErrs := validateArrangementContract(ctx, c, newArr, account, tying, now)
	allErrs = append(allErrs, contractErrs...)

	oldStart := ArrangementStart(oldArr, oldArr.CreationTimestamp.Time)
	if !windowWithin(start, ArrangementEnd(newArr, contractStop), oldStart, ArrangementEnd(oldArr, contractStop)) {
		allErrs = append(allErrs, validateNoOverlappingArrangement(ctx, c, newArr, start, contractStop)...)
	}

	return allErrs
}

// ArrangementStart is when an arrangement takes effect: spec.startsAt,
// or fallback when it's unset (the creation time once stored).
func ArrangementStart(arr *billingv1alpha1.BillingArrangement, fallback time.Time) time.Time {
	if arr.Spec.StartsAt != nil {
		return arr.Spec.StartsAt.Time
	}
	return fallback
}

// ArrangementEnd returns when an arrangement stops applying, or nil when it
// has no end: spec.endsAt, or, for terms tied to the contract
// (spec.endsWithContract), the contract's stop date when that comes first.
// contractStop is the stop date of the account's contract, the zero time
// while it isn't set to stop (see AccountContractStop).
func ArrangementEnd(arr *billingv1alpha1.BillingArrangement, contractStop time.Time) *metav1.Time {
	end := arr.Spec.EndsAt
	if arr.Spec.EndsWithContract && !contractStop.IsZero() && (end == nil || contractStop.Before(end.Time)) {
		stop := metav1.NewTime(contractStop)
		return &stop
	}
	return end
}

// AccountContractStop returns the stop date of the contract on the
// account's BillingEntitlement, or the zero time when it has none or it
// isn't set to stop. Terms tied to the contract end then. account may be
// nil, for the standard invoice day.
func AccountContractStop(ctx context.Context, c client.Reader, namespace, accountName string,
	account *billingv1alpha1.BillingAccount) (time.Time, error) {
	stop, _, err := accountContract(ctx, c, namespace, accountName, account)
	return stop, err
}

// accountContract returns the stop date of the contract on the account's
// BillingEntitlement (see AccountContractStop), and whether it has a
// contract at all.
//
// It lists the namespace rather than using the billingAccountRef field
// index, so it works with an uncached reader; entitlements per
// organization are few.
func accountContract(ctx context.Context, c client.Reader, namespace, accountName string,
	account *billingv1alpha1.BillingAccount) (stop time.Time, hasContract bool, err error) {
	var list billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return time.Time{}, false, fmt.Errorf("listing billing entitlements: %w", err)
	}
	var accountUID types.UID
	if account != nil {
		accountUID = account.UID
	}
	for i := range list.Items {
		be := &list.Items[i]
		// Skip an entitlement left by a deleted account of the same name,
		// waiting for garbage collection.
		if be.DeletionTimestamp.IsZero() && be.Spec.BillingAccountRef.Name == accountName && be.Spec.Contract != nil &&
			!OwnedByOtherBillingAccount(be, accountUID) {
			return ContractStopDate(be.Spec.Contract, AccountInvoiceDay(account)), true, nil
		}
	}
	return time.Time{}, false, nil
}

// ArrangementPhaseAt computes an arrangement's phase at the given time.
// The window is half-open: active from startsAt up to, not including,
// its end (see ArrangementEnd). An end at or before startsAt (terms
// withdrawn before they started) is Ended from then on.
func ArrangementPhaseAt(arr *billingv1alpha1.BillingArrangement, contractStop, now time.Time) billingv1alpha1.BillingArrangementPhase {
	end := ArrangementEnd(arr, contractStop)
	switch {
	case end != nil && !now.Before(end.Time):
		return billingv1alpha1.BillingArrangementPhaseEnded
	case now.Before(ArrangementStart(arr, arr.CreationTimestamp.Time)):
		return billingv1alpha1.BillingArrangementPhaseScheduled
	default:
		return billingv1alpha1.BillingArrangementPhaseActive
	}
}

func validateBillingArrangementSpec(arr *billingv1alpha1.BillingArrangement, start time.Time, allowEnding bool, now time.Time) field.ErrorList {
	var allErrs field.ErrorList
	specPath := field.NewPath("spec")

	if end := arr.Spec.EndsAt; end != nil && !end.After(start) {
		withdrawing := allowEnding && !end.After(now)
		if !withdrawing {
			allErrs = append(allErrs, field.Invalid(
				specPath.Child("endsAt"), end.UTC().Format(time.RFC3339),
				"endsAt must be after startsAt; to withdraw terms before they start, set endsAt to the current time"))
		}
	}

	if arr.Spec.Type != billingv1alpha1.BillingArrangementTypeInvoice && arr.Spec.Invoice != nil {
		allErrs = append(allErrs, field.Forbidden(
			specPath.Child("invoice"), "invoice may only be set when type is Invoice"))
	}

	if inv := arr.Spec.Invoice; inv != nil {
		invPath := specPath.Child("invoice")
		if inv.CreditLimit != "" {
			if q, err := resource.ParseQuantity(inv.CreditLimit); err != nil || q.Sign() <= 0 {
				allErrs = append(allErrs, field.Invalid(
					invPath.Child("creditLimit"), inv.CreditLimit, "creditLimit must be a positive decimal amount"))
			}
		}
		if inv.AccountsPayableEmail != "" {
			allErrs = append(allErrs, validatePlainEmail(inv.AccountsPayableEmail, invPath.Child("accountsPayableEmail"))...)
		}
	}

	return allErrs
}

// getReferencedBillingAccount reads the BillingAccount a resource's
// spec.billingAccountRef names, reporting it missing, unreadable or
// being deleted. The account is returned only when it's usable.
func getReferencedBillingAccount(
	ctx context.Context,
	c client.Reader,
	namespace, name string,
) (*billingv1alpha1.BillingAccount, field.ErrorList) {
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "billingAccountRef", "name")

	if name == "" {
		return nil, append(allErrs, field.Required(fldPath, "billingAccountRef.name is required"))
	}

	var account billingv1alpha1.BillingAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &account); err != nil {
		if apierrors.IsNotFound(err) {
			allErrs = append(allErrs, field.NotFound(fldPath, name))
		} else {
			allErrs = append(allErrs, field.InternalError(fldPath, fmt.Errorf("reading billing account: %w", err)))
		}
		return nil, allErrs
	}
	if !account.DeletionTimestamp.IsZero() {
		return nil, append(allErrs, field.Forbidden(fldPath,
			fmt.Sprintf("billing account %q is being deleted", account.Name)))
	}
	return &account, nil
}

// validatePlainEmail rejects anything but a bare address, such as a
// display name ("Accounts <ap@example.com>") or a list.
func validatePlainEmail(email string, fldPath *field.Path) field.ErrorList {
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return field.ErrorList{field.Invalid(fldPath, email, "must be a plain email address")}
	}
	return nil
}

// validateNoOverlappingArrangement rejects an arrangement whose window
// overlaps another non-deleting arrangement for the same billing
// account, so at most one set of terms applies at any time.
//
// This lists the namespace rather than using the billingAccountRef
// field index, because the index lives in the cache and this must read
// through to the API server. Arrangements per organization are few.
//
// Terms tied to the contract run until it stops, so until it's set to stop
// they have no end, and nothing can be scheduled after them.
func validateNoOverlappingArrangement(
	ctx context.Context,
	c client.Reader,
	arr *billingv1alpha1.BillingArrangement,
	start time.Time,
	contractStop time.Time,
) field.ErrorList {
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "startsAt")

	end := ArrangementEnd(arr, contractStop)
	if arr.Spec.BillingAccountRef.Name == "" || windowEmpty(start, end) {
		return allErrs
	}

	var list billingv1alpha1.BillingArrangementList
	if err := c.List(ctx, &list, client.InNamespace(arr.Namespace)); err != nil {
		return append(allErrs, field.InternalError(fldPath, fmt.Errorf("listing billing arrangements: %w", err)))
	}

	for i := range list.Items {
		other := &list.Items[i]
		if other.UID == arr.UID || other.Name == arr.Name {
			continue
		}
		if !other.DeletionTimestamp.IsZero() {
			continue
		}
		if other.Spec.BillingAccountRef.Name != arr.Spec.BillingAccountRef.Name {
			continue
		}
		otherStart := ArrangementStart(other, other.CreationTimestamp.Time)
		otherEnd := ArrangementEnd(other, contractStop)
		if windowEmpty(otherStart, otherEnd) {
			continue
		}
		if windowsOverlap(start, end, otherStart, otherEnd) {
			allErrs = append(allErrs, field.Forbidden(fldPath,
				fmt.Sprintf("overlaps arrangement %q for billing account %q; end it before this one starts",
					other.Name, arr.Spec.BillingAccountRef.Name)))
			break
		}
	}
	return allErrs
}

// windowsOverlap reports whether two half-open windows [start, end)
// intersect. A nil end means the window never closes.
func windowsOverlap(aStart time.Time, aEnd *metav1.Time, bStart time.Time, bEnd *metav1.Time) bool {
	return startsBeforeEnd(aStart, bEnd) && startsBeforeEnd(bStart, aEnd)
}

// windowWithin reports whether window a lies inside window b.
func windowWithin(aStart time.Time, aEnd *metav1.Time, bStart time.Time, bEnd *metav1.Time) bool {
	if aStart.Before(bStart) {
		return false
	}
	return bEnd == nil || (aEnd != nil && !aEnd.After(bEnd.Time))
}

// windowEmpty reports whether a window never applies (terms withdrawn
// before they started).
func windowEmpty(start time.Time, end *metav1.Time) bool {
	return end != nil && !start.Before(end.Time)
}

func startsBeforeEnd(start time.Time, end *metav1.Time) bool {
	return end == nil || start.Before(end.Time)
}

func ValidateBillingArrangementDelete(
	ctx context.Context,
	c client.Reader,
	arr *billingv1alpha1.BillingArrangement,
	now time.Time,
) field.ErrorList {
	var contractStop time.Time
	if arr.Spec.EndsWithContract {
		account, _ := getReferencedBillingAccount(ctx, c, arr.Namespace, arr.Spec.BillingAccountRef.Name)
		stop, err := AccountContractStop(ctx, c, arr.Namespace, arr.Spec.BillingAccountRef.Name, account)
		if err != nil {
			return field.ErrorList{field.InternalError(field.NewPath("spec", "endsWithContract"), err)}
		}
		contractStop = stop
	}
	if ArrangementPhaseAt(arr, contractStop, now) != billingv1alpha1.BillingArrangementPhaseActive {
		return nil
	}
	torn, err := DeletedWithParent(ctx, c, arr, arr.Spec.BillingAccountRef.Name)
	if err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("metadata"), err)}
	}
	if torn {
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("spec", "endsAt"),
		"the payment terms are in force, so they can't be deleted: they're the record of how the account is billed. "+
			"End them by setting endsAt to now instead")}
}
