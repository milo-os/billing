// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// accountRun is what a run knows about an account, whichever of its
// invoices it builds.
type accountRun struct {
	be  *billingv1alpha1.BillingEntitlement
	now time.Time
	// own and since are set for an account billing has invoiced from the
	// start: see invoicedSince.
	own   bool
	since time.Time
	// billedBefore is when OpenMeter stopped billing the account, and
	// usageStart where the usage billing bills starts.
	billedBefore, usageStart time.Time
	services                 []invoicerun.Service
	pricings                 map[string]billingv1alpha1.ServicePricingSnapshot
	// offers is the Offers in the account's history, by name, and
	// children its child services on any of them.
	offers   map[string]*billingv1alpha1.Offer
	children []invoicerun.Child
	// history is the Offers the run bills from, oldest first, with the one
	// the account is moving onto, or a preview proposes, last.
	history []invoicerun.OfferAt
	// places is what customers call each Location the services are at.
	places map[string]string
	// separate is the account's separate invoices that bill services. What
	// the frozen ones bill, its own invoices don't.
	separate []billingv1alpha1.InvoiceDraft
	// voided is the names of the drafts whose Invoice was voided.
	voided map[string]bool
}

// builtInvoice is an account's invoice for a date, as a run works it out.
type builtInvoice struct {
	date, periodStart time.Time
	lines             []invoicerun.Line
	draftLines        []billingv1alpha1.InvoiceLine
	periods           []invoicerun.Period
	usage             []invoicerun.PricedUsage
	// overage is the child services' overage measured for it, and billed
	// what invoices before it billed.
	overage []invoicerun.PricedUsage
	billed  []invoicerun.BilledLine
	// childPeriods is the master periods child services were measured over,
	// and unmeasured the ones staff should look at (see
	// InvoiceDraftHoldChildNotMeasured).
	childPeriods, unmeasured []invoicerun.ChildPeriod
	// usageThrough is how far the usage is complete, and usageErr why there
	// isn't any.
	usageThrough time.Time
	usageErr     error
	// first is set for the account's first invoice, when billing has
	// invoiced it from the start.
	first bool
}

// openHeld reports whether a held invoice is still being kept up to date:
// not released, and not waiting for OpenMeter to stop.
func openHeld(d *billingv1alpha1.InvoiceDraft) bool {
	return d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseHeld && !d.Spec.Release &&
		!hasHold(d, InvoiceDraftHoldOpenMeterNotStopped)
}

// usageToBill is the usage an invoice for date bills: all of it but what a
// held invoice before it is still taking. Usage that arrives for that one's
// periods goes on it when it's next brought up to date, so billing it as
// late usage here as well would charge it twice. The checks still see it
// all.
func usageToBill(usage []invoicerun.PricedUsage, drafts []billingv1alpha1.InvoiceDraft, date time.Time) []invoicerun.PricedUsage {
	var heldTo time.Time
	for i := range drafts {
		if d := drafts[i].Spec.Date.UTC(); openHeld(&drafts[i]) && d.Before(date) && d.After(heldTo) {
			heldTo = d
		}
	}
	var out []invoicerun.PricedUsage
	for _, u := range usage {
		if u.Period.End.After(heldTo) {
			out = append(out, u)
		}
	}
	return out
}

// build works out the account's invoice for date, from what the drafts
// before it billed.
func (r *InvoiceRunReconciler) build(ctx context.Context, run *accountRun, drafts []billingv1alpha1.InvoiceDraft, date time.Time) (*builtInvoice, error) {
	invoiced := slices.DeleteFunc(invoiceDates(drafts), func(d time.Time) bool { return !d.Before(date) })
	inv := &builtInvoice{date: date, first: run.own && len(invoiced) == 0, periodStart: invoicerun.PreviousInvoiceDate(date, invoiced)}
	if inv.first && run.since.Before(date) {
		inv.periodStart = run.since
	}
	inv.periods = invoicerun.UsagePeriods(date, run.usageStart, invoiced, run.reopened(drafts, date))
	account := types.NamespacedName{Namespace: run.be.Namespace, Name: run.be.Spec.BillingAccountRef.Name}
	var rates map[string]usageRate
	billed := run.billed(drafts, date)
	inv.usage, rates, inv.usageThrough, inv.usageErr = r.priceUsage(ctx, account, inv.periods, run.be.Status.Offers, run.pricings,
		childKeysByOffer(run.offers), billed)
	in := invoicerun.Input{
		Date:         date,
		InvoiceDay:   int(run.be.Spec.InvoiceDay),
		EarlierDays:  earlierDays(run.be),
		Services:     run.services,
		BilledBefore: run.billedBefore,
	}
	in.Billed = billed
	over, err := r.priceOverage(ctx, account,
		in.ChildPeriods(run.usageStart, run.children, invoiced, run.reopened(drafts, date), run.reopenedOverage(drafts, date)), run, in.Billed, rates)
	if err != nil {
		over = &overage{}
		if inv.usageErr == nil {
			inv.usageErr = err
		}
	}
	inv.childPeriods, inv.unmeasured, inv.overage, inv.billed = over.measured, over.unmeasured, over.usage, billed
	if through := over.complete; !through.IsZero() && (inv.usageThrough.IsZero() || through.Before(inv.usageThrough)) {
		inv.usageThrough = through
	}

	in.Usage = usageToBill(append(slices.Clone(inv.usage), over.usage...), drafts, date)
	inv.lines, err = invoicerun.Lines(in)
	if err != nil {
		return nil, fmt.Errorf("working out the invoice for %s: %w", date.Format(time.DateOnly), err)
	}
	inv.draftLines = invoiceLines(inv.lines, run, rates)
	return inv, nil
}

// complete reports whether the usage the invoice bills is all in. With no
// usage period on it, such as the first invoice after the switch, there's
// none to wait for.
func (inv *builtInvoice) complete() bool {
	return len(inv.periods) == 0 && len(inv.childPeriods) == 0 || !inv.usageThrough.Before(inv.date)
}

// missingDays is the hold of an invoice whose usage isn't all in.
func (inv *builtInvoice) missingDays() billingv1alpha1.InvoiceDraftHold {
	msg := fmt.Sprintf("usage is complete through %s, not the invoice date", inv.usageThrough.Format(time.RFC3339))
	if inv.usageErr != nil {
		msg = "usage couldn't be priced: " + inv.usageErr.Error()
	}
	return billingv1alpha1.InvoiceDraftHold{Check: InvoiceDraftHoldMissingDays, Message: msg}
}

// status is draft's status with what was built on it, with no holds and
// its phase as it was.
func (inv *builtInvoice) status(draft *billingv1alpha1.InvoiceDraft, now time.Time) *billingv1alpha1.InvoiceDraftStatus {
	status := draft.Status.DeepCopy()
	status.Total = draftTotal(draft.Spec.Lines)
	from := metav1.NewTime(inv.periodStart)
	if len(inv.periods) == 0 {
		// It bills no usage, only what's charged in advance from its date.
		from = metav1.NewTime(inv.date)
	}
	status.PeriodStart = &from
	built := metav1.NewTime(now)
	status.BuiltAt = &built
	status.ObservedGeneration = draft.Generation
	status.Holds = nil
	if !inv.usageThrough.IsZero() {
		through := metav1.NewTime(inv.usageThrough)
		status.UsageCompleteThrough = &through
	}
	return status
}

// holds is why an invoice whose usage is all in looks wrong.
func (r *InvoiceRunReconciler) holds(inv *builtInvoice) []billingv1alpha1.InvoiceDraftHold {
	var out []billingv1alpha1.InvoiceDraftHold
	for _, f := range invoicerun.Check(invoicerun.CheckInput{
		Lines: inv.lines, Usage: inv.usage, Periods: inv.periods, First: inv.first, Overage: inv.overage, Billed: inv.billed,
	}, r.Limits) {
		out = append(out, billingv1alpha1.InvoiceDraftHold{Check: f.Check, Message: f.Message})
	}
	if len(inv.unmeasured) > 0 {
		out = append(out, unmeasuredHold(inv.unmeasured))
	}
	return out
}

// rebuildHeld keeps the account's held invoices up to date, oldest first,
// so what staff release is what's owed: usage that's put right is put right
// on the invoice, and days that were missing are added. drafts is updated
// with them, so the invoices after them bill the rest.
//
// An invoice held only for missing days goes out by itself once they're in
// and it passes the checks. Any other waits for staff, even when there's
// nothing wrong with it any more: they may be part way through it. One
// waiting for OpenMeter to stop isn't built again, since staff first credit
// what OpenMeter billed as well: only its total follows their lines.
//
// It returns the first it couldn't bring up to date, because its usage
// can't be read. What the invoices after that one owe isn't known until it
// is, so none of them may go out.
func (r *InvoiceRunReconciler) rebuildHeld(ctx context.Context, run *accountRun, drafts []billingv1alpha1.InvoiceDraft) (behind *billingv1alpha1.InvoiceDraft, err error) {
	for i := range drafts {
		held := &drafts[i]
		if held.Status.Phase != billingv1alpha1.InvoiceDraftPhaseHeld || held.Spec.Release {
			continue
		}
		if hasHold(held, InvoiceDraftHoldOpenMeterNotStopped) {
			if err := r.addUp(ctx, held); err != nil {
				return nil, err
			}
			continue
		}
		inv, err := r.build(ctx, run, drafts, held.Spec.Date.UTC())
		if err != nil {
			return nil, err
		}
		if inv.usageErr != nil || (!inv.complete() && !onlyMissingDays(held)) {
			// Leave what's on it and why it's held, rather than take its
			// usage off.
			log.FromContext(ctx).Info("couldn't bring a held invoice up to date", "invoiceDraft", held.Name, "reason", inv.missingDays().Message)
			return held, r.addUp(ctx, held)
		}
		draft, err := r.writeDraft(ctx, run.be, held, inv.date, inv.draftLines)
		if err != nil {
			return nil, err
		}
		status := inv.status(draft, run.now)
		switch {
		case !inv.complete():
			status.Holds = []billingv1alpha1.InvoiceDraftHold{inv.missingDays()}
		default:
			status.Holds = r.holds(inv)
			if n := len(draft.Spec.Lines); n > validation.MaxInvoiceLines {
				status.Holds = append(status.Holds, tooManyLines(n))
			}
			switch {
			case len(status.Holds) > 0 || !onlyMissingDays(held):
			case openMeterStops(run.be):
				status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
			default:
				status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: InvoiceDraftHoldOpenMeterNotStopped, Message: openMeterHoldMessage(run.be)}}
			}
		}
		if status.Phase != held.Status.Phase || status.Total != held.Status.Total || !apiequality.Semantic.DeepEqual(status.Holds, held.Status.Holds) {
			log.FromContext(ctx).Info("brought a held invoice up to date", "invoiceDraft", draft.Name, "phase", status.Phase,
				"holds", len(status.Holds), "total", status.Total)
		}
		draft.Status = *status
		if err := r.client.Status().Update(ctx, draft); err != nil {
			return nil, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
		}
		drafts[i] = *draft
	}
	return nil, nil
}

// addUp brings the total of a held draft that isn't built again up to date
// with its lines, after staff changed theirs.
func (r *InvoiceRunReconciler) addUp(ctx context.Context, d *billingv1alpha1.InvoiceDraft) error {
	total := draftTotal(d.Spec.Lines)
	if d.Status.Total == total && d.Status.ObservedGeneration == d.Generation {
		return nil
	}
	d.Status.Total, d.Status.ObservedGeneration = total, d.Generation
	if err := r.client.Status().Update(ctx, d); err != nil {
		return fmt.Errorf("updating invoice draft %s: %w", d.Name, err)
	}
	return nil
}

// onlyMissingDays reports whether a draft was held for nothing but usage
// that wasn't in yet.
func onlyMissingDays(d *billingv1alpha1.InvoiceDraft) bool {
	for _, h := range d.Status.Holds {
		if h.Check != InvoiceDraftHoldMissingDays {
			return false
		}
	}
	return len(d.Status.Holds) > 0
}
