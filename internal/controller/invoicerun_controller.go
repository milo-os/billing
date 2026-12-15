// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// InvoiceRunAccountLabel names the billing account on the invoice drafts
// billing builds.
const InvoiceRunAccountLabel = "billing.miloapis.com/billing-account"

const (
	// defaultInvoiceRunRebuild is how often an upcoming draft is built
	// again before its date.
	defaultInvoiceRunRebuild = time.Hour
	// defaultInvoiceRunUsageWait is how long after its date a draft waits
	// for the usage pipeline before it's held instead.
	defaultInvoiceRunUsageWait = 48 * time.Hour
)

// UsagePricer prices an account's usage over a usage period, from the
// Offers that applied to each part of it: a priced UsageQuery.
type UsagePricer interface {
	PriceUsage(ctx context.Context, account types.NamespacedName, period invoicerun.Period,
		offers []usagev1alpha1.UsagePricingOffer) (lines []usagev1alpha1.PricedUsageLine, completeThrough time.Time, err error)
}

// InvoiceRunReconciler keeps each account's upcoming InvoiceDraft up to
// date, and freezes it on its date. InvoiceSendReconciler sends it.
//
// For each BillingEntitlement it:
//  1. switches the account, once: its invoice day has to be the day
//     OpenMeter bills it on, and its switch date, the first invoice date
//     from then, and when it switched are recorded on the entitlement;
//  2. works out the next invoice date: a month after the last frozen
//     draft's, or the switch date before any;
//  3. builds the lines due on it with internal/invoicerun, from the
//     account's Offers over time, its usage priced by the usage provider,
//     and the lines on its frozen drafts;
//  4. writes them to the draft named <account>-<date>, keeping staff
//     lines;
//  5. moves charges OpenMeter won't invoice any more onto the draft, or onto
//     a separate invoice when they were to be invoiced now;
//  6. on the date, once usage is complete, freezes the draft and moves on
//     to the next. A draft still waiting for usage after a while is held.
type InvoiceRunReconciler struct {
	client client.Client
	Usage  UsagePricer
	// Rebuild and UsageWait default to defaultInvoiceRunRebuild and
	// defaultInvoiceRunUsageWait.
	Rebuild   time.Duration
	UsageWait time.Duration
	now       func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=writeBillingLines
// +kubebuilder:rbac:groups=usage.billing.miloapis.com,resources=usagequeries,verbs=create

// Reconcile builds an account's upcoming invoice.
func (r *InvoiceRunReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var be billingv1alpha1.BillingEntitlement
	if err := r.client.Get(ctx, req.NamespacedName, &be); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !be.DeletionTimestamp.IsZero() || len(be.Status.Offers) == 0 {
		// The entitlement controller records the account's first Offer.
		return ctrl.Result{}, nil
	}
	now := nowFrom(r.now).UTC()
	account := be.Spec.BillingAccountRef.Name

	switchDate, switched := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
	if !switched {
		return r.switchAccount(ctx, &be, now)
	}
	first, err := time.Parse(time.DateOnly, switchDate)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reading the account's switch date %q: %w", switchDate, err)
	}
	// On every pass, not only when it switches: openmeter-provider writes
	// the entitlement's status at the same moment, and a write that loses
	// to it is made again here.
	if err := r.setCondition(ctx, &be, metav1.ConditionTrue, "Switched",
		fmt.Sprintf("billing builds the account's invoices from %s", switchDate)); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	invoiceDay := int(be.Spec.InvoiceDay)

	drafts, err := r.accountDrafts(ctx, be.Namespace, account)
	if err != nil {
		return ctrl.Result{}, err
	}
	date := nextInvoiceDate(drafts, first)

	offers, pricings, err := r.offerHistory(ctx, &be)
	if err != nil {
		return ctrl.Result{}, err
	}
	anchor, retry, err := r.periodAnchor(ctx, &be)
	if err != nil || retry > 0 {
		return ctrl.Result{RequeueAfter: retry}, err
	}
	services, err := invoicerun.ServicesFromOffers(offers, invoicerun.OpenMeterPeriods{Anchor: anchor, SwitchDate: first})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("building the account's services: %w", err)
	}

	// OpenMeter's last invoice, on the switch date, bills the usage
	// before it.
	usageStart := be.Status.Offers[0].From.Time
	if first.After(usageStart) {
		usageStart = first
	}
	periods := invoicerun.UsagePeriods(date, usageStart)
	usage, rates, complete, usageErr := r.priceUsage(ctx, types.NamespacedName{Namespace: be.Namespace, Name: account}, periods, be.Status.Offers, pricings)

	lines, err := invoicerun.Lines(invoicerun.Input{
		Date:         date,
		InvoiceDay:   invoiceDay,
		Services:     services,
		Usage:        usage,
		Billed:       billedLines(drafts, date),
		BilledBefore: first,
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("working out the invoice for %s: %w", date.Format(time.DateOnly), err)
	}

	draft, err := r.writeDraft(ctx, &be, date, invoiceLines(lines, services, pricings, rates))
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.moveCharges(ctx, account, draft, drafts); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	status := draft.Status.DeepCopy()
	status.Phase = billingv1alpha1.InvoiceDraftPhaseDraft
	status.Total = draftTotal(draft.Spec.Lines)
	built := metav1.NewTime(now)
	status.BuiltAt = &built
	status.ObservedGeneration = draft.Generation
	status.Holds = nil
	if !complete.IsZero() {
		through := metav1.NewTime(complete)
		status.UsageCompleteThrough = &through
	}

	result := ctrl.Result{RequeueAfter: r.rebuild()}
	if until := date.Sub(now); until > 0 && until < result.RequeueAfter {
		result.RequeueAfter = until
	}
	if !now.Before(date) {
		switch {
		// With no usage period on it, such as the first invoice after the
		// switch, there's no usage to wait for. Every invoice also waits for
		// openmeter-provider to report that OpenMeter's subscription ends
		// on the switch date, or has, or OpenMeter would bill the same
		// months.
		case usageErr == nil && (len(periods) == 0 || !complete.Before(date)) && openMeterStops(&be):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
			result = ctrl.Result{RequeueAfter: time.Second}
		case now.After(date.Add(r.usageWait())):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
			check, msg := "MissingDays", fmt.Sprintf("usage is complete through %s, not the invoice date", complete.Format(time.RFC3339))
			switch {
			case usageErr != nil:
				msg = "usage couldn't be priced: " + usageErr.Error()
			case len(periods) == 0 || !complete.Before(date):
				check, msg = InvoiceDraftHoldOpenMeterNotStopped, openMeterHoldMessage(&be)
			}
			status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: check, Message: msg}}
			result = ctrl.Result{}
		}
	}
	draft.Status = *status
	if err := r.client.Status().Update(ctx, draft); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
	}
	if usageErr != nil {
		logger.Info("built the upcoming invoice without usage", "invoiceDraft", draft.Name, "error", usageErr.Error())
	}
	logger.Info("built the upcoming invoice", "invoiceDraft", draft.Name, "phase", status.Phase,
		"lines", len(draft.Spec.Lines), "total", status.Total)
	return result, nil
}

const (
	// maxSwitchMonths is how far ahead an account's switch date is looked
	// for: far enough for every service billed annually to renew.
	maxSwitchMonths = 12
	// switchRetry is how soon an account that can't switch yet is tried
	// again.
	switchRetry = 10 * time.Minute

	// InvoiceDraftHoldOpenMeterNotStopped holds the first draft after the
	// switch when openmeter-provider hasn't reported that OpenMeter's
	// subscription ends on the switch date.
	InvoiceDraftHoldOpenMeterNotStopped = "OpenMeterNotStopped"

	// openMeterSubscriptionSynced is openmeter-provider's condition on a
	// BillingEntitlement, and the reasons billing reads from it.
	openMeterSubscriptionSynced      = "OpenMeterSubscriptionSynced"
	openMeterReasonSynced            = "Synced"
	openMeterReasonSwitchScheduled   = "InvoiceRunSwitchScheduled"
	openMeterReasonInvoicedByBilling = "InvoicedByBilling"
	openMeterReasonSwitchMissed      = "InvoiceRunSwitchMissed"
)

// openMeterHoldMessage says why a draft is held for OpenMeter, and what
// staff do before releasing it. A missed switch points at the live
// condition rather than quoting it: held drafts aren't rebuilt, and
// openmeter-provider only says what to credit once the subscription that
// ran past the switch date has ended and sent its last invoice.
func openMeterHoldMessage(be *billingv1alpha1.BillingEntitlement) string {
	c := apimeta.FindStatusCondition(be.Status.Conditions, openMeterSubscriptionSynced)
	if c != nil && c.Reason == openMeterReasonSwitchMissed {
		return "OpenMeter's subscription ran past the switch date, so OpenMeter invoices months this draft bills too, " +
			"and releasing it before they're credited bills them twice. Wait until the entitlement's " + openMeterSubscriptionSynced +
			" condition says what to credit, credit it and annotate the entitlement as the condition says, then release."
	}
	return "openmeter-provider hasn't reported that the account's OpenMeter subscription ends on the switch date, or has, so OpenMeter may invoice it too"
}

// openMeterInSync reports whether openmeter-provider says the account's
// OpenMeter subscription is in step with its current Offer.
func openMeterInSync(be *billingv1alpha1.BillingEntitlement) bool {
	c := apimeta.FindStatusCondition(be.Status.Conditions, openMeterSubscriptionSynced)
	return c != nil && c.Status == metav1.ConditionTrue && c.Reason == openMeterReasonSynced && c.ObservedGeneration == be.Generation
}

// openMeterStops reports whether openmeter-provider says the account's
// OpenMeter subscription ends on its switch date, or has.
func openMeterStops(be *billingv1alpha1.BillingEntitlement) bool {
	c := apimeta.FindStatusCondition(be.Status.Conditions, openMeterSubscriptionSynced)
	return c != nil && c.Status == metav1.ConditionTrue &&
		(c.Reason == openMeterReasonSwitchScheduled || c.Reason == openMeterReasonInvoicedByBilling)
}

// accountDrafts lists the account's invoice drafts that billing builds.
// Separate invoices staff make aren't among them: they don't move its
// invoice date.
func (r *InvoiceRunReconciler) accountDrafts(ctx context.Context, namespace, account string) ([]billingv1alpha1.InvoiceDraft, error) {
	var list billingv1alpha1.InvoiceDraftList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels{InvoiceRunAccountLabel: account}); err != nil {
		return nil, fmt.Errorf("listing invoice drafts: %w", err)
	}
	drafts := slices.DeleteFunc(list.Items, func(d billingv1alpha1.InvoiceDraft) bool { return validation.IsSeparateInvoice(&d) })
	sort.Slice(drafts, func(i, j int) bool { return drafts[i].Spec.Date.Before(&drafts[j].Spec.Date) })
	return drafts, nil
}

// nextInvoiceDate is the date of the invoice to build: a month after the
// last frozen draft's, or the account's switch date before any.
func nextInvoiceDate(drafts []billingv1alpha1.InvoiceDraft, switchDate time.Time) time.Time {
	next := switchDate
	for _, d := range drafts {
		if d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft && d.Status.Phase != "" {
			if after := invoicerun.NextInvoiceDate(d.Spec.Date.UTC()); after.After(next) {
				next = after
			}
		}
	}
	return next
}

// switchAccount moves an account onto invoices billing builds, from the
// first invoice date after today, its switch date, and records when it
// switched. openmeter-provider ends OpenMeter's subscription on the switch
// date, so OpenMeter's last invoice, that day, bills what was used before
// it, and billing's first, the same day, bills from it on. The invoice day
// has to be the day OpenMeter bills it on, so their periods meet: it's set
// from that day when unset, and an account whose days differ, or whose
// billing day isn't the 1st to the 28th, isn't switched.
func (r *InvoiceRunReconciler) switchAccount(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time) (ctrl.Result, error) {
	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: be.Spec.BillingAccountRef.Name}, &account); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	contract := runningContract(be)
	if contract != nil && contract.StartsAt.After(now) {
		return r.notSwitched(ctx, be, "ContractNotStarted",
			fmt.Sprintf("the contract starts on %s; the account switches once it has", contract.StartsAt.UTC().Format(time.DateOnly)),
			contract.StartsAt.Sub(now))
	}
	day := openMeterBillingDay(contract, &account)
	switch {
	case day > validation.MaxServiceBillingDay:
		return r.notSwitched(ctx, be, "BillingDayNotSupported",
			fmt.Sprintf("OpenMeter bills the account on the %d, and invoice days are the 1st to the 28th", day), 0)
	case be.Spec.InvoiceDay == 0:
		base := be.DeepCopy()
		be.Spec.InvoiceDay = day
		if err := r.client.Patch(ctx, be, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("setting the invoice day: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	case be.Spec.InvoiceDay != day:
		return r.notSwitched(ctx, be, "InvoiceDayMismatch",
			fmt.Sprintf("the invoice day is the %d and OpenMeter bills the account on the %d", be.Spec.InvoiceDay, day), 0)
	}

	// OpenMeter's subscription has to be the account's current Offer, so
	// what it bills before the switch date is what billing expects.
	if !openMeterInSync(be) {
		return r.notSwitched(ctx, be, "OpenMeterNotSynced",
			"waiting for openmeter-provider to report the account's OpenMeter subscription in step with its Offer", switchRetry)
	}

	// The first billing day after today (on the billing day itself,
	// OpenMeter may already have invoiced it) on which no service's period
	// runs across it, so each period is wholly OpenMeter's or billing's.
	offers, _, err := r.offerHistory(ctx, be)
	if err != nil {
		return ctrl.Result{}, err
	}
	anchor := openMeterPeriodAnchor(contract, &account)
	services, err := invoicerun.ServicesFromOffers(offers, invoicerun.OpenMeterPeriods{Anchor: anchor})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("building the account's services: %w", err)
	}
	today := now.Truncate(24 * time.Hour)
	switchDate := time.Date(today.Year(), today.Month(), int(day), 0, 0, 0, 0, time.UTC)
	if !switchDate.After(today) {
		switchDate = switchDate.AddDate(0, 1, 0)
	}
	var across []string
	for range maxSwitchMonths {
		across = across[:0]
		for _, svc := range services {
			if !invoicerun.NoPeriodAcross(svc, int(day), switchDate) {
				across = append(across, svc.Key)
			}
		}
		if len(across) == 0 {
			break
		}
		switchDate = switchDate.AddDate(0, 1, 0)
	}
	if len(across) > 0 {
		return r.notSwitched(ctx, be, "ServicesRenewOnOtherDays", fmt.Sprintf(
			"no billing day in the next %d months starts a new period for every service; these renew on other days: %s",
			maxSwitchMonths, strings.Join(across, ", ")), switchRetry)
	}
	// The Offer and contract are locked from switching to the switch date,
	// so the account switches only a month ahead of it: on the billing day
	// before it.
	if before := switchDate.AddDate(0, -1, 0); before.After(today) {
		return r.notSwitched(ctx, be, "WaitingForSwitchDate", fmt.Sprintf(
			"the first billing day that starts a new period for every service is %s; the account switches on %s, a month before",
			switchDate.Format(time.DateOnly), before.Format(time.DateOnly)), before.Sub(now)+time.Minute)
	}

	// A contract that stops before the switch date moves the account onto
	// another Offer in between: switch once it has.
	if stop := validation.ContractStopDate(contract, validation.AccountInvoiceDay(&account)); !stop.IsZero() && stop.Before(switchDate) {
		return r.notSwitched(ctx, be, "ContractStopsFirst", fmt.Sprintf(
			"the contract stops on %s, before the switch date %s; the account switches after it has",
			stop.UTC().Format(time.DateOnly), switchDate.Format(time.DateOnly)), stop.Sub(now)+time.Minute)
	}
	base := be.DeepCopy()
	if be.Annotations == nil {
		be.Annotations = map[string]string{}
	}
	be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation] = switchDate.Format(time.DateOnly)
	be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation] = anchor.Format(time.DateOnly)
	// Optimistically: if the Offer changed since this read, the switch is
	// worked out again rather than freezing openmeter-provider on terms it
	// hasn't applied.
	if err := r.client.Patch(ctx, be, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("recording the switch date: %w", err)
	}
	log.FromContext(ctx).Info("switched the account to invoices billing builds",
		"billingAccount", account.Name, "switchDate", switchDate.Format(time.DateOnly), "invoiceDay", day)
	// The next pass sets the InvoiceRun condition and builds the first draft.
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

// openMeterBillingDay is the day of the month OpenMeter bills an account
// on: its contract's billing day once the contract has started, and its
// invoice day otherwise.
func openMeterBillingDay(contract *billingv1alpha1.BillingContract, account *billingv1alpha1.BillingAccount) int32 {
	invoiceDay := validation.AccountInvoiceDay(account)
	if contract == nil {
		return invoiceDay
	}
	if day, ok := validation.ContractSetBillingDay(contract, invoiceDay); ok {
		return day
	}
	return int32(contract.StartsAt.UTC().Day())
}

// runningContract is the account's contract, nil without one or once it
// has stopped: from then OpenMeter bills the account as one without a
// contract, on its invoice day.
func runningContract(be *billingv1alpha1.BillingEntitlement) *billingv1alpha1.BillingContract {
	if _, stopped := be.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation]; stopped {
		return nil
	}
	return be.Spec.Contract
}

// openMeterPeriodAnchor is the date OpenMeter counts the periods of the
// account's recurring fees from, as openmeter-provider sets it: the start
// of a contract that bills on the day it starts, else the billing day in
// January 2025.
func openMeterPeriodAnchor(contract *billingv1alpha1.BillingContract, account *billingv1alpha1.BillingAccount) time.Time {
	if contract != nil {
		if _, set := validation.ContractSetBillingDay(contract, validation.AccountInvoiceDay(account)); !set {
			return contract.StartsAt.UTC().Truncate(24 * time.Hour)
		}
	}
	return time.Date(2025, time.January, int(openMeterBillingDay(contract, account)), 0, 0, 0, 0, time.UTC)
}

// periodAnchor is the date OpenMeter counted a switched account's fees
// from. An account switched before billing recorded it gets it now, while
// its contract can't have changed yet. retry is set when that has to be
// tried again.
func (r *InvoiceRunReconciler) periodAnchor(ctx context.Context, be *billingv1alpha1.BillingEntitlement) (anchor time.Time, retry time.Duration, err error) {
	if v, recorded := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation]; recorded {
		if anchor, err = time.Parse(time.DateOnly, v); err != nil {
			return time.Time{}, 0, fmt.Errorf("reading the date the account's fees are counted from %q: %w", v, err)
		}
		return anchor, 0, nil
	}
	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: be.Spec.BillingAccountRef.Name}, &account); err != nil {
		if apierrors.IsNotFound(err) {
			return time.Time{}, switchRetry, nil
		}
		return time.Time{}, 0, fmt.Errorf("reading the billing account: %w", err)
	}
	anchor = openMeterPeriodAnchor(runningContract(be), &account)
	base := be.DeepCopy()
	be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation] = anchor.Format(time.DateOnly)
	if err := r.client.Patch(ctx, be, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			return time.Time{}, time.Second, nil
		}
		return time.Time{}, 0, fmt.Errorf("recording the date the account's fees are counted from: %w", err)
	}
	return anchor, 0, nil
}

// notSwitched records why an account isn't switched, and looks again
// after retry, or when the entitlement or account changes.
func (r *InvoiceRunReconciler) notSwitched(ctx context.Context, be *billingv1alpha1.BillingEntitlement, reason, msg string, retry time.Duration) (ctrl.Result, error) {
	if err := r.setCondition(ctx, be, metav1.ConditionFalse, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: retry}, nil
}

func (r *InvoiceRunReconciler) setCondition(ctx context.Context, be *billingv1alpha1.BillingEntitlement, status metav1.ConditionStatus, reason, msg string) error {
	if !apimeta.SetStatusCondition(&be.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.BillingEntitlementConditionInvoiceRun, Status: status,
		ObservedGeneration: be.Generation, Reason: reason, Message: msg,
	}) {
		return nil
	}
	if err := r.client.Status().Update(ctx, be); err != nil {
		return fmt.Errorf("updating the entitlement's InvoiceRun condition: %w", err)
	}
	return nil
}

// offerHistory reads the Offers the account has been on, and every Offer
// line among them by pricing name.
func (r *InvoiceRunReconciler) offerHistory(ctx context.Context, be *billingv1alpha1.BillingEntitlement) (
	[]invoicerun.OfferAt, map[string]billingv1alpha1.ServicePricingSnapshot, error) {
	pricings := map[string]billingv1alpha1.ServicePricingSnapshot{}
	var out []invoicerun.OfferAt
	for _, o := range be.Status.Offers {
		var offer billingv1alpha1.Offer
		if err := r.client.Get(ctx, types.NamespacedName{Name: o.Name}, &offer); err != nil {
			return nil, nil, fmt.Errorf("reading offer %s: %w", o.Name, err)
		}
		at := invoicerun.OfferAt{Offer: &offer, From: o.From.Time}
		if o.MadeAt != nil {
			at.MadeAt = o.MadeAt.Time
		}
		out = append(out, at)
		for _, sp := range offer.Spec.ServicePricings {
			pricings[sp.Name] = sp
		}
	}
	return out, pricings, nil
}

// usageRate is a usage price's line metadata, by its key.
type usageRate struct {
	serviceKey, pricing, rate, unit, meter string
}

// priceUsage prices each usage period from the Offers over it. It returns
// the usage, each price's metadata, and how far usage is complete: the
// earliest any query reported.
func (r *InvoiceRunReconciler) priceUsage(ctx context.Context, account types.NamespacedName, periods []invoicerun.Period,
	history []billingv1alpha1.OfferPeriod, pricings map[string]billingv1alpha1.ServicePricingSnapshot) (
	[]invoicerun.PricedUsage, map[string]usageRate, time.Time, error) {
	rates := map[string]usageRate{}
	var (
		out      []invoicerun.PricedUsage
		complete time.Time
	)
	if r.Usage == nil {
		return nil, rates, complete, fmt.Errorf("no usage provider")
	}
	for _, p := range periods {
		lines, through, err := r.Usage.PriceUsage(ctx, account, p, offersOver(history, p))
		if err != nil {
			return nil, rates, complete, err
		}
		if complete.IsZero() || through.Before(complete) {
			complete = through
		}
		for _, l := range lines {
			rate := ""
			if l.Match != nil {
				rate = l.Match.Dimension + "=" + l.Match.Value
			}
			key := l.ServiceKey
			if rate != "" {
				key += "/" + rate
			}
			before, ok1 := new(big.Rat).SetString(l.AmountBeforeDiscounts)
			discount, ok2 := new(big.Rat).SetString(l.DiscountAmount)
			if !ok1 || !ok2 {
				return nil, rates, complete, fmt.Errorf("usage line %s: amounts %q and %q aren't decimals", key, l.AmountBeforeDiscounts, l.DiscountAmount)
			}
			out = append(out, invoicerun.PricedUsage{
				Key: key, Quantity: l.Quantity,
				// Usage priced for a part of a period under one Offer is
				// billed for that part.
				Period:                invoicerun.Period{Start: l.StartTime.UTC(), End: l.EndTime.UTC()},
				AmountBeforeDiscounts: before,
				Discount:              discount,
			})
			unit := l.Unit
			if sp, ok := pricings[l.ServicePricing]; ok && unit == "" {
				unit = sp.Spec.PricingUnit
			}
			rates[key] = usageRate{serviceKey: l.ServiceKey, pricing: l.ServicePricing, rate: rate, unit: unit, meter: l.MeterDefinition}
		}
	}
	return out, rates, complete, nil
}

// offersOver is the Offers that applied to each part of a period, from
// the account's history, covering it exactly.
func offersOver(history []billingv1alpha1.OfferPeriod, p invoicerun.Period) []usagev1alpha1.UsagePricingOffer {
	var out []usagev1alpha1.UsagePricingOffer
	for i, o := range history {
		start, end := o.From.UTC(), p.End
		if i+1 < len(history) {
			end = history[i+1].From.UTC()
		}
		if start.Before(p.Start) || i == 0 {
			start = p.Start
		}
		if end.After(p.End) {
			end = p.End
		}
		if !start.Before(end) {
			continue
		}
		out = append(out, usagev1alpha1.UsagePricingOffer{Name: o.Name, StartTime: metav1.NewTime(start), EndTime: metav1.NewTime(end)})
	}
	return out
}

// billedLines is what the account's frozen drafts before date billed.
func billedLines(drafts []billingv1alpha1.InvoiceDraft, date time.Time) []invoicerun.BilledLine {
	var out []invoicerun.BilledLine
	for _, d := range drafts {
		if !d.Spec.Date.Time.Before(date) || d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseDraft || d.Status.Phase == "" {
			continue
		}
		for _, l := range d.Spec.Lines {
			if !validation.IsBillingLine(l) || l.Period == nil {
				continue
			}
			amount, _ := new(big.Rat).SetString(l.Amount)
			discount := new(big.Rat)
			if l.Discount != "" {
				discount.SetString(l.Discount)
			}
			key := l.ServiceKey
			usage := l.Source == billingv1alpha1.InvoiceLineSourceUsage
			if usage && l.Rate != "" {
				key += "/" + l.Rate
			}
			out = append(out, invoicerun.BilledLine{
				Usage: usage, Key: key,
				Period: invoicerun.Period{Start: l.Period.Start.UTC(), End: l.Period.End.UTC()},
				Amount: amount, Discount: discount,
			})
		}
	}
	return out
}

// invoiceLines turns the run's lines into the draft's.
func invoiceLines(lines []invoicerun.Line, services []invoicerun.Service, pricings map[string]billingv1alpha1.ServicePricingSnapshot,
	rates map[string]usageRate) []billingv1alpha1.InvoiceLine {
	pricingOf := map[string]string{}
	for _, s := range services {
		pricingOf[s.Key] = s.Pricing
	}
	out := make([]billingv1alpha1.InvoiceLine, 0, len(lines))
	for _, l := range lines {
		il := billingv1alpha1.InvoiceLine{
			Source:   billingv1alpha1.InvoiceLineSource(l.Source),
			Quantity: l.Quantity,
			Amount:   l.Amount.FloatString(2),
			Period: &billingv1alpha1.BilledPeriod{
				Start: metav1.NewTime(l.Period.Start),
				End:   metav1.NewTime(l.Period.End),
			},
		}
		if l.Discount.Sign() != 0 {
			il.Discount = l.Discount.FloatString(2)
		}
		pricing := pricingOf[l.Key]
		il.ServiceKey = l.Key
		if r, ok := rates[l.Key]; ok {
			pricing, il.ServiceKey, il.Rate, il.Unit = r.pricing, r.serviceKey, r.rate, r.unit
		}
		il.ServicePricing = pricing
		sp, ok := pricings[pricing]
		name := pricing
		if ok {
			name = lineDescription(sp)
			il.SKU = sp.Spec.SKU
			if sp.Spec.Tax != nil {
				il.TaxCode = sp.Spec.Tax.Code
			}
		}
		if il.Rate != "" {
			name += " (" + il.Rate[strings.Index(il.Rate, "=")+1:] + ")"
		}
		il.Description = describe(name, l.Kind)
		if l.Kind == invoicerun.KindPeriod || l.Kind == invoicerun.KindOnce {
			if q, ok := new(big.Rat).SetString(il.Quantity); ok && q.Sign() > 0 {
				il.UnitAmount = new(big.Rat).Quo(l.Amount, q).FloatString(2)
			}
		}
		out = append(out, il)
	}
	return out
}

// lineDescription is what a line's pricing is called on an invoice.
func lineDescription(sp billingv1alpha1.ServicePricingSnapshot) string {
	switch {
	case sp.Spec.DisplayName != "":
		return sp.Spec.DisplayName
	case sp.Spec.Description != "":
		return sp.Spec.Description
	}
	return sp.Name
}

// describe says what kind of line it is, after its name.
func describe(name string, kind invoicerun.Kind) string {
	switch kind {
	case invoicerun.KindStub:
		return name + ", part period"
	case invoicerun.KindChange:
		return name + ", change to a period already invoiced"
	case invoicerun.KindEnded:
		return name + ", credit for a period after it ended"
	case invoicerun.KindLateUsage:
		return name + ", usage that arrived after its invoice"
	}
	return name
}

// draftTotal adds up the lines after their discounts.
func draftTotal(lines []billingv1alpha1.InvoiceLine) string {
	total := new(big.Rat)
	for _, l := range lines {
		if a, ok := new(big.Rat).SetString(l.Amount); ok {
			total.Add(total, a)
		}
		if l.Discount != "" {
			if d, ok := new(big.Rat).SetString(l.Discount); ok {
				total.Sub(total, d)
			}
		}
	}
	return total.FloatString(2)
}

// writeDraft creates or updates the account's draft for date with billing's
// lines, keeping staff's.
func (r *InvoiceRunReconciler) writeDraft(ctx context.Context, be *billingv1alpha1.BillingEntitlement, date time.Time,
	lines []billingv1alpha1.InvoiceLine) (*billingv1alpha1.InvoiceDraft, error) {
	account := be.Spec.BillingAccountRef.Name
	name := account + "-" + date.Format(time.DateOnly)
	var draft billingv1alpha1.InvoiceDraft
	err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: name}, &draft)
	switch {
	case apierrors.IsNotFound(err):
		draft = billingv1alpha1.InvoiceDraft{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: be.Namespace,
				Name:      name,
				Labels:    map[string]string{InvoiceRunAccountLabel: account},
			},
			Spec: billingv1alpha1.InvoiceDraftSpec{
				BillingAccountRef: be.Spec.BillingAccountRef,
				Date:              metav1.NewTime(date),
				Lines:             lines,
			},
		}
		if err := r.client.Create(ctx, &draft); err != nil {
			return nil, fmt.Errorf("creating invoice draft %s: %w", name, err)
		}
		return &draft, nil
	case err != nil:
		return nil, fmt.Errorf("reading invoice draft %s: %w", name, err)
	case validation.IsSeparateInvoice(&draft):
		return nil, fmt.Errorf("invoice draft %s is a separate invoice, and has the name of the account's upcoming one", name)
	}
	var staff []billingv1alpha1.InvoiceLine
	for _, l := range draft.Spec.Lines {
		if !validation.IsBillingLine(l) {
			staff = append(staff, l)
		}
	}
	lines = append(lines, staff...)
	if apiequality.Semantic.DeepEqual(lines, draft.Spec.Lines) {
		return &draft, nil
	}
	draft.Spec.Lines = lines
	if err := r.client.Update(ctx, &draft); err != nil {
		return nil, fmt.Errorf("updating invoice draft %s: %w", name, err)
	}
	return &draft, nil
}

func (r *InvoiceRunReconciler) rebuild() time.Duration {
	if r.Rebuild > 0 {
		return r.Rebuild
	}
	return defaultInvoiceRunRebuild
}

func (r *InvoiceRunReconciler) usageWait() time.Duration {
	if r.UsageWait > 0 {
		return r.UsageWait
	}
	return defaultInvoiceRunUsageWait
}

// SetupWithManager sets up the controller with the Manager.
func (r *InvoiceRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicerun").
		For(&billingv1alpha1.BillingEntitlement{}).
		// Only a change to a draft's lines, such as staff adding one, builds
		// it again: the run's own status updates don't.
		Watches(&billingv1alpha1.InvoiceDraft{}, handler.EnqueueRequestsFromMapFunc(r.mapDraftToEntitlement),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&billingv1alpha1.Charge{}, handler.EnqueueRequestsFromMapFunc(r.mapChargeToEntitlement)).
		Complete(r)
}

// mapDraftToEntitlement rebuilds an account's invoice when staff change a
// draft, such as adding a line.
func (r *InvoiceRunReconciler) mapDraftToEntitlement(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.entitlementsOf(ctx, obj.GetNamespace(), obj.GetLabels()[InvoiceRunAccountLabel])
}

// entitlementsOf is a request for each of an account's entitlements.
func (r *InvoiceRunReconciler) entitlementsOf(ctx context.Context, namespace, account string) []reconcile.Request {
	if account == "" {
		return nil
	}
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, be := range list.Items {
		if be.Spec.BillingAccountRef.Name == account {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: be.Namespace, Name: be.Name}})
		}
	}
	return out
}
