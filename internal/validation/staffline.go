// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// Limits on what staff type on a line, which are tighter than what billing
// writes on its own lines.
const (
	staffLineDescriptionMaxLength = 256
	staffLineUnitMaxLength        = 64
)

var (
	staffLineQuantity   = regexp.MustCompile(`^([1-9][0-9]{0,8}(\.[0-9]{1,2})?|0\.(0[1-9]|[1-9][0-9]?))$`)
	staffLineUnitAmount = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})(\.[0-9]{1,12})?$`)
)

// ChangedStaffLines returns the indexes of newDraft's Staff lines that
// oldDraft doesn't have: the ones being added or changed. The rest are kept
// as they were, AddedBy included, so a client that doesn't send it back
// doesn't lose it.
func ChangedStaffLines(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) []int {
	var before []billingv1alpha1.InvoiceLine
	if oldDraft != nil {
		for _, l := range oldDraft.Spec.Lines {
			if !IsBillingLine(l) {
				before = append(before, l)
			}
		}
	}
	var changed []int
	for i := range newDraft.Spec.Lines {
		l := &newDraft.Spec.Lines[i]
		if IsBillingLine(*l) {
			continue
		}
		kept := false
		for j := range before {
			if sameStaffLine(before[j], *l) {
				l.AddedBy = before[j].AddedBy
				before = append(before[:j], before[j+1:]...)
				kept = true
				break
			}
		}
		if !kept {
			changed = append(changed, i)
		}
	}
	return changed
}

// sameStaffLine compares two lines, apart from who added them.
func sameStaffLine(a, b billingv1alpha1.InvoiceLine) bool {
	a.AddedBy, b.AddedBy = "", ""
	return apiequality.Semantic.DeepEqual(a, b)
}

// StaffLinePricing reads a Staff line's catalog item, or nil without one or
// when it can't be read; validation then reports why.
func StaffLinePricing(ctx context.Context, c client.Reader, line *billingv1alpha1.InvoiceLine) *billingv1alpha1.ServicePricing {
	if line.ServicePricing == "" {
		return nil
	}
	if c == nil {
		return nil
	}
	var pricing billingv1alpha1.ServicePricing
	if c.Get(ctx, types.NamespacedName{Namespace: defaultPricingNamespace, Name: line.ServicePricing}, &pricing) != nil {
		return nil
	}
	return &pricing
}

// CompleteStaffLine fills in what staff left out of a line they add or
// change, from its catalog item: description, unit price, unit, SKU and tax
// code. The service period defaults to defaultPeriod, the account's current
// billing period (see StaffLineDefaultPeriod). Its amount and discount are
// always worked out here; an error says why they couldn't be. pricing and
// defaultPeriod may be nil. place is what customers call the line's location
// (see LocationDisplayName), if it has one.
func CompleteStaffLine(line *billingv1alpha1.InvoiceLine, pricing *billingv1alpha1.ServicePricing, place string,
	defaultPeriod *billingv1alpha1.BilledPeriod, fldPath *field.Path) field.ErrorList {
	// Never staff's to set: it's the catalog item's, and internal.
	line.SKU = ""
	if pricing != nil {
		line.SKU = pricing.Spec.SKU
		if line.Description == "" {
			line.Description = pricing.Spec.DisplayName
			if line.Description == "" {
				line.Description = pricing.Name
			}
			line.Description = AtLocation(line.Description, place)
		}
		if line.UnitAmount == "" {
			if amount, ok := UnitAmountString(pricing.Spec.Amount); ok {
				line.UnitAmount = amount
			}
		}
		if line.Unit == "" && len(pricing.Spec.PricingUnit) <= staffLineUnitMaxLength {
			line.Unit = pricing.Spec.PricingUnit
		}
		if line.TaxCode == "" && pricing.Spec.Tax != nil {
			line.TaxCode = pricingTaxCode(pricing.Spec.Tax)
		}
	}
	if line.Period == nil {
		line.Period = defaultPeriod.DeepCopy()
	}

	var errs field.ErrorList
	switch {
	case line.Quantity == "":
		errs = append(errs, field.Required(fldPath.Child("quantity"), "a quantity is required"))
	case !staffLineQuantity.MatchString(line.Quantity):
		errs = append(errs, field.Invalid(fldPath.Child("quantity"), line.Quantity,
			"must be more than 0, with up to two decimal places"))
	}
	switch {
	case line.UnitAmount == "" && line.ServicePricing == "":
		errs = append(errs, field.Required(fldPath.Child("unitAmount"), "a custom item needs a price"))
	case line.UnitAmount == "":
		errs = append(errs, field.Required(fldPath.Child("unitAmount"), fmt.Sprintf(
			"a price is required: service pricing %q doesn't exist, or has no single price with up to twelve decimal places", line.ServicePricing)))
	case !staffLineUnitAmount.MatchString(line.UnitAmount):
		errs = append(errs, field.Invalid(fldPath.Child("unitAmount"), line.UnitAmount,
			"must be zero or more, with up to twelve decimal places; give money back with a credit, not a negative line"))
	}
	if line.DiscountPercent == "" && line.Discount != "" {
		errs = append(errs, field.Invalid(fldPath.Child("discount"), line.Discount,
			"billing works out a staff line's discount: set discountPercent"))
	}
	if len(errs) > 0 {
		return errs
	}
	amount, discount, err := lineAmounts(line.Quantity, line.UnitAmount, line.DiscountPercent)
	if err != nil {
		return field.ErrorList{field.Invalid(fldPath, line.Description, err.Error())}
	}
	line.Amount, line.Discount = amount.FloatString(2), ""
	if discount.Sign() > 0 {
		line.Discount = discount.FloatString(2)
	}
	return nil
}

// StaffLineDefaultPeriod is the account's current billing period, for a line
// that doesn't say what it's for, or nil without an account. Once billing
// builds the account's invoices, its billing day is its entitlement's
// invoice day, which staff can move; until then it's the day OpenMeter
// bills it on.
func StaffLineDefaultPeriod(ctx context.Context, c client.Reader, account *billingv1alpha1.BillingAccount, now time.Time) (*billingv1alpha1.BilledPeriod, error) {
	if account == nil {
		return nil, nil
	}
	day := AccountInvoiceDay(account)
	var entitlements billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &entitlements, client.InNamespace(account.Namespace)); err != nil {
		return nil, fmt.Errorf("listing billing entitlements: %w", err)
	}
	for i := range entitlements.Items {
		be := &entitlements.Items[i]
		_, switched := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
		if be.Spec.BillingAccountRef.Name == account.Name && switched && be.Spec.InvoiceDay > 0 {
			// The period after a move starts on the last invoice, not the
			// new day.
			if s := be.Status.InvoiceSchedule; s != nil && s.Day == be.Spec.InvoiceDay &&
				!now.Before(s.PeriodStart.Time) && now.Before(s.NextInvoiceDate.Time) {
				return &billingv1alpha1.BilledPeriod{Start: s.PeriodStart, End: s.NextInvoiceDate}, nil
			}
			day = be.Spec.InvoiceDay
			break
		}
	}
	days := billingPeriodContaining(day, now)
	start, err := time.Parse(serviceDateLayout, days.Start)
	if err != nil {
		return nil, err
	}
	last, err := time.Parse(serviceDateLayout, days.End)
	if err != nil {
		return nil, err
	}
	return &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(start), End: metav1.NewTime(last.AddDate(0, 0, 1))}, nil
}

// ValidateStaffLines checks the Staff lines newDraft adds or changes, once
// they're filled in. Lines already on the draft were checked when they were
// added, so a catalog item withdrawn since, or time passing, never stops
// billing from updating the draft they're on.
func ValidateStaffLines(ctx context.Context, c client.Reader, oldDraft, newDraft *billingv1alpha1.InvoiceDraft,
	account *billingv1alpha1.BillingAccount, now time.Time) field.ErrorList {
	var errs field.ErrorList
	for _, i := range ChangedStaffLines(oldDraft, newDraft) {
		errs = append(errs, validateStaffLine(ctx, c, &newDraft.Spec.Lines[i], account, now,
			field.NewPath("spec", "lines").Index(i))...)
	}
	return errs
}

func validateStaffLine(ctx context.Context, c client.Reader, line *billingv1alpha1.InvoiceLine,
	account *billingv1alpha1.BillingAccount, now time.Time, fldPath *field.Path) field.ErrorList {
	var errs field.ErrorList
	var pricing *billingv1alpha1.ServicePricing
	if line.ServicePricing != "" {
		var pricingErrs field.ErrorList
		pricing, pricingErrs = validateStaffLinePricing(ctx, c, line.ServicePricing, account, fldPath.Child("servicePricing"))
		errs = append(errs, pricingErrs...)
	}
	switch {
	case strings.TrimSpace(line.Description) == "":
		errs = append(errs, field.Required(fldPath.Child("description"), "a description is required"))
	case len([]rune(line.Description)) > staffLineDescriptionMaxLength:
		errs = append(errs, field.TooLong(fldPath.Child("description"), "", staffLineDescriptionMaxLength))
	}
	if line.ServiceKey != "" {
		errs = append(errs, field.Forbidden(fldPath.Child("serviceKey"), "only lines billing writes bill a service"))
	}
	if line.Rate != "" {
		errs = append(errs, field.Forbidden(fldPath.Child("rate"), "only usage lines have a rate"))
	}
	if line.ParentKey != "" {
		errs = append(errs, field.Forbidden(fldPath.Child("parentKey"), "only a child service's overage lines have a parent"))
	}
	errs = append(errs, validateStaffLineLocation(line.Location, pricing, fldPath.Child("location"))...)
	if pricing != nil && pricing.Spec.Tax.AtFacility() && line.TaxCode != pricingTaxCode(pricing.Spec.Tax) {
		// The invoicing provider taxes it at the facility through the
		// catalog item, which brings its own code.
		errs = append(errs, field.Invalid(fldPath.Child("taxCode"), line.TaxCode, fmt.Sprintf(
			"%s is taxed where its facility is, with its own tax code; use a custom item for another", pricing.Name)))
	}
	if line.TaxCode == billingv1alpha1.NontaxableTaxCode && strings.TrimSpace(line.Note) == "" &&
		(pricing == nil || pricingTaxCode(pricing.Spec.Tax) != billingv1alpha1.NontaxableTaxCode) {
		errs = append(errs, field.Required(fldPath.Child("note"), "a line that isn't taxed needs a note saying why"))
	}
	return append(errs, validateStaffLinePeriod(line.Period, now, fldPath.Child("period"))...)
}

// pricingTaxCode is the tax code a catalog item's lines have, or empty for
// the billing profile's default.
func pricingTaxCode(tax *billingv1alpha1.PricingTax) string {
	switch {
	case tax == nil:
		return ""
	case !tax.IsTaxable():
		return billingv1alpha1.NontaxableTaxCode
	}
	return tax.Code
}

// validateStaffLineLocation checks where a line's catalog item is supplied:
// one of the places it's sold at, when it lists any. It can decide the
// line's tax, so it can't be left out.
func validateStaffLineLocation(location string, pricing *billingv1alpha1.ServicePricing, fldPath *field.Path) field.ErrorList {
	var sold []billingv1alpha1.PricingLocation
	if pricing != nil {
		sold = pricing.Spec.Locations
	}
	switch {
	case location == "" && len(sold) == 0:
		return nil
	case len(sold) == 0:
		return field.ErrorList{field.Forbidden(fldPath, "only a catalog item sold at certain locations has one")}
	case location == "":
		return field.ErrorList{field.Required(fldPath, fmt.Sprintf("%s is sold at %s; say which", pricing.Name, locationNames(sold)))}
	case !slices.ContainsFunc(sold, func(l billingv1alpha1.PricingLocation) bool { return l.Name == location }):
		return field.ErrorList{field.Invalid(fldPath, location, fmt.Sprintf("%s isn't sold there; it's sold at %s", pricing.Name, locationNames(sold)))}
	}
	return nil
}

// validateStaffLinePricing checks a line's catalog item: a OneTime or
// Recurring pricing in USD, and a customer's own price only for the account
// whose Offer has it.
func validateStaffLinePricing(ctx context.Context, c client.Reader, name string,
	account *billingv1alpha1.BillingAccount, fldPath *field.Path) (*billingv1alpha1.ServicePricing, field.ErrorList) {
	var pricing billingv1alpha1.ServicePricing
	if err := c.Get(ctx, types.NamespacedName{Namespace: defaultPricingNamespace, Name: name}, &pricing); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, field.ErrorList{field.NotFound(fldPath, name)}
		}
		return nil, field.ErrorList{field.InternalError(fldPath, fmt.Errorf("reading service pricing: %w", err))}
	}
	var errs field.ErrorList
	switch pricing.Spec.ChargeType {
	case billingv1alpha1.ChargeTypeOneTime, billingv1alpha1.ChargeTypeRecurring:
	default:
		errs = append(errs, field.Invalid(fldPath, name, fmt.Sprintf(
			"service pricing %q is %s; a staff line needs a OneTime or Recurring one", name, pricing.Spec.ChargeType)))
	}
	if pricing.Spec.Currency != "" && pricing.Spec.Currency != "USD" {
		errs = append(errs, field.Invalid(fldPath, name, fmt.Sprintf(
			"service pricing %q is in %s; invoices are USD only", name, pricing.Spec.Currency)))
	}
	if pricing.Spec.BasedOn != "" && account != nil {
		ok, err := accountOfferHasPricing(ctx, c, account, defaultPricingNamespace, name)
		if err != nil {
			errs = append(errs, field.InternalError(fldPath, err))
		} else if !ok {
			errs = append(errs, field.Invalid(fldPath, name, fmt.Sprintf(
				"service pricing %q is a customer's own price, and it isn't on billing account %q's Offer", name, account.Name)))
		}
	}
	return &pricing, errs
}

// validateStaffLinePeriod checks a line's service period: whole UTC days,
// within bounds that catch typos in the year.
func validateStaffLinePeriod(period *billingv1alpha1.BilledPeriod, now time.Time, fldPath *field.Path) field.ErrorList {
	if period == nil {
		return field.ErrorList{field.Required(fldPath, "a service period is required")}
	}
	start, end := period.Start.UTC(), period.End.UTC()
	today := now.UTC().Truncate(24 * time.Hour)
	var errs field.ErrorList
	for _, at := range []struct {
		name string
		t    time.Time
	}{{"start", start}, {"end", end}} {
		if !at.t.Equal(at.t.Truncate(24 * time.Hour)) {
			errs = append(errs, field.Invalid(fldPath.Child(at.name), at.t.Format(time.RFC3339), "must be midnight UTC"))
		}
	}
	switch {
	case !end.After(start):
		errs = append(errs, field.Invalid(fldPath.Child("end"), end.Format(time.RFC3339), "the service period must end after it starts"))
	case end.After(start.AddDate(servicePeriodMaxYearsLong, 0, 1)):
		errs = append(errs, field.Invalid(fldPath.Child("end"), end.Format(time.RFC3339),
			fmt.Sprintf("the service period can't be longer than %d years", servicePeriodMaxYearsLong)))
	}
	if start.Before(today.AddDate(-servicePeriodMaxYearsBack, 0, 0)) {
		errs = append(errs, field.Invalid(fldPath.Child("start"), start.Format(time.RFC3339),
			fmt.Sprintf("the service period can't start more than %d years ago", servicePeriodMaxYearsBack)))
	}
	if end.After(today.AddDate(servicePeriodMaxYearsAhead, 0, 1)) {
		errs = append(errs, field.Invalid(fldPath.Child("end"), end.Format(time.RFC3339),
			fmt.Sprintf("the service period can't end more than %d years from now", servicePeriodMaxYearsAhead)))
	}
	return errs
}

// StaffLineChangesAnnotation holds, on an InvoiceDraft, the changes to its
// Staff lines that billing hasn't put on the activity timeline yet, as a
// JSON list of StaffLineChange. The webhook adds to it, since only it sees
// who made a request and what was there before; billing's controller takes
// them off as it records them. Nobody else can change it.
const StaffLineChangesAnnotation = "billing.miloapis.com/staff-line-changes"

// maxStaffLineChanges bounds the changes waiting to be recorded. Billing
// records them within seconds, so there are only more when it's down, and
// then the oldest go.
const maxStaffLineChanges = 100

// StaffLineChange is one line someone added, changed or removed.
type StaffLineChange struct {
	// Reason is the timeline event's reason, such as InvoiceLineAdded.
	Reason string `json:"reason"`
	// By is who did it.
	By string `json:"by,omitempty"`
	// Description and Amount are the line's, as it is now, or as it was
	// when it was removed. Amount is after its discount.
	Description string `json:"description"`
	Amount      string `json:"amount,omitempty"`
}

// RecordStaffLineChanges notes on newDraft what by changed in its Staff
// lines since oldDraft, for the timeline. changed is ChangedStaffLines'
// answer. Lines that went and lines that came in one request are taken as
// the same ones changed, in order. Call it once the lines have their
// amounts.
func RecordStaffLineChanges(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, changed []int, by string) error {
	var changes []StaffLineChange
	removed := removedStaffLines(oldDraft, newDraft)
	for n, i := range changed {
		reason := billingv1alpha1.EventReasonInvoiceLineAdded
		if n < len(removed) {
			reason = billingv1alpha1.EventReasonInvoiceLineChanged
		}
		changes = append(changes, staffLineChange(reason, by, newDraft.Spec.Lines[i]))
	}
	for n := len(changed); n < len(removed); n++ {
		changes = append(changes, staffLineChange(billingv1alpha1.EventReasonInvoiceLineRemoved, by, removed[n]))
	}
	if len(changes) == 0 {
		return nil
	}
	waiting, err := StaffLineChanges(newDraft)
	if err != nil {
		return err
	}
	waiting = append(waiting, changes...)
	if extra := len(waiting) - maxStaffLineChanges; extra > 0 {
		waiting = waiting[extra:]
	}
	raw, err := json.Marshal(waiting)
	if err != nil {
		return err
	}
	if newDraft.Annotations == nil {
		newDraft.Annotations = map[string]string{}
	}
	newDraft.Annotations[StaffLineChangesAnnotation] = string(raw)
	return nil
}

// StaffLineChanges reads the changes waiting to be recorded on a draft.
func StaffLineChanges(d *billingv1alpha1.InvoiceDraft) ([]StaffLineChange, error) {
	raw := d.Annotations[StaffLineChangesAnnotation]
	if raw == "" {
		return nil, nil
	}
	var changes []StaffLineChange
	if err := json.Unmarshal([]byte(raw), &changes); err != nil {
		return nil, fmt.Errorf("reading annotation %s: %w", StaffLineChangesAnnotation, err)
	}
	return changes, nil
}

func staffLineChange(reason, by string, l billingv1alpha1.InvoiceLine) StaffLineChange {
	c := StaffLineChange{Reason: reason, By: by, Description: l.Description, Amount: l.Amount}
	amount, ok1 := new(big.Rat).SetString(l.Amount)
	discount, ok2 := new(big.Rat).SetString(l.Discount)
	if ok1 && ok2 {
		c.Amount = amount.Sub(amount, discount).FloatString(2)
	}
	return c
}

// removedStaffLines is oldDraft's Staff lines that newDraft doesn't have.
func removedStaffLines(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) []billingv1alpha1.InvoiceLine {
	if oldDraft == nil {
		return nil
	}
	// The same comparison the other way round, on copies: it fills in who
	// added the lines it matches.
	before, after := oldDraft.DeepCopy(), newDraft.DeepCopy()
	var out []billingv1alpha1.InvoiceLine
	for _, i := range ChangedStaffLines(after, before) {
		out = append(out, oldDraft.Spec.Lines[i])
	}
	return out
}
