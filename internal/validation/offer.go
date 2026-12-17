// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// OfferUpdateOptions carries admission context for Offer update validation.
type OfferUpdateOptions struct {
	// AllowSnapshotWrite permits the one-time empty→populated servicePricings
	// fill. Set when the caller holds billing.miloapis.com/offers.writeSnapshot
	// (verified via SubjectAccessReview in the Offer webhook).
	AllowSnapshotWrite bool
}

// OfferSnapshotWriteVerb is the IAM verb for populating spec.servicePricings on publish.
const OfferSnapshotWriteVerb = "writeSnapshot"

// ValidateOfferCreate validates an Offer on creation.
// servicePricings must be empty: the Offer reconciler owns the snapshot.
func ValidateOfferCreate(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList

	allErrs = append(allErrs, validateOfferChargeTypes(offer)...)
	allErrs = append(allErrs, validateOfferClientSnapshotEmpty(offer)...)
	allErrs = append(allErrs, validateOfferGAHasRefs(offer)...)
	allErrs = append(allErrs, validateOfferDiscounts(offer)...)
	allErrs = append(allErrs, validateOfferSignupCredit(offer)...)
	allErrs = append(allErrs, validateFeeServicePeriods(offer.Spec.ServicePricingRefs, field.NewPath("spec", "servicePricingRefs"))...)
	allErrs = append(allErrs, validateServiceLines(offer.Spec.ServicePricingRefs, field.NewPath("spec", "servicePricingRefs"))...)

	return allErrs
}

// ValidateOfferUpdate validates an Offer on update.
func ValidateOfferUpdate(oldOffer, newOffer *billingv1alpha1.Offer, opts OfferUpdateOptions) field.ErrorList {
	var allErrs field.ErrorList

	allErrs = append(allErrs, validateOfferChargeTypes(newOffer)...)
	allErrs = append(allErrs, validateOfferChargeTypesCoverSnapshot(newOffer)...)
	allErrs = append(allErrs, validateOfferSnapshotMetersPricedOnce(newOffer)...)
	allErrs = append(allErrs, validateOfferGAHasRefs(newOffer)...)
	allErrs = append(allErrs, validateOfferDiscounts(newOffer)...)
	allErrs = append(allErrs, validateOfferSignupCredit(newOffer)...)
	allErrs = append(allErrs, validateFeeServicePeriods(newOffer.Spec.ServicePricingRefs, field.NewPath("spec", "servicePricingRefs"))...)
	allErrs = append(allErrs, validateServiceLines(newOffer.Spec.ServicePricingRefs, field.NewPath("spec", "servicePricingRefs"))...)
	allErrs = append(allErrs, validateOfferGAImmutability(oldOffer, newOffer, opts)...)

	return allErrs
}

// ValidateOfferServicePricingRefs resolves an Offer's servicePricingRefs,
// checks each line fits its pricing, including where it's supplied, and
// rejects two Usage pricings on the same meter, which would bill the
// same usage twice. locationClasses are the LocationClasses billing sells
// from. A ref that doesn't resolve is left to the Offer
// controller, which reports it on publish.
func ValidateOfferServicePricingRefs(
	ctx context.Context,
	c client.Client,
	offer *billingv1alpha1.Offer,
	locationClasses []string,
) field.ErrorList {
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "servicePricingRefs")

	pricings := make([]billingv1alpha1.ServicePricingSnapshot, 0, len(offer.Spec.ServicePricingRefs))
	chargeTypes := make(map[string]billingv1alpha1.ChargeType, len(offer.Spec.ServicePricingRefs))
	for i, ref := range offer.Spec.ServicePricingRefs {
		var sp billingv1alpha1.ServicePricing
		if err := c.Get(ctx, ServicePricingRefKey(ref), &sp); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return append(allErrs, field.InternalError(fldPath.Index(i), fmt.Errorf("reading ServicePricing: %w", err)))
		}
		if ref.Quantity > 0 && sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage {
			allErrs = append(allErrs, field.Invalid(
				fldPath.Index(i).Child("quantity"),
				ref.Quantity,
				quantityOnUsageMessage,
			))
		}
		if ref.BillingTiming != "" && sp.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Invalid(
				fldPath.Index(i).Child("billingTiming"),
				ref.BillingTiming,
				billingTimingNotRecurringMessage,
			))
		}
		if ref.Periods > 0 && sp.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Invalid(
				fldPath.Index(i).Child("periods"),
				ref.Periods,
				periodsNotRecurringMessage,
			))
		}
		if ref.ServicePeriod != nil && sp.Spec.ChargeType != billingv1alpha1.ChargeTypeOneTime {
			allErrs = append(allErrs, field.Invalid(
				fldPath.Index(i).Child("servicePeriod"),
				*ref.ServicePeriod,
				servicePeriodNotOneTimeMessage,
			))
		}
		allErrs = append(allErrs, validateLineLocation(ctx, c, ref, &sp.Spec, locationClasses, fldPath.Index(i).Child("location"))...)
		pricings = append(pricings, billingv1alpha1.ServicePricingSnapshot{Name: sp.Name, Spec: sp.Spec})
		chargeTypes[ServiceKey(ref)] = sp.Spec.ChargeType
	}
	allErrs = append(allErrs, validateServiceLineChargeTypes(offer.Spec.ServicePricingRefs, chargeTypes, fldPath)...)

	for _, dup := range UsageMetersPricedTwice(pricings) {
		allErrs = append(allErrs, field.Invalid(
			fldPath,
			dup.Pricings,
			fmt.Sprintf("an Offer may price meter %q only once", dup.Metric),
		))
	}
	return allErrs
}

// validateLineLocation checks where an Offer line is supplied: one of the
// places its pricing is sold at, or, when the pricing doesn't say, anywhere
// billing sells from.
func validateLineLocation(ctx context.Context, c client.Reader, ref billingv1alpha1.ServicePricingRef,
	spec *billingv1alpha1.ServicePricingSpec, locationClasses []string, fldPath *field.Path) field.ErrorList {
	switch {
	case ref.Location == "" && len(spec.Locations) == 0:
		return nil
	case ref.Location == "":
		return field.ErrorList{field.Required(fldPath, fmt.Sprintf("%s is sold at %s; say which", ref.Name, locationNames(spec.Locations)))}
	case spec.ChargeType == billingv1alpha1.ChargeTypeUsage:
		return field.ErrorList{field.Forbidden(fldPath, "only a OneTime or Recurring fee is at a location; usage is priced by its meter's dimensions")}
	case len(spec.Locations) > 0 && !slices.ContainsFunc(spec.Locations, func(l billingv1alpha1.PricingLocation) bool { return l.Name == ref.Location }):
		return field.ErrorList{field.Invalid(fldPath, ref.Location, fmt.Sprintf("%s isn't sold there; it's sold at %s", ref.Name, locationNames(spec.Locations)))}
	}
	return validateSellLocation(ctx, c, locationClasses, ref.Location, fldPath)
}

const quantityOnUsageMessage = "quantity is only allowed for OneTime and Recurring fees; " +
	"a Usage pricing is charged for what was used"

const billingTimingNotRecurringMessage = "billingTiming is only allowed for Recurring fees; " +
	"a OneTime fee is invoiced when it's charged and usage at the end of the period"

// SnapshotBillingTiming returns when a Recurring fee in a snapshot is
// invoiced: the snapshot's billingTiming, or InAdvance for a snapshot taken
// before it existed, which providers billed in advance. Empty for OneTime
// and Usage pricings.
func SnapshotBillingTiming(sp billingv1alpha1.ServicePricingSnapshot) billingv1alpha1.BillingTiming {
	if sp.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
		return ""
	}
	if sp.BillingTiming != "" {
		return sp.BillingTiming
	}
	return billingv1alpha1.BillingTimingInAdvance
}

// PricingsWithBillingTimingNotRecurring returns the names of OneTime and
// Usage pricings that carry a billingTiming, which only Recurring fees may.
func PricingsWithBillingTimingNotRecurring(pricings []billingv1alpha1.ServicePricingSnapshot) []string {
	var names []string
	for _, p := range pricings {
		if p.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring && p.BillingTiming != "" {
			names = append(names, p.Name)
		}
	}
	return names
}

const servicePeriodNotOneTimeMessage = "servicePeriod is only allowed for OneTime fees; " +
	"a Recurring fee's period is the one it pays for, and a Usage pricing's when it was used"

// PricingsWithServicePeriodNotOneTime returns the names of pricings other
// than OneTime fees that carry a supply date, which only OneTime fees may.
func PricingsWithServicePeriodNotOneTime(pricings []billingv1alpha1.ServicePricingSnapshot) []string {
	var names []string
	for _, p := range pricings {
		if p.Spec.ChargeType != billingv1alpha1.ChargeTypeOneTime && p.ServicePeriod != nil {
			names = append(names, p.Name)
		}
	}
	return names
}

// validateFeeServicePeriods checks each fee's supply date: real dates, the
// end on or after the start, and no longer than a charge's may be. Unlike a
// charge's, it isn't checked against today: an Offer is checked again on
// later updates, long after its fees' dates.
func validateFeeServicePeriods(refs []billingv1alpha1.ServicePricingRef, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	for i, ref := range refs {
		allErrs = append(allErrs, validateServicePeriodShape(ref.ServicePeriod, fldPath.Index(i).Child("servicePeriod"))...)
	}
	return allErrs
}

// validateServicePeriodShape checks a period that may be unset: real
// dates, the end on or after the start, and at most
// servicePeriodMaxYearsLong years.
func validateServicePeriodShape(period *billingv1alpha1.ServicePeriod, fldPath *field.Path) field.ErrorList {
	if period == nil {
		return nil
	}
	var allErrs field.ErrorList
	start, err := time.Parse(serviceDateLayout, period.Start)
	if err != nil {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("start"), period.Start, "must be a date, YYYY-MM-DD"))
	}
	end, err2 := time.Parse(serviceDateLayout, period.End)
	if err2 != nil {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("end"), period.End, "must be a date, YYYY-MM-DD"))
	}
	if err != nil || err2 != nil {
		return allErrs
	}
	switch {
	case end.Before(start):
		allErrs = append(allErrs, field.Invalid(fldPath.Child("end"), period.End, "the supply date can't end before it starts"))
	case end.After(start.AddDate(servicePeriodMaxYearsLong, 0, 0)):
		allErrs = append(allErrs, field.Invalid(fldPath.Child("end"), period.End,
			fmt.Sprintf("the supply date can't span more than %d years", servicePeriodMaxYearsLong)))
	}
	return allErrs
}

const periodsNotRecurringMessage = "periods is only allowed for Recurring fees; " +
	"a OneTime fee is charged once and a Usage pricing for what was used"

// PricingsWithPeriodsNotRecurring returns the names of pricings other than
// Recurring fees that carry periods, which only Recurring fees may.
func PricingsWithPeriodsNotRecurring(pricings []billingv1alpha1.ServicePricingSnapshot) []string {
	var names []string
	for _, p := range pricings {
		if p.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring && p.Periods > 0 {
			names = append(names, p.Name)
		}
	}
	return names
}

// IntervalMonths returns how many months a Recurring fee's interval is:
// 1 for monthly (and an unset interval), 3 for quarterly, 12 for annual.
func IntervalMonths(interval billingv1alpha1.ChargeInterval) int {
	switch interval {
	case billingv1alpha1.ChargeIntervalQuarterly:
		return 3
	case billingv1alpha1.ChargeIntervalAnnual:
		return 12
	default:
		return 1
	}
}

// ContractSetBillingDay returns the day of the month a contract bills on
// when that's a set day rather than the day it starts: the account's
// invoiceDay for a contract billed on the invoice day, or the contract's
// own billingDayOfMonth. Its first period runs from its start to that day
// and is prorated. ok is false for a contract billed on the day it starts.
func ContractSetBillingDay(contract *billingv1alpha1.BillingContract, invoiceDay int32) (day int32, ok bool) {
	if contract == nil {
		return 0, false
	}
	switch contract.BillingDay {
	case billingv1alpha1.ContractBillingDayInvoiceDay:
		return invoiceDay, true
	case billingv1alpha1.ContractBillingDayDayOfMonth:
		return contract.BillingDayOfMonth, true
	}
	return 0, false
}

// AccountInvoiceDay is the day of the month an account is invoiced on: its
// payment terms' invoiceDayOfMonth, or the 1st under the standard terms.
func AccountInvoiceDay(account *billingv1alpha1.BillingAccount) int32 {
	if account != nil && account.Spec.PaymentTerms != nil && account.Spec.PaymentTerms.InvoiceDayOfMonth > 0 {
		return account.Spec.PaymentTerms.InvoiceDayOfMonth
	}
	return billingv1alpha1.StandardPaymentTermsInvoiceDayOfMonth
}

// NextBillingDate returns the first date on or after t on which a fee
// charged every interval bills, when billing falls on invoiceDay (1 to 28)
// of every month, of January, April, July and October, or of January.
// Billing providers count periods from January 2025, so quarters and years
// start in January.
func NextBillingDate(t time.Time, invoiceDay int32, interval billingv1alpha1.ChargeInterval) time.Time {
	t = t.UTC()
	months := IntervalMonths(interval)
	date := time.Date(t.Year(), time.January, int(invoiceDay), 0, 0, 0, 0, time.UTC)
	for date.After(t) {
		date = date.AddDate(-1, 0, 0)
	}
	for date.Before(t) {
		date = date.AddDate(0, months, 0)
	}
	return date
}

// ContractFeeEndsAt returns when a contract's Recurring fee charged for
// periods intervals stops: periods intervals after the contract starts,
// or, for a contract billed on a set day (see ContractSetBillingDay),
// after its first billing date, so the prorated first period isn't
// counted. invoiceDay is the account's. Zero for a fee with no end.
func ContractFeeEndsAt(contract *billingv1alpha1.BillingContract, invoiceDay int32,
	interval billingv1alpha1.ChargeInterval, periods int32) time.Time {
	start := contract.StartsAt.Time
	if day, ok := ContractSetBillingDay(contract, invoiceDay); ok {
		start = NextBillingDate(start, day, interval)
	}
	return FeeEndsAt(start, interval, periods)
}

// FeeEndsAt returns when a Recurring fee charged for periods intervals
// from startsAt stops: periods intervals after startsAt, on startsAt's day
// of the month, or the month's last day when it's shorter. It returns the
// zero time when periods is 0, for a fee with no end.
func FeeEndsAt(startsAt time.Time, interval billingv1alpha1.ChargeInterval, periods int32) time.Time {
	if periods <= 0 {
		return time.Time{}
	}
	start := startsAt.UTC()
	months := IntervalMonths(interval) * int(periods)
	first := time.Date(start.Year(), start.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	day := start.Day()
	if lastDay := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day(); day > lastDay {
		day = lastDay
	}
	return time.Date(first.Year(), first.Month(), day,
		start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), time.UTC)
}

// SnapshotQuantity returns how many of a fee an Offer charges: the
// snapshot's quantity, or 1 for a snapshot taken before quantities
// existed.
func SnapshotQuantity(sp billingv1alpha1.ServicePricingSnapshot) int32 {
	if sp.Quantity > 0 {
		return sp.Quantity
	}
	return 1
}

// UsagePricingsWithQuantity returns the names of Usage pricings that carry
// a quantity, which only fees may.
func UsagePricingsWithQuantity(pricings []billingv1alpha1.ServicePricingSnapshot) []string {
	var names []string
	for _, p := range pricings {
		if p.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage && p.Quantity > 0 {
			names = append(names, p.Name)
		}
	}
	return names
}

// ServicePricingRefKey returns the key of the ServicePricing a ref names,
// defaulting the namespace to milo-system.
func ServicePricingRefKey(ref billingv1alpha1.ServicePricingRef) types.NamespacedName {
	ns := ref.Namespace
	if ns == "" {
		ns = billingv1alpha1.DefaultServicePricingNamespace
	}
	return types.NamespacedName{Namespace: ns, Name: ref.Name}
}

// MeterPricedTwice is a meter that more than one Usage pricing selects.
type MeterPricedTwice struct {
	Metric   string
	Pricings []string
}

// UsageMetersPricedTwice returns each meter that more than one Usage
// pricing selects, in the order the meters first appear.
func UsageMetersPricedTwice(pricings []billingv1alpha1.ServicePricingSnapshot) []MeterPricedTwice {
	byMetric := make(map[string][]string)
	var order []string
	for _, p := range pricings {
		if p.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage || p.Spec.Metric == "" {
			continue
		}
		if _, seen := byMetric[p.Spec.Metric]; !seen {
			order = append(order, p.Spec.Metric)
		}
		byMetric[p.Spec.Metric] = append(byMetric[p.Spec.Metric], p.Name)
	}

	var dups []MeterPricedTwice
	for _, metric := range order {
		if names := byMetric[metric]; len(names) > 1 {
			dups = append(dups, MeterPricedTwice{Metric: metric, Pricings: names})
		}
	}
	return dups
}

func validateOfferSnapshotMetersPricedOnce(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList
	for _, dup := range UsageMetersPricedTwice(offer.Spec.ServicePricings) {
		allErrs = append(allErrs, field.Invalid(
			field.NewPath("spec", "servicePricings"),
			dup.Pricings,
			fmt.Sprintf("an Offer may price meter %q only once", dup.Metric),
		))
	}
	for i, snap := range offer.Spec.ServicePricings {
		if snap.Quantity > 0 && snap.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "servicePricings").Index(i).Child("quantity"),
				snap.Quantity,
				quantityOnUsageMessage,
			))
		}
		if snap.BillingTiming != "" && snap.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "servicePricings").Index(i).Child("billingTiming"),
				snap.BillingTiming,
				billingTimingNotRecurringMessage,
			))
		}
		if snap.Periods > 0 && snap.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "servicePricings").Index(i).Child("periods"),
				snap.Periods,
				periodsNotRecurringMessage,
			))
		}
		if snap.ServicePeriod != nil && snap.Spec.ChargeType != billingv1alpha1.ChargeTypeOneTime {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "servicePricings").Index(i).Child("servicePeriod"),
				*snap.ServicePeriod,
				servicePeriodNotOneTimeMessage,
			))
		}
		allErrs = append(allErrs, validateServicePeriodShape(snap.ServicePeriod,
			field.NewPath("spec", "servicePricings").Index(i).Child("servicePeriod"))...)
	}
	return allErrs
}

// OfferIsAssignable reports whether an Offer may be referenced by a
// BillingEntitlement: GA with a non-empty controller snapshot.
func OfferIsAssignable(offer *billingv1alpha1.Offer) bool {
	return offer != nil &&
		offer.Spec.LaunchStage == billingv1alpha1.OfferLaunchStageGA &&
		len(offer.Spec.ServicePricings) > 0
}

func validateOfferChargeTypes(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "chargeTypes")

	if len(offer.Spec.ChargeTypes) == 0 {
		allErrs = append(allErrs, field.Required(fldPath, "chargeTypes must be non-empty"))
	}
	return allErrs
}

func validateOfferClientSnapshotEmpty(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList
	if len(offer.Spec.ServicePricings) > 0 {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec", "servicePricings"),
			"servicePricings is owned by the Offer controller and must not be set by clients",
		))
	}
	return allErrs
}

func validateOfferGAHasRefs(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList
	if offer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		return allErrs
	}
	// Once the controller has written the snapshot, refs may still be present
	// for audit; either refs or an existing snapshot is required to publish.
	if len(offer.Spec.ServicePricingRefs) == 0 && len(offer.Spec.ServicePricings) == 0 {
		allErrs = append(allErrs, field.Required(
			field.NewPath("spec", "servicePricingRefs"),
			"GA Offer requires servicePricingRefs so the controller can snapshot rates",
		))
	}
	return allErrs
}

// validateOfferChargeTypesCoverSnapshot ensures chargeTypes covers every
// charge type present in the snapshotted servicePricings.
func validateOfferChargeTypesCoverSnapshot(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList
	if len(offer.Spec.ServicePricings) == 0 {
		return allErrs
	}

	declared := make(map[billingv1alpha1.ChargeType]struct{}, len(offer.Spec.ChargeTypes))
	for _, ct := range offer.Spec.ChargeTypes {
		declared[ct] = struct{}{}
	}

	fldPath := field.NewPath("spec", "chargeTypes")
	seenMissing := make(map[billingv1alpha1.ChargeType]struct{})
	for i, snap := range offer.Spec.ServicePricings {
		ct := snap.Spec.ChargeType
		if ct == "" {
			continue
		}
		if _, ok := declared[ct]; ok {
			continue
		}
		if _, already := seenMissing[ct]; already {
			continue
		}
		seenMissing[ct] = struct{}{}
		allErrs = append(allErrs, field.Invalid(
			fldPath,
			offer.Spec.ChargeTypes,
			fmt.Sprintf("chargeTypes must include %q present in servicePricings[%d] (%s)", ct, i, snap.Name),
		))
	}

	return allErrs
}

// validateOfferGAImmutability rejects mutations once an Offer is GA, except
// for the kubernetes.io/display-name annotation. Draft→GA (without a client
// snapshot) and the controller's one-time snapshot population are permitted.
func validateOfferGAImmutability(oldOffer, newOffer *billingv1alpha1.Offer, opts OfferUpdateOptions) field.ErrorList {
	var allErrs field.ErrorList

	if oldOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA &&
		newOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		return allErrs
	}

	if isDraftToGATransition(oldOffer, newOffer) {
		if len(newOffer.Spec.ServicePricings) > 0 {
			allErrs = append(allErrs, field.Forbidden(
				field.NewPath("spec", "servicePricings"),
				"servicePricings must remain empty on Draft→GA; the Offer controller writes the snapshot",
			))
		}
		return allErrs
	}

	if isControllerSnapshotFill(oldOffer, newOffer) {
		if !opts.AllowSnapshotWrite {
			allErrs = append(allErrs, field.Forbidden(
				field.NewPath("spec", "servicePricings"),
				"servicePricings may only be written by the billing Offer controller",
			))
		}
		return allErrs
	}

	oldCmp := oldOffer.DeepCopy()
	newCmp := newOffer.DeepCopy()
	normalizeOfferForImmutabilityCompare(oldCmp, newCmp)

	if !apiequality.Semantic.DeepEqual(oldCmp.Spec, newCmp.Spec) ||
		!apiequality.Semantic.DeepEqual(oldCmp.ObjectMeta, newCmp.ObjectMeta) {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec"),
			"Offer is immutable once launchStage is GA except for the kubernetes.io/display-name annotation",
		))
	}

	return allErrs
}

// isDraftToGATransition reports Draft→GA with all other spec fields equal,
// ignoring servicePricings (callers must separately require it empty on new).
func isDraftToGATransition(oldOffer, newOffer *billingv1alpha1.Offer) bool {
	if oldOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageDraft ||
		newOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		return false
	}
	oldSpec := oldOffer.Spec.DeepCopy()
	newSpec := newOffer.Spec.DeepCopy()
	oldSpec.LaunchStage = billingv1alpha1.OfferLaunchStageGA
	oldSpec.ServicePricings = newSpec.ServicePricings
	return apiequality.Semantic.DeepEqual(oldSpec, newSpec)
}

// IsControllerSnapshotFill reports GA→GA with empty→non-empty servicePricings
// and no other spec changes.
func IsControllerSnapshotFill(oldOffer, newOffer *billingv1alpha1.Offer) bool {
	return isControllerSnapshotFill(oldOffer, newOffer)
}

func isControllerSnapshotFill(oldOffer, newOffer *billingv1alpha1.Offer) bool {
	if oldOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA ||
		newOffer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		return false
	}
	if len(oldOffer.Spec.ServicePricings) != 0 || len(newOffer.Spec.ServicePricings) == 0 {
		return false
	}
	oldSpec := oldOffer.Spec.DeepCopy()
	newSpec := newOffer.Spec.DeepCopy()
	oldSpec.ServicePricings = newSpec.ServicePricings
	return apiequality.Semantic.DeepEqual(oldSpec, newSpec)
}

func normalizeOfferForImmutabilityCompare(oldOffer, newOffer *billingv1alpha1.Offer) {
	equalizeDisplayNameAnnotation(oldOffer, newOffer)
	clearOfferMetadataNoise(oldOffer)
	clearOfferMetadataNoise(newOffer)
}

func equalizeDisplayNameAnnotation(oldOffer, newOffer *billingv1alpha1.Offer) {
	newName := ""
	if newOffer.Annotations != nil {
		newName = newOffer.Annotations[billingv1alpha1.DisplayNameAnnotation]
	}
	if oldOffer.Annotations == nil {
		oldOffer.Annotations = map[string]string{}
	}
	if newName == "" {
		delete(oldOffer.Annotations, billingv1alpha1.DisplayNameAnnotation)
		if newOffer.Annotations != nil {
			delete(newOffer.Annotations, billingv1alpha1.DisplayNameAnnotation)
		}
		if len(oldOffer.Annotations) == 0 {
			oldOffer.Annotations = nil
		}
		if newOffer.Annotations != nil && len(newOffer.Annotations) == 0 {
			newOffer.Annotations = nil
		}
		return
	}
	oldOffer.Annotations[billingv1alpha1.DisplayNameAnnotation] = newName
}

func clearOfferMetadataNoise(offer *billingv1alpha1.Offer) {
	offer.ResourceVersion = ""
	offer.Generation = 0
	offer.ManagedFields = nil
	offer.UID = ""
	offer.CreationTimestamp = metav1.Time{}
	offer.DeletionTimestamp = nil
	offer.DeletionGracePeriodSeconds = nil
	offer.OwnerReferences = nil
	offer.Finalizers = nil
	offer.Status = billingv1alpha1.OfferStatus{}
	offer.TypeMeta = metav1.TypeMeta{}
}

func validateOfferDiscounts(offer *billingv1alpha1.Offer) field.ErrorList {
	var allErrs field.ErrorList

	if offer.Spec.Discount != nil {
		fldPath := field.NewPath("spec", "discount")
		if offer.Spec.Discount.Percentage < 0 || offer.Spec.Discount.Percentage > 100 {
			allErrs = append(allErrs, field.Invalid(
				fldPath.Child("percentage"),
				offer.Spec.Discount.Percentage,
				"percentage must be between 0 and 100",
			))
		}
	}

	for i, ref := range offer.Spec.ServicePricingRefs {
		if ref.Discount != nil {
			fldPath := field.NewPath("spec", "servicePricingRefs").Index(i).Child("discount")
			if ref.Discount.Percentage < 0 || ref.Discount.Percentage > 100 {
				allErrs = append(allErrs, field.Invalid(
					fldPath.Child("percentage"),
					ref.Discount.Percentage,
					"percentage must be between 0 and 100",
				))
			}
		}
	}

	for i, snap := range offer.Spec.ServicePricings {
		if snap.Discount != nil {
			fldPath := field.NewPath("spec", "servicePricings").Index(i).Child("discount")
			if snap.Discount.Percentage < 0 || snap.Discount.Percentage > 100 {
				allErrs = append(allErrs, field.Invalid(
					fldPath.Child("percentage"),
					snap.Discount.Percentage,
					"percentage must be between 0 and 100",
				))
			}
		}
	}

	return allErrs
}

func validateOfferSignupCredit(offer *billingv1alpha1.Offer) field.ErrorList {
	if offer.Spec.SignupCredit == nil {
		return nil
	}
	var allErrs field.ErrorList
	fldPath := field.NewPath("spec", "signupCredit")

	if offer.Spec.SignupCredit.Amount == "" {
		allErrs = append(allErrs, field.Required(
			fldPath.Child("amount"),
			"amount is required",
		))
	} else if len(offer.Spec.SignupCredit.Amount) > maxAmountLength {
		allErrs = append(allErrs, field.TooLong(
			fldPath.Child("amount"),
			offer.Spec.SignupCredit.Amount,
			maxAmountLength,
		))
	} else if !amountPattern.MatchString(offer.Spec.SignupCredit.Amount) {
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("amount"),
			offer.Spec.SignupCredit.Amount,
			"amount must be a positive decimal amount with at most 2 decimal places",
		))
	}

	if offer.Spec.SignupCredit.Currency != "" && offer.Spec.SignupCredit.Currency != "USD" {
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("currency"),
			offer.Spec.SignupCredit.Currency,
			"currency must be USD",
		))
	}

	if offer.Spec.SignupCredit.Description == "" {
		allErrs = append(allErrs, field.Required(
			fldPath.Child("description"),
			"description is required",
		))
	}

	if offer.Spec.SignupCredit.ExpiresAfter != nil && offer.Spec.SignupCredit.ExpiresAfter.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("expiresAfter"),
			offer.Spec.SignupCredit.ExpiresAfter.Duration.String(),
			"expiresAfter must be greater than zero",
		))
	}

	return allErrs
}

func ValidateOfferDelete(ctx context.Context, c client.Reader, offer *billingv1alpha1.Offer) field.ErrorList {
	if offer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA {
		return nil
	}
	fldPath := field.NewPath("spec", "launchStage")
	var list billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &list); err != nil {
		return field.ErrorList{field.InternalError(fldPath, fmt.Errorf("listing billing entitlements: %w", err))}
	}
	user, use := offerUser(list.Items, offer.Name)
	if user == nil {
		return nil
	}
	torn, err := DeletedWithParent(ctx, c, offer, "")
	if err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("metadata"), err)}
	}
	if torn {
		return nil
	}
	return field.ErrorList{field.Forbidden(fldPath, fmt.Sprintf(
		"offer %q is published and billing entitlement %s/%s %s",
		offer.Name, user.Namespace, user.Name, use))}
}

func offerUser(entitlements []billingv1alpha1.BillingEntitlement, offerName string) (*billingv1alpha1.BillingEntitlement, string) {
	for i := range entitlements {
		be := &entitlements[i]
		if !be.DeletionTimestamp.IsZero() {
			continue
		}
		if be.Spec.OfferRef.Name == offerName {
			return be, "bills its account on it, so it can't be deleted: move the entitlement onto another offer first"
		}
		if c := be.Spec.Contract; c != nil && c.Term != nil && c.Term.OfferAfterRef != nil && c.Term.OfferAfterRef.Name == offerName {
			return be, "moves its account onto it when the contract stops, so it can't be deleted: move the entitlement onto another offer first"
		}
		if next := be.Spec.NextOffer; next != nil && next.Name == offerName {
			return be, "moves its account onto it next, so it can't be deleted: change the entitlement's nextOffer first"
		}
		for _, past := range be.Status.Offers {
			if past.Name == offerName {
				return be, "was billed on it, so it can't be deleted: billing still works out the account's invoices from it"
			}
		}
	}
	return nil, ""
}
