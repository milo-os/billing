// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// InvoiceDraftBillingLinesVerb is the IAM verb for writing an invoice
// draft's billing lines (Service, Usage and Credit). Only billing's
// controller holds it; staff work on Staff lines.
const InvoiceDraftBillingLinesVerb = "writeBillingLines"

// InvoiceDraftOptions carries what admission knows about the caller.
type InvoiceDraftOptions struct {
	// CanWriteBillingLines is set when the caller holds
	// invoicedrafts.writeBillingLines (checked with a SubjectAccessReview).
	CanWriteBillingLines bool
}

// IsBillingLine reports whether billing writes a line: Service, Usage and
// Credit lines are billing's, and only Staff lines are staff's.
func IsBillingLine(l billingv1alpha1.InvoiceLine) bool {
	switch l.Source {
	case billingv1alpha1.InvoiceLineSourceService, billingv1alpha1.InvoiceLineSourceUsage,
		billingv1alpha1.InvoiceLineSourceCredit:
		return true
	}
	return false
}

// BillingLinesChanged reports whether an update adds, changes, removes or
// reorders billing's lines, which only billing's controller may do.
func BillingLinesChanged(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) bool {
	var oldLines []billingv1alpha1.InvoiceLine
	if oldDraft != nil {
		oldLines = billingLines(oldDraft.Spec.Lines)
	}
	return !apiequality.Semantic.DeepEqual(oldLines, billingLines(newDraft.Spec.Lines))
}

func billingLines(lines []billingv1alpha1.InvoiceLine) []billingv1alpha1.InvoiceLine {
	var out []billingv1alpha1.InvoiceLine
	for _, l := range lines {
		if IsBillingLine(l) {
			out = append(out, l)
		}
	}
	return out
}

// ValidateInvoiceDraftCreate validates a new invoice draft: dated at
// midnight UTC, no lines carried over from OpenMeter, billing lines only
// from billing's controller, and not released, since it isn't held.
func ValidateInvoiceDraftCreate(d *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	date := d.Spec.Date.UTC()
	if !date.Equal(date.Truncate(24 * time.Hour)) {
		errs = append(errs, field.Invalid(field.NewPath("spec", "date"), d.Spec.Date.Format(time.RFC3339),
			"must be midnight UTC"))
	}
	if d.Spec.Release {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "only a held draft can be released"))
	}
	errs = append(errs, validateInvoiceDraftLines(nil, d, opts)...)
	return errs
}

// ValidateInvoiceDraftUpdate validates a change to an invoice draft. Its
// lines change only while it's a Draft, billing's lines only by billing's
// controller, and only a held draft can be released.
func ValidateInvoiceDraftUpdate(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	lines := field.NewPath("spec", "lines")

	switch oldDraft.Status.Phase {
	case billingv1alpha1.InvoiceDraftPhaseFrozen, billingv1alpha1.InvoiceDraftPhaseHeld, billingv1alpha1.InvoiceDraftPhaseSent:
		if !apiequality.Semantic.DeepEqual(oldDraft.Spec.Lines, newDraft.Spec.Lines) {
			errs = append(errs, field.Forbidden(lines,
				"a draft's lines can't change once it's "+string(oldDraft.Status.Phase)))
		}
	default:
		errs = append(errs, validateInvoiceDraftLines(oldDraft, newDraft, opts)...)
	}

	if newDraft.Spec.Release && !oldDraft.Spec.Release && oldDraft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "only a held draft can be released"))
	}
	if !newDraft.Spec.Release && oldDraft.Spec.Release {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "a release can't be taken back"))
	}
	return errs
}

func validateInvoiceDraftLines(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	lines := field.NewPath("spec", "lines")
	for i, l := range newDraft.Spec.Lines {
		if l.Source == billingv1alpha1.InvoiceLineSourceCarriedOver {
			errs = append(errs, field.Forbidden(lines.Index(i).Child("source"),
				"CarriedOver lines are only on invoices OpenMeter already sent"))
		}
		if IsBillingLine(l) && l.Period == nil {
			errs = append(errs, field.Required(lines.Index(i).Child("period"),
				"every Service, Usage and Credit line names the period it bills"))
		}
	}
	if !opts.CanWriteBillingLines && BillingLinesChanged(oldDraft, newDraft) {
		errs = append(errs, field.Forbidden(lines,
			"only billing writes Service, Usage and Credit lines; staff add, change and remove Staff lines"))
	}
	return errs
}
