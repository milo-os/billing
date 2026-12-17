// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// InvoiceDraftBillingLinesVerb is the IAM verb for writing an invoice
// draft's billing lines (Service, Usage and Credit). Only billing's
// controller holds it; staff work on Staff lines.
const InvoiceDraftBillingLinesVerb = "writeBillingLines"

// MaxInvoiceLines is the most lines an Invoice has: the most a Stripe
// invoice takes.
const MaxInvoiceLines = 250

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

// IsSeparateInvoice reports whether a draft is a separate invoice staff
// make, rather than the upcoming invoice billing builds for its date.
func IsSeparateInvoice(d *billingv1alpha1.InvoiceDraft) bool {
	return d.Spec.Send == billingv1alpha1.InvoiceDraftSendManual || d.Spec.Send == billingv1alpha1.InvoiceDraftSendNow
}

// BillsServicesNow reports whether a separate invoice bills services, or did
// until staff took the last one off and billing hasn't taken its lines off
// yet. Billing's invoice run builds and freezes those.
func BillsServicesNow(d *billingv1alpha1.InvoiceDraft) bool {
	return IsSeparateInvoice(d) && (len(d.Spec.Services) > 0 || len(BillingLines(d.Spec.Lines)) > 0)
}

// PutBack reports whether an update makes a separate invoice that was being
// sent Manual again, which only billing does.
func PutBack(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) bool {
	return oldDraft != nil && oldDraft.Spec.Send == billingv1alpha1.InvoiceDraftSendNow &&
		newDraft.Spec.Send == billingv1alpha1.InvoiceDraftSendManual
}

// BillingLinesChanged reports whether an update adds, changes, removes or
// reorders billing's lines, which only billing's controller may do.
func BillingLinesChanged(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) bool {
	var oldLines []billingv1alpha1.InvoiceLine
	if oldDraft != nil {
		oldLines = BillingLines(oldDraft.Spec.Lines)
	}
	return !apiequality.Semantic.DeepEqual(oldLines, BillingLines(newDraft.Spec.Lines))
}

// BillingLines is the lines billing writes, in order.
func BillingLines(lines []billingv1alpha1.InvoiceLine) []billingv1alpha1.InvoiceLine {
	var out []billingv1alpha1.InvoiceLine
	for _, l := range lines {
		if IsBillingLine(l) {
			out = append(out, l)
		}
	}
	return out
}

// ValidateInvoiceDraftCreate validates a new invoice draft: dated at
// midnight UTC, billing lines only from billing's controller, and not
// released, since it isn't held. Only billing makes the upcoming invoice;
// staff make separate ones, under a name that isn't an upcoming invoice's.
func ValidateInvoiceDraftCreate(d *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	date := d.Spec.Date.UTC()
	if !date.Equal(date.Truncate(24 * time.Hour)) {
		errs = append(errs, field.Invalid(field.NewPath("spec", "date"), d.Spec.Date.Format(time.RFC3339),
			"must be midnight UTC"))
	}
	if d.Spec.Release || d.Spec.ReleaseGeneration != 0 {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "only a held draft can be released"))
	}
	if d.Spec.SendGeneration != 0 {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "sendGeneration"), "it's set when a draft that bills services is sent"))
	}
	if len(d.Spec.Services) > 0 && d.Spec.Send != billingv1alpha1.InvoiceDraftSendManual {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "services"),
			"services are invoiced now on a separate invoice: make it Manual, look at the lines billing adds, then change it to Now"))
	}
	if !IsSeparateInvoice(d) {
		if d.Spec.DaysUntilDue != nil {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "daysUntilDue"),
				"the upcoming invoice is due by the account's payment terms; only a separate invoice has its own due date"))
		}
		if !opts.CanWriteBillingLines {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "send"),
				"only billing makes an account's upcoming invoice, sent on its date; a separate invoice is Manual, until it's ready to send, or Now"))
		}
	} else if date, ok := strings.CutPrefix(d.Name, d.Spec.BillingAccountRef.Name+"-"); ok {
		if _, err := time.Parse(time.DateOnly, date); err == nil {
			errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), d.Name,
				"is what billing calls the account's upcoming invoice for that date; use another name"))
		}
	}
	errs = append(errs, validateSeparateInvoiceLines(d)...)
	errs = append(errs, validateInvoiceDraftLines(nil, d, opts)...)
	return errs
}

// validateSeparateInvoiceLines checks a separate invoice fits on one
// invoice, and has something on it once it's being sent.
func validateSeparateInvoiceLines(d *billingv1alpha1.InvoiceDraft) field.ErrorList {
	if !IsSeparateInvoice(d) {
		return nil
	}
	lines := field.NewPath("spec", "lines")
	switch n := len(d.Spec.Lines); {
	case n > MaxInvoiceLines:
		return field.ErrorList{field.TooMany(lines, n, MaxInvoiceLines)}
	case n == 0 && d.Spec.Send == billingv1alpha1.InvoiceDraftSendNow:
		return field.ErrorList{field.Required(lines, "there's nothing on the invoice to send")}
	}
	return nil
}

// ValidateInvoiceDraftUpdate validates a change to an invoice draft. Its
// lines change only while it's a Draft, or an account's invoice that's held
// and not released, billing's lines only by billing's controller, and only a
// held draft can be released.
func ValidateInvoiceDraftUpdate(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	lines := field.NewPath("spec", "lines")

	switch oldDraft.Status.Phase {
	case "", billingv1alpha1.InvoiceDraftPhaseDraft:
		errs = append(errs, validateInvoiceDraftLines(oldDraft, newDraft, opts)...)
		errs = append(errs, validateSeparateInvoiceLines(newDraft)...)
		if oldDraft.Spec.Send == billingv1alpha1.InvoiceDraftSendNow &&
			!apiequality.Semantic.DeepEqual(oldDraft.Spec.Lines, newDraft.Spec.Lines) {
			errs = append(errs, field.Forbidden(lines, "the invoice is being sent, so its lines can't change"))
		}
	default:
		switch changed := !apiequality.Semantic.DeepEqual(oldDraft.Spec.Lines, newDraft.Spec.Lines); {
		case !changed:
		case oldDraft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || IsSeparateInvoice(oldDraft):
			errs = append(errs, field.Forbidden(lines,
				"a draft's lines can't change once it's "+string(oldDraft.Status.Phase)))
		case oldDraft.Spec.Release || newDraft.Spec.Release:
			errs = append(errs, field.Forbidden(lines,
				"a held draft's lines can't change once it's released; change them first, then release it"))
		default:
			errs = append(errs, validateInvoiceDraftLines(oldDraft, newDraft, opts)...)
		}
	}

	if date := newDraft.Spec.Date.UTC(); !date.Equal(oldDraft.Spec.Date.UTC()) {
		fldPath := field.NewPath("spec", "date")
		switch building := oldDraft.Status.Phase == "" || oldDraft.Status.Phase == billingv1alpha1.InvoiceDraftPhaseDraft; {
		case !building || IsSeparateInvoice(oldDraft) || !opts.CanWriteBillingLines:
			errs = append(errs, field.Forbidden(fldPath,
				"an invoice's date can't be changed: only billing moves an upcoming one, when the account's invoice day moves"))
		case !date.Equal(date.Truncate(24 * time.Hour)):
			errs = append(errs, field.Invalid(fldPath, newDraft.Spec.Date.Format(time.RFC3339), "must be midnight UTC"))
		}
	}

	if !equalDays(oldDraft.Spec.DaysUntilDue, newDraft.Spec.DaysUntilDue) && oldDraft.Spec.Send != billingv1alpha1.InvoiceDraftSendManual {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "daysUntilDue"),
			"only a separate invoice that hasn't been sent can have its due date changed"))
	}

	putBack := PutBack(oldDraft, newDraft) && opts.CanWriteBillingLines && BillsServicesNow(oldDraft) &&
		(oldDraft.Status.Phase == "" || oldDraft.Status.Phase == billingv1alpha1.InvoiceDraftPhaseDraft)
	if from, to := invoiceDraftSend(oldDraft), invoiceDraftSend(newDraft); from != to && !putBack &&
		(from != billingv1alpha1.InvoiceDraftSendManual || to != billingv1alpha1.InvoiceDraftSendNow) {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "send"),
			fmt.Sprintf("can't change from %s to %s: only a Manual invoice changes, to Now, to send it", from, to)))
	}

	errs = append(errs, validateInvoiceDraftServices(oldDraft, newDraft, putBack)...)

	if newDraft.Spec.Release && !oldDraft.Spec.Release && oldDraft.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "only a held draft can be released"))
	}
	errs = append(errs, validateInvoiceDraftRelease(oldDraft, newDraft)...)
	if !newDraft.Spec.Release && oldDraft.Spec.Release {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "release"), "a release can't be taken back"))
	}
	return errs
}

// validateInvoiceDraftRelease checks a release is of the draft as it is now.
// Billing keeps a held draft up to date, so without it an invoice could go
// out with other amounts, and other reasons to hold it, than staff saw. The
// API server runs this again on the latest draft when a write races another,
// so nothing can change in between.
func validateInvoiceDraftRelease(oldDraft, newDraft *billingv1alpha1.InvoiceDraft) field.ErrorList {
	release, generation := field.NewPath("spec", "release"), field.NewPath("spec", "releaseGeneration")
	if !newDraft.Spec.Release || oldDraft.Spec.Release {
		if newDraft.Spec.ReleaseGeneration != oldDraft.Spec.ReleaseGeneration {
			return field.ErrorList{field.Forbidden(generation, "it's set once, when the draft is released")}
		}
		return nil
	}
	var errs field.ErrorList
	switch {
	case newDraft.Spec.ReleaseGeneration == 0:
		errs = append(errs, field.Required(generation, "a release names the metadata.generation of the draft it's for"))
	case newDraft.Spec.ReleaseGeneration != oldDraft.Generation:
		errs = append(errs, field.Invalid(generation, newDraft.Spec.ReleaseGeneration,
			fmt.Sprintf("the invoice has changed since: it's at generation %d; look at it again, then release it", oldDraft.Generation)))
	case oldDraft.Status.ObservedGeneration != oldDraft.Generation:
		errs = append(errs, field.Forbidden(release, "billing is still checking the invoice's latest lines; release it once it has"))
	}
	if n := len(newDraft.Spec.Lines); n > MaxInvoiceLines {
		errs = append(errs, field.Forbidden(release,
			fmt.Sprintf("it has %d lines and an invoice takes %d; take lines off it first", n, MaxInvoiceLines)))
	}
	return errs
}

// validateInvoiceDraftServices checks a change to the services a separate
// invoice bills, and that one that bills services is sent as staff saw it:
// billing keeps its lines up to date, so without sendGeneration another
// period, or another amount, could go out.
func validateInvoiceDraftServices(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, putBack bool) field.ErrorList {
	var errs field.ErrorList
	services, generation := field.NewPath("spec", "services"), field.NewPath("spec", "sendGeneration")
	changed := !apiequality.Semantic.DeepEqual(oldDraft.Spec.Services, newDraft.Spec.Services)
	sending := oldDraft.Spec.Send == billingv1alpha1.InvoiceDraftSendManual && newDraft.Spec.Send == billingv1alpha1.InvoiceDraftSendNow
	switch {
	case !changed:
	case !IsSeparateInvoice(oldDraft):
		errs = append(errs, field.Forbidden(services, "the upcoming invoice bills every service already; only a separate invoice names them"))
	case sending:
		errs = append(errs, field.Forbidden(services, "billing hasn't written the lines of these services yet; look at them first, then send it"))
	case oldDraft.Spec.Send != billingv1alpha1.InvoiceDraftSendManual:
		errs = append(errs, field.Forbidden(services, "the invoice is being sent, or has been, so its services can't change"))
	}

	if !sending || !BillsServicesNow(newDraft) {
		if newDraft.Spec.SendGeneration != oldDraft.Spec.SendGeneration && (!putBack || newDraft.Spec.SendGeneration != 0) {
			errs = append(errs, field.Forbidden(generation, "it's set once, when a draft that bills services is sent"))
		}
		return errs
	}
	switch {
	case newDraft.Spec.SendGeneration == 0:
		errs = append(errs, field.Required(generation, "sending an invoice that bills services names the metadata.generation of the draft it's for"))
	case newDraft.Spec.SendGeneration != oldDraft.Generation:
		errs = append(errs, field.Invalid(generation, newDraft.Spec.SendGeneration,
			fmt.Sprintf("the invoice has changed since: it's at generation %d; look at it again, then send it", oldDraft.Generation)))
	case oldDraft.Status.ObservedGeneration != oldDraft.Generation:
		errs = append(errs, field.Forbidden(field.NewPath("spec", "send"), "billing is still writing the invoice's lines; send it once it has"))
	default:
		billed := map[string]bool{}
		for _, l := range BillingLines(newDraft.Spec.Lines) {
			billed[l.ServiceKey] = true
		}
		for i, s := range newDraft.Spec.Services {
			if !billed[s.Key] {
				errs = append(errs, field.Invalid(services.Index(i).Child("key"), s.Key, "has nothing left to invoice; take it off the invoice first"))
			}
		}
	}
	return errs
}

// ValidateInvoiceDraftServiceKeys checks the services a separate invoice
// bills are the account's: fees on an Offer it's on or has been on, for an
// account whose invoices billing builds.
func ValidateInvoiceDraftServiceKeys(ctx context.Context, c client.Reader, d *billingv1alpha1.InvoiceDraft) field.ErrorList {
	services := field.NewPath("spec", "services")
	var entitlements billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &entitlements, client.InNamespace(d.Namespace)); err != nil {
		return field.ErrorList{field.InternalError(services, fmt.Errorf("listing billing entitlements: %w", err))}
	}
	var be *billingv1alpha1.BillingEntitlement
	for i := range entitlements.Items {
		if e := &entitlements.Items[i]; e.Spec.BillingAccountRef.Name == d.Spec.BillingAccountRef.Name && e.DeletionTimestamp.IsZero() {
			be = e
		}
	}
	if be == nil || !apimeta.IsStatusConditionTrue(be.Status.Conditions, billingv1alpha1.BillingEntitlementConditionInvoiceRun) {
		return field.ErrorList{field.Forbidden(services, fmt.Sprintf(
			"billing doesn't build billing account %q's invoices yet (condition %s on its entitlement), so it can't invoice its services",
			d.Spec.BillingAccountRef.Name, billingv1alpha1.BillingEntitlementConditionInvoiceRun))}
	}

	// The latest Offer first: it nearly always has them all.
	missing := map[string]bool{}
	for _, s := range d.Spec.Services {
		missing[s.Key] = true
	}
	for i := len(be.Status.Offers) - 1; i >= 0 && len(missing) > 0; i-- {
		var offer billingv1alpha1.Offer
		if err := c.Get(ctx, types.NamespacedName{Name: be.Status.Offers[i].Name}, &offer); err != nil {
			return field.ErrorList{field.InternalError(services, fmt.Errorf("reading offer %s: %w", be.Status.Offers[i].Name, err))}
		}
		for _, sp := range offer.Spec.ServicePricings {
			if sp.Spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
				delete(missing, SnapshotServiceKey(sp))
			}
		}
	}
	var errs field.ErrorList
	for i, s := range d.Spec.Services {
		if missing[s.Key] {
			errs = append(errs, field.Invalid(services.Index(i).Child("key"), s.Key,
				fmt.Sprintf("isn't a recurring or one-time fee of billing account %q's; usage is invoiced on its own invoice", d.Spec.BillingAccountRef.Name)))
		}
	}
	return errs
}

// invoiceDraftSend is when a draft is sent, with the default filled in.
func invoiceDraftSend(d *billingv1alpha1.InvoiceDraft) billingv1alpha1.InvoiceDraftSend {
	if d.Spec.Send == "" {
		return billingv1alpha1.InvoiceDraftSendOnDate
	}
	return d.Spec.Send
}

// ValidateSeparateInvoice checks that a new separate invoice can be sent:
// its billing account is in USD and has its invoices written to Stripe, and
// no invoice already has its name, which the one sent from it takes. It
// returns the account when it could be read.
func ValidateSeparateInvoice(ctx context.Context, c client.Reader, d *billingv1alpha1.InvoiceDraft) (*billingv1alpha1.BillingAccount, field.ErrorList) {
	fldPath := field.NewPath("spec", "billingAccountRef", "name")
	account, errs := getReferencedBillingAccount(ctx, c, d.Namespace, d.Spec.BillingAccountRef.Name)
	if account != nil {
		if account.Spec.CurrencyCode != "USD" {
			errs = append(errs, field.Invalid(fldPath, account.Name,
				fmt.Sprintf("billing account %q is billed in %s; invoices are USD only", account.Name, account.Spec.CurrencyCode)))
		}
		if !apimeta.IsStatusConditionTrue(account.Status.Conditions, billingv1alpha1.BillingAccountConditionInvoiceWriterReady) {
			errs = append(errs, field.Forbidden(fldPath, fmt.Sprintf(
				"billing account %q can't be sent an invoice yet: its invoices aren't written by the invoice writer (condition %s)",
				account.Name, billingv1alpha1.BillingAccountConditionInvoiceWriterReady)))
		}
	}
	if d.Name != "" {
		var existing billingv1alpha1.Invoice
		err := c.Get(ctx, types.NamespacedName{Namespace: d.Namespace, Name: d.Name}, &existing)
		switch {
		case err == nil:
			errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), d.Name, "an invoice already has this name; use another"))
		case !apierrors.IsNotFound(err):
			errs = append(errs, field.InternalError(field.NewPath("metadata", "name"), fmt.Errorf("looking for an invoice with this name: %w", err)))
		}
	}
	return account, errs
}

// ValidateInvoiceDraftDueDate checks a separate invoice's own due date: only
// for an account on payment terms. One that pays by card is charged straight
// away, so its invoices have no due date to change.
func ValidateInvoiceDraftDueDate(d *billingv1alpha1.InvoiceDraft, account *billingv1alpha1.BillingAccount) field.ErrorList {
	if d.Spec.DaysUntilDue == nil || account == nil || accountSentInvoices(account) {
		return nil
	}
	return field.ErrorList{field.Invalid(field.NewPath("spec", "daysUntilDue"), *d.Spec.DaysUntilDue, fmt.Sprintf(
		"billing account %q isn't on payment terms, so its invoices are charged to its payment method straight away and have no due date", account.Name))}
}

// ValidateInvoiceDraftDelete refuses to delete a draft once it's frozen:
// it's the record of what was billed, and billing works out what's still
// owed from it, so deleting one would bill its periods again. Staff can
// discard a separate invoice until they send it. A draft goes with its
// account or namespace.
func ValidateInvoiceDraftDelete(ctx context.Context, c client.Reader, d *billingv1alpha1.InvoiceDraft) field.ErrorList {
	switch d.Status.Phase {
	case "", billingv1alpha1.InvoiceDraftPhaseDraft:
		return nil
	}
	going, err := DeletedWithParent(ctx, c, d, d.Spec.BillingAccountRef.Name)
	switch {
	case err != nil:
		return field.ErrorList{field.InternalError(field.NewPath("spec", "billingAccountRef", "name"), err)}
	case going:
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("metadata"),
		"it's "+string(d.Status.Phase)+", and it's the record of what was billed, so it can't be deleted")}
}

func validateInvoiceDraftLines(oldDraft, newDraft *billingv1alpha1.InvoiceDraft, opts InvoiceDraftOptions) field.ErrorList {
	var errs field.ErrorList
	lines := field.NewPath("spec", "lines")
	for i, l := range newDraft.Spec.Lines {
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
