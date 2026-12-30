// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// MaxServiceBillingDay is the latest day of the month a service can start
// billing on, so every month has it. Services aligned to the invoice date
// are the exception: they bill a stub up to it.
const MaxServiceBillingDay = 28

// maxServiceKey is the longest a line's key can be.
const maxServiceKey = 63

// ServiceKey is an Offer line's identity across Offer versions: its key,
// or when it has none, the pricing's name with its location.
func ServiceKey(ref billingv1alpha1.ServicePricingRef) string {
	if ref.Key != "" {
		return ref.Key
	}
	return defaultServiceKey(ref.Name, ref.Location)
}

// defaultServiceKey is the key of a line that isn't given one. A name and
// location too long for a key end in a hash of both instead.
func defaultServiceKey(name, location string) string {
	if location == "" {
		return name
	}
	key := name + "-" + location
	if len(key) <= maxServiceKey {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(sum[:])[:8]
	return strings.TrimRight(key[:maxServiceKey-len(hash)-1], "-.") + "-" + hash
}

// SnapshotServiceKey is a published Offer line's key: the pricing's name
// in a snapshot taken before keys existed.
func SnapshotServiceKey(sp billingv1alpha1.ServicePricingSnapshot) string {
	if sp.Key != "" {
		return sp.Key
	}
	return defaultServiceKey(sp.Name, sp.Location)
}

// ServiceBillingStart is when a service activated at startsAt starts
// billing when its line doesn't say: the same day, or the 1st of the next
// month when it's the 29th to the 31st.
func ServiceBillingStart(startsAt time.Time) time.Time {
	t := startsAt.UTC()
	if t.Day() <= MaxServiceBillingDay {
		return t
	}
	return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// InvoiceDayFor is the invoice day of an account first used at t: its day
// of the month, with the 29th to the 31st moved to the 1st.
func InvoiceDayFor(t time.Time) int32 {
	return int32(ServiceBillingStart(t).Day())
}

// HasServiceFields reports whether an Offer line sets any of the fields
// billing's invoice run reads: key, location, its dates, alignToInvoiceDate
// or parentKey.
func HasServiceFields(ref billingv1alpha1.ServicePricingRef) bool {
	return ref.Key != "" || ref.Location != "" || ref.StartsAt != nil || ref.BillingStartsAt != nil || ref.EndsAt != nil ||
		ref.AlignToInvoiceDate || ref.ParentKey != ""
}

// hasServiceDates reports whether an Offer line sets the fields only a
// Recurring service has.
func hasServiceDates(ref billingv1alpha1.ServicePricingRef) bool {
	return ref.StartsAt != nil || ref.BillingStartsAt != nil || ref.EndsAt != nil || ref.AlignToInvoiceDate
}

// validateServiceLines checks what can be checked of an Offer's lines
// without reading their pricings: every date at midnight UTC and in order,
// billing on the 1st to the 28th unless aligned to the invoice date, keys
// unique, and every parentKey naming another line.
func validateServiceLines(refs []billingv1alpha1.ServicePricingRef, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	seen := map[string]int{}
	for i, ref := range refs {
		p := fldPath.Index(i)
		allErrs = append(allErrs, validateMidnightUTC(ref.StartsAt, p.Child("startsAt"))...)
		allErrs = append(allErrs, validateMidnightUTC(ref.BillingStartsAt, p.Child("billingStartsAt"))...)
		allErrs = append(allErrs, validateMidnightUTC(ref.EndsAt, p.Child("endsAt"))...)

		if ref.BillingStartsAt != nil {
			switch {
			case ref.StartsAt == nil:
				allErrs = append(allErrs, field.Required(p.Child("startsAt"),
					"required when billingStartsAt is set, which can't be before it"))
			case ref.BillingStartsAt.Before(ref.StartsAt):
				allErrs = append(allErrs, field.Invalid(p.Child("billingStartsAt"), formatTime(ref.BillingStartsAt),
					"can't be before startsAt: a service can't bill before the customer has it"))
			}
			if day := ref.BillingStartsAt.UTC().Day(); day > MaxServiceBillingDay && !ref.AlignToInvoiceDate {
				allErrs = append(allErrs, field.Invalid(p.Child("billingStartsAt"), formatTime(ref.BillingStartsAt),
					fmt.Sprintf("must be the 1st to the %dth, unless the service is aligned to the invoice date", MaxServiceBillingDay)))
			}
		}
		if ref.EndsAt != nil {
			if ref.Periods > 0 {
				allErrs = append(allErrs, field.Forbidden(p.Child("endsAt"),
					"not allowed with periods, which sets when the service ends"))
			}
			if start := lineBillingStart(ref); start != nil && !ref.EndsAt.After(start.Time) {
				allErrs = append(allErrs, field.Invalid(p.Child("endsAt"), formatTime(ref.EndsAt),
					"must be after the service starts billing"))
			}
		}

		key := ServiceKey(ref)
		if j, dup := seen[key]; dup {
			allErrs = append(allErrs, field.Duplicate(p.Child("key"),
				fmt.Sprintf("%s (also the key of line %d; set a key on one of them)", key, j)))
		} else {
			seen[key] = i
		}
	}
	for i, ref := range refs {
		if ref.ParentKey == "" {
			continue
		}
		p := fldPath.Index(i).Child("parentKey")
		j, ok := seen[ref.ParentKey]
		switch {
		case !ok:
			allErrs = append(allErrs, field.Invalid(p, ref.ParentKey, "must be the key of another line on this Offer"))
		case j == i:
			allErrs = append(allErrs, field.Invalid(p, ref.ParentKey, "a line can't be its own parent"))
		case refs[j].ParentKey != "":
			allErrs = append(allErrs, field.Invalid(p, ref.ParentKey, "the parent can't itself be a child service"))
		}
	}
	return allErrs
}

// lineBillingStart is when a line starts billing, when it says: its
// billingStartsAt, or the default from its startsAt.
func lineBillingStart(ref billingv1alpha1.ServicePricingRef) *metav1.Time {
	if ref.BillingStartsAt != nil {
		return ref.BillingStartsAt
	}
	if ref.StartsAt != nil {
		return &metav1.Time{Time: ServiceBillingStart(ref.StartsAt.Time)}
	}
	return nil
}

// validateServiceLineChargeTypes checks the fields that depend on a line's
// pricing: dates only on a Recurring service, and parentKey only on a
// Usage line whose parent is Recurring. chargeTypes maps each line's key
// to its pricing's charge type; a line missing from it (its pricing
// doesn't resolve) is left to the Offer controller.
func validateServiceLineChargeTypes(refs []billingv1alpha1.ServicePricingRef, chargeTypes map[string]billingv1alpha1.ChargeType, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	for i, ref := range refs {
		ct, ok := chargeTypes[ServiceKey(ref)]
		if !ok {
			continue
		}
		p := fldPath.Index(i)
		if hasServiceDates(ref) && ct != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Forbidden(p, serviceDatesNotRecurringMessage))
		}
		if ref.ParentKey == "" {
			continue
		}
		if ct != billingv1alpha1.ChargeTypeUsage {
			allErrs = append(allErrs, field.Forbidden(p.Child("parentKey"), parentNotUsageMessage))
		}
		if pct, ok := chargeTypes[ref.ParentKey]; ok && pct != billingv1alpha1.ChargeTypeRecurring {
			allErrs = append(allErrs, field.Invalid(p.Child("parentKey"), ref.ParentKey, parentNotRecurringMessage))
		}
	}
	return allErrs
}

const serviceDatesNotRecurringMessage = "startsAt, billingStartsAt, endsAt and alignToInvoiceDate are only allowed " +
	"for Recurring fees; a OneTime fee has servicePeriod, and usage bills when it's used"

const parentNotUsageMessage = "only a Usage line can be a child service"

const parentNotRecurringMessage = "a child service's parent must be a Recurring fee"

// validateChildPricings checks what a child service's pricing needs to be
// measured against its master's commitment: one flat rate for all its usage,
// and the master's unit, so the master's quantity is what's included.
func validateChildPricings(pricings []billingv1alpha1.ServicePricingSnapshot, fldPath *field.Path) field.ErrorList {
	byKey := make(map[string]billingv1alpha1.ServicePricingSnapshot, len(pricings))
	for _, p := range pricings {
		byKey[SnapshotServiceKey(p)] = p
	}
	var allErrs field.ErrorList
	for i, p := range pricings {
		if p.ParentKey == "" || p.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
			continue
		}
		path := fldPath.Index(i)
		rates := p.Spec.Rates
		if len(rates) != 1 || rates[0].Match != nil || rates[0].Flat == "" {
			allErrs = append(allErrs, field.Invalid(path.Child("name"), p.Name, childRateMessage))
		}
		parent, ok := byKey[p.ParentKey]
		if ok && parent.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring && parent.Spec.PricingUnit != p.Spec.PricingUnit {
			allErrs = append(allErrs, field.Invalid(path.Child("name"), p.Name, fmt.Sprintf(
				"a child service is priced in its parent's unit, so the parent's quantity is what's included: %q isn't %q",
				p.Spec.PricingUnit, parent.Spec.PricingUnit)))
		}
	}
	return allErrs
}

const childRateMessage = "a child service's pricing needs one flat rate that matches all usage: " +
	"it bills what's above its parent's quantity at that rate"

// ServiceLineProblems returns what's wrong with the service fields of an
// Offer's snapshots, which depend on each pricing's charge type: one
// message per line, for the Offer's conditions. Empty when nothing is.
func ServiceLineProblems(pricings []billingv1alpha1.ServicePricingSnapshot) []string {
	refs := make([]billingv1alpha1.ServicePricingRef, len(pricings))
	chargeTypes := make(map[string]billingv1alpha1.ChargeType, len(pricings))
	for i, p := range pricings {
		refs[i] = billingv1alpha1.ServicePricingRef{
			Name:               p.Name,
			Location:           p.Location,
			Key:                p.Key,
			StartsAt:           p.StartsAt,
			BillingStartsAt:    p.BillingStartsAt,
			EndsAt:             p.EndsAt,
			AlignToInvoiceDate: p.AlignToInvoiceDate,
			ParentKey:          p.ParentKey,
			Periods:            p.Periods,
		}
		chargeTypes[ServiceKey(refs[i])] = p.Spec.ChargeType
	}
	errs := validateServiceLines(refs, field.NewPath("spec", "servicePricings"))
	errs = append(errs, validateServiceLineChargeTypes(refs, chargeTypes, field.NewPath("spec", "servicePricings"))...)
	errs = append(errs, validateChildPricings(pricings, field.NewPath("spec", "servicePricings"))...)
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		msgs = append(msgs, e.Error())
	}
	slices.Sort(msgs)
	return slices.Compact(msgs)
}

// validateMidnightUTC checks a service date is at midnight UTC: services
// bill whole days.
func validateMidnightUTC(t *metav1.Time, fldPath *field.Path) field.ErrorList {
	if t == nil {
		return nil
	}
	u := t.UTC()
	if !u.Equal(u.Truncate(24 * time.Hour)) {
		return field.ErrorList{field.Invalid(fldPath, formatTime(t), "must be midnight UTC: services bill whole days")}
	}
	return nil
}

// validateInvoiceDay checks an account's invoice day: 1 to 28, and not
// removed once set. old is 0 on create.
func validateInvoiceDay(old, day int32) field.ErrorList {
	fldPath := field.NewPath("spec", "invoiceDay")
	switch {
	case day == 0 && old != 0:
		return field.ErrorList{field.Forbidden(fldPath, "invoiceDay can't be removed once set")}
	case day < 0 || day > MaxServiceBillingDay:
		return field.ErrorList{field.Invalid(fldPath, day,
			fmt.Sprintf("must be 1 to %d, so every month has it", MaxServiceBillingDay))}
	}
	return nil
}

func formatTime(t *metav1.Time) string {
	return t.UTC().Format(time.RFC3339)
}
