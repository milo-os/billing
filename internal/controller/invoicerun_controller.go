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
	// behindRetry is how soon an account with a held invoice that couldn't
	// be brought up to date is tried again, since the next can't go out
	// until it is.
	behindRetry = time.Minute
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
//     from then, and when it switched are recorded on the entitlement.
//     One OpenMeter never had a subscription for is billing's from the
//     start, and gets its invoice day from its first service or usage;
//  2. works out the next invoice date: its invoice day after the last
//     frozen draft's date, or the switch date before any;
//  3. builds the lines due on it with internal/invoicerun, from the
//     account's Offers over time, its usage priced by the usage provider,
//     and the lines on its frozen drafts;
//  4. does the same for the separate invoices staff are making for some of
//     its services now, and freezes the ones they've sent, so the account's
//     own invoice skips what those bill;
//  5. writes them to the account's upcoming draft, named <account>-<date>,
//     keeping staff lines. When staff have moved the invoice day, the
//     draft moves to the new date;
//  6. on the date, once usage is complete, checks the invoice and freezes
//     the draft, or holds it for staff when it looks wrong, and moves on to
//     the next. A draft still waiting for usage after a while is held too.
//     One it holds is kept up to date until staff release it.
type InvoiceRunReconciler struct {
	client client.Client
	// live reads past the cache, which may not show yet that the last pass
	// froze a draft.
	live  client.Reader
	Usage UsagePricer
	// Rebuild and UsageWait default to defaultInvoiceRunRebuild and
	// defaultInvoiceRunUsageWait.
	Rebuild   time.Duration
	UsageWait time.Duration
	// Limits is when an invoice looks wrong enough to be held.
	Limits invoicerun.Limits
	now    func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=writeBillingLines
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoices,verbs=get;list;watch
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

	// An entitlement outlives its account, whose drafts go with it. Built
	// again they'd start over, with everything the account was ever billed.
	var owner billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: account}, &owner); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading billing account %s: %w", account, err)
	}
	if !owner.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	switchDate, switched := be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation]
	if !switched {
		if neverSubscribed(&be) {
			return r.startAccount(ctx, &be, now)
		}
		return r.switchAccount(ctx, &be, now)
	}
	// An account billing has invoiced from the start has nothing before its
	// first invoice date that OpenMeter billed.
	since, own, err := invoicedSince(&be)
	if err != nil {
		return ctrl.Result{}, err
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
	if err := r.recordInvoiceDay(ctx, &be, first, now); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	invoiceDay := int(be.Spec.InvoiceDay)

	drafts, separate, err := r.drafts(ctx, be.Namespace, account)
	if err != nil {
		return ctrl.Result{}, err
	}
	date := nextInvoiceDate(drafts, first, invoiceDay, now)
	invoiced := invoiceDates(drafts)
	periodStart := invoicerun.PreviousInvoiceDate(date, invoiced)
	if own && len(invoiced) == 0 && since.Before(date) {
		periodStart = since
	}
	if err := r.setInvoiceSchedule(ctx, &be, date, periodStart); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	run, retry, err := r.accountRun(ctx, &be, now, accountStart{first: first, since: since, own: own}, separate, nil)
	if err != nil || retry > 0 {
		return ctrl.Result{RequeueAfter: retry}, err
	}
	if err := r.setServices(ctx, run, drafts); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	behind, err := r.rebuildHeld(ctx, run, drafts)
	if err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	// Whatever is wrong with one staff are preparing, the account's own
	// invoice still goes out: it bills what they haven't. One being sent may
	// have been frozen even so, and then it has billed its periods, so the
	// account's waits until that's known.
	separateErr := r.buildServiceInvoices(ctx, run, drafts, date)

	inv, err := r.build(ctx, run, drafts, date)
	if err != nil {
		return ctrl.Result{}, err
	}
	draft, err := r.writeDraft(ctx, &be, upcomingDraft(drafts), date, inv.draftLines)
	if err != nil {
		return ctrl.Result{}, err
	}

	status := inv.status(draft, now)
	status.Phase = billingv1alpha1.InvoiceDraftPhaseDraft

	result := ctrl.Result{RequeueAfter: r.rebuild()}
	if until := date.Sub(now); until > 0 && until < result.RequeueAfter {
		result.RequeueAfter = until
	}
	if behind != nil && result.RequeueAfter > behindRetry {
		result.RequeueAfter = behindRetry
	}
	if !now.Before(date) && !slices.ContainsFunc(run.separate, sendingServices) {
		switch {
		// With no usage period on it, such as the first invoice after the
		// switch, there's no usage to wait for. Every invoice also waits for
		// openmeter-provider to report that OpenMeter's subscription ends
		// on the switch date, or has, or OpenMeter would bill the same
		// months.
		case behind == nil && inv.usageErr == nil && inv.complete() && openMeterStops(&be):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
			if status.Holds = r.holds(inv); len(status.Holds) > 0 {
				status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
			}
			result = ctrl.Result{RequeueAfter: time.Second}
		case now.After(date.Add(r.usageWait())):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
			switch {
			case inv.usageErr != nil || !inv.complete():
				status.Holds = []billingv1alpha1.InvoiceDraftHold{inv.missingDays()}
			case !openMeterStops(&be):
				status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: InvoiceDraftHoldOpenMeterNotStopped, Message: openMeterHoldMessage(&be)}}
			default:
				status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: InvoiceDraftHoldMissingDays, Message: fmt.Sprintf(
					"the held invoice of %s couldn't be brought up to date, so what this one owes isn't known", behind.Spec.Date.UTC().Format(time.DateOnly))}}
			}
			result = ctrl.Result{RequeueAfter: time.Second}
		}
	}
	draft.Status = *status
	if err := r.client.Status().Update(ctx, draft); err != nil {
		return ctrl.Result{}, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
	}
	if inv.usageErr != nil {
		logger.Info("built the upcoming invoice without usage", "invoiceDraft", draft.Name, "error", inv.usageErr.Error())
	}
	logger.Info("built the upcoming invoice", "invoiceDraft", draft.Name, "phase", status.Phase,
		"lines", len(draft.Spec.Lines), "total", status.Total)
	if apierrors.IsConflict(separateErr) {
		// Staff changed one while it was being built.
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if separateErr != nil {
		return ctrl.Result{}, separateErr
	}
	return result, nil
}

// accountStart is when billing started invoicing an account: its first
// invoice date, and, for one it has invoiced from the start, since when.
type accountStart struct {
	first, since time.Time
	own          bool
}

// accountRun is what an account's invoices are worked out from: the services
// and usage of every Offer it's been on, or due onto. With change, it's as if
// the account were moved onto that Offer instead. retry is set when it has to
// wait for something.
func (r *InvoiceRunReconciler) accountRun(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time, start accountStart,
	separate []billingv1alpha1.InvoiceDraft, change *invoicerun.OfferAt) (run *accountRun, retry time.Duration, err error) {
	offers, pricings, err := r.offerHistory(ctx, be, now, change)
	if err != nil {
		return nil, 0, err
	}
	anchor, retry, err := r.periodAnchor(ctx, be)
	if err != nil || retry > 0 {
		return nil, retry, err
	}
	counted, billedBefore := invoicerun.OpenMeterPeriods{Anchor: anchor, SwitchDate: start.first}, start.first
	if start.own {
		counted.SwitchDate, billedBefore = time.Time{}, time.Time{}
	}
	services, err := invoicerun.ServicesFromOffers(offers, counted)
	if err != nil {
		return nil, 0, fmt.Errorf("building the account's services: %w", err)
	}

	// OpenMeter's last invoice, on the switch date, bills the usage
	// before it.
	usageStart := be.Status.Offers[0].From.Time
	if !start.own && start.first.After(usageStart) {
		usageStart = start.first
	}
	run = &accountRun{
		be: be, now: now, own: start.own, since: start.since, billedBefore: billedBefore, usageStart: usageStart,
		services: services, pricings: pricings, separate: separate,
	}
	if run.voided, err = r.voidedDrafts(ctx, be.Namespace); err != nil {
		return nil, 0, err
	}
	if run.places, err = r.places(ctx, services); err != nil {
		return nil, 0, err
	}
	return run, 0, nil
}

const (
	// maxSwitchMonths is how far ahead an account's switch date is looked
	// for: far enough for every service billed annually to renew.
	maxSwitchMonths = 12
	// switchRetry is how soon an account that can't switch yet is tried
	// again.
	switchRetry = 10 * time.Minute

	// waitingForOpenMeter is why an account isn't switched yet.
	waitingForOpenMeter = "waiting for openmeter-provider to report the account's OpenMeter subscription in step with its Offer"

	// InvoiceDraftHoldOpenMeterNotStopped holds the first draft after the
	// switch when openmeter-provider hasn't reported that OpenMeter's
	// subscription ends on the switch date.
	InvoiceDraftHoldOpenMeterNotStopped = "OpenMeterNotStopped"

	// InvoiceDraftHoldMissingDays holds a draft whose usage isn't complete,
	// or can't be priced, after the usage wait.
	InvoiceDraftHoldMissingDays = "MissingDays"

	// openMeterSubscriptionSynced is openmeter-provider's condition on a
	// BillingEntitlement, and the reasons billing reads from it.
	openMeterSubscriptionSynced      = "OpenMeterSubscriptionSynced"
	openMeterReasonSynced            = "Synced"
	openMeterReasonSwitchScheduled   = "InvoiceRunSwitchScheduled"
	openMeterReasonInvoicedByBilling = "InvoicedByBilling"
	openMeterReasonSwitchMissed      = "InvoiceRunSwitchMissed"
	// openMeterReasonNeverSubscribed: OpenMeter has never had a
	// subscription for the account, so it has never invoiced it.
	openMeterReasonNeverSubscribed = "NeverSubscribed"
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
		(c.Reason == openMeterReasonSwitchScheduled || c.Reason == openMeterReasonInvoicedByBilling || c.Reason == openMeterReasonNeverSubscribed)
}

// drafts lists the account's invoice drafts, by date, and its separate
// invoices that bill services, oldest first. Other separate invoices staff
// make aren't among them: they bill none of its services, and don't move
// its invoice date.
//
// A pass works out from these what's been billed, so while a separate
// invoice is being sent they're read live: the cache may not show yet that
// the pass before froze it, or the account's own invoice.
func (r *InvoiceRunReconciler) drafts(ctx context.Context, namespace, account string) (own, separate []billingv1alpha1.InvoiceDraft, err error) {
	own, separate, err = listDrafts(ctx, r.client, namespace, account)
	if err == nil && r.live != nil && slices.ContainsFunc(separate, sendingServices) {
		return listDrafts(ctx, r.live, namespace, account)
	}
	return own, separate, err
}

func listDrafts(ctx context.Context, c client.Reader, namespace, account string) (own, separate []billingv1alpha1.InvoiceDraft, err error) {
	var list billingv1alpha1.InvoiceDraftList
	if err := c.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, nil, fmt.Errorf("listing invoice drafts: %w", err)
	}
	for _, d := range list.Items {
		switch {
		case validation.BillsServicesNow(&d):
			if d.Spec.BillingAccountRef.Name == account {
				separate = append(separate, d)
			}
		case !validation.IsSeparateInvoice(&d) && d.Labels[InvoiceRunAccountLabel] == account:
			own = append(own, d)
		}
	}
	sort.Slice(own, func(i, j int) bool { return own[i].Spec.Date.Before(&own[j].Spec.Date) })
	sort.Slice(separate, func(i, j int) bool {
		if a, b := &separate[i].CreationTimestamp, &separate[j].CreationTimestamp; !a.Equal(b) {
			return a.Before(b)
		}
		return separate[i].Name < separate[j].Name
	})
	return own, separate, nil
}

// nextInvoiceDate is the date of the invoice to build: the account's
// switch date before billing has invoiced it, whatever its invoice day,
// since OpenMeter's subscription ends that day; then the first time its
// invoice day comes round after the last invoice. Moving the day brings the
// next invoice forward, unless the new day has already gone by since the
// last one: then that invoice goes out when it was going to, and the new
// day applies from there.
func nextInvoiceDate(drafts []billingv1alpha1.InvoiceDraft, switchDate time.Time, invoiceDay int, now time.Time) time.Time {
	dates := invoiceDates(drafts)
	if len(dates) == 0 {
		return switchDate
	}
	last := slices.MaxFunc(dates, time.Time.Compare)
	next, usual := invoicerun.NextInvoiceDate(last, invoiceDay), last.AddDate(0, 1, 0)
	if !next.Before(now.Truncate(24 * time.Hour)) {
		return next
	}
	// It was due while billing wasn't running, rather than moved too late.
	if d := upcomingDraft(drafts); d != nil && d.Spec.Date.Time.Equal(next) {
		return next
	}
	return usual
}

// building reports whether billing still builds a draft: its lines and
// date can change.
func building(d *billingv1alpha1.InvoiceDraft) bool {
	return d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseDraft || d.Status.Phase == ""
}

// invoiceDates is the dates of the account's invoices billing has finished
// building.
func invoiceDates(drafts []billingv1alpha1.InvoiceDraft) []time.Time {
	var out []time.Time
	for i := range drafts {
		if !building(&drafts[i]) {
			out = append(out, drafts[i].Spec.Date.UTC())
		}
	}
	return out
}

// upcomingDraft is the account's upcoming invoice, nil before it's made.
func upcomingDraft(drafts []billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	for i := range drafts {
		if building(&drafts[i]) {
			return &drafts[i]
		}
	}
	return nil
}

// recordInvoiceDay notes in status.invoiceDays when the account's invoice
// day changes, starting with its switch date's.
func (r *InvoiceRunReconciler) recordInvoiceDay(ctx context.Context, be *billingv1alpha1.BillingEntitlement, switchDate, now time.Time) error {
	days := be.Status.InvoiceDays
	if len(days) == 0 {
		days = append(days, billingv1alpha1.InvoiceDayChange{Day: int32(switchDate.Day()), From: metav1.NewTime(now.Truncate(time.Second))})
	}
	if days[len(days)-1].Day != be.Spec.InvoiceDay {
		days = append(days, billingv1alpha1.InvoiceDayChange{Day: be.Spec.InvoiceDay, From: metav1.NewTime(now.Truncate(time.Second))})
	}
	if len(days) == len(be.Status.InvoiceDays) {
		return nil
	}
	be.Status.InvoiceDays = days
	if err := r.client.Status().Update(ctx, be); err != nil {
		return fmt.Errorf("recording the account's invoice day: %w", err)
	}
	return nil
}

// setInvoiceSchedule puts the account's next invoice date on its
// entitlement, for the account and the portals to show.
func (r *InvoiceRunReconciler) setInvoiceSchedule(ctx context.Context, be *billingv1alpha1.BillingEntitlement, date, periodStart time.Time) error {
	schedule := &billingv1alpha1.InvoiceSchedule{
		Day:             be.Spec.InvoiceDay,
		PeriodStart:     metav1.NewTime(periodStart),
		NextInvoiceDate: metav1.NewTime(date),
	}
	if apiequality.Semantic.DeepEqual(be.Status.InvoiceSchedule, schedule) {
		return nil
	}
	be.Status.InvoiceSchedule = schedule
	if err := r.client.Status().Update(ctx, be); err != nil {
		return fmt.Errorf("updating the account's invoice schedule: %w", err)
	}
	return nil
}

// setServices records where billing has got to with each of the account's
// recurring services.
func (r *InvoiceRunReconciler) setServices(ctx context.Context, run *accountRun, drafts []billingv1alpha1.InvoiceDraft) error {
	var services []billingv1alpha1.ServiceBillingStatus
	for _, s := range invoicerun.ServiceStatuses(invoicerun.Input{
		InvoiceDay:  int(run.be.Spec.InvoiceDay),
		EarlierDays: earlierDays(run.be),
		Services:    run.services,
		Billed:      run.billed(drafts, time.Time{}),
	}, run.now) {
		starts := metav1.NewTime(s.StartsAt)
		status := billingv1alpha1.ServiceBillingStatus{Key: s.Key, StartsAt: &starts}
		if !s.EndsAt.IsZero() {
			ends := metav1.NewTime(s.EndsAt)
			status.EndsAt = &ends
		}
		if p := s.LastBilled; p != nil {
			status.LastBilledPeriod = &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(p.Start), End: metav1.NewTime(p.End)}
		}
		if !s.NextRenewal.IsZero() {
			renews := metav1.NewTime(s.NextRenewal)
			status.NextRenewalAt = &renews
		}
		services = append(services, status)
	}
	if apiequality.Semantic.DeepEqual(run.be.Status.Services, services) {
		return nil
	}
	run.be.Status.Services = services
	if err := r.client.Status().Update(ctx, run.be); err != nil {
		return fmt.Errorf("updating the account's services: %w", err)
	}
	return nil
}

// earlierDays is the invoice days the account had before its current one.
func earlierDays(be *billingv1alpha1.BillingEntitlement) []invoicerun.EarlierDay {
	var out []invoicerun.EarlierDay
	days := be.Status.InvoiceDays
	for i := 0; i+1 < len(days); i++ {
		out = append(out, invoicerun.EarlierDay{Day: int(days[i].Day), Until: days[i+1].From.UTC()})
	}
	return out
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
	case be.Spec.InvoiceDay == 0 && !openMeterInSync(be):
		// Until openmeter-provider has said, the account may be one
		// OpenMeter never subscribes, whose invoice day is its own (see
		// startAccount), and once set the day can't be taken back.
		return r.notSwitched(ctx, be, "OpenMeterNotSynced", waitingForOpenMeter, switchRetry)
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
		return r.notSwitched(ctx, be, "OpenMeterNotSynced", waitingForOpenMeter, switchRetry)
	}

	// The first billing day after today (on the billing day itself,
	// OpenMeter may already have invoiced it) on which no service's period
	// runs across it, so each period is wholly OpenMeter's or billing's.
	offers, _, err := r.offerHistory(ctx, be, now, nil)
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
	if _, own := be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation]; own {
		// Every service counts from its own start.
		return time.Time{}, 0, nil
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

// offerHistory reads the Offers the account has been on, and the one it moves
// onto next or, in its place, change, with every Offer line among them by
// pricing name.
func (r *InvoiceRunReconciler) offerHistory(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time, change *invoicerun.OfferAt) (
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
	next := change
	var err error
	if next == nil {
		if next, err = r.offerAfterStop(ctx, be, now); err != nil {
			return nil, nil, err
		}
	}
	if next == nil {
		if next, err = r.nextOffer(ctx, be, now); err != nil {
			return nil, nil, err
		}
	}
	if next != nil {
		out = append(out, *next)
		for _, sp := range next.Offer.Spec.ServicePricings {
			if _, ok := pricings[sp.Name]; !ok {
				pricings[sp.Name] = sp
			}
		}
	}
	return out, pricings, nil
}

// nextOffer is the Offer the account is due to move onto, or has just moved
// onto, from its date, while status.offers doesn't have it yet. A service it
// drops is known to end then, so an invoice before the date doesn't charge
// in advance for after it, and one due that moment doesn't depend on the
// entitlement controller having moved the account first.
//
// It's nil when there's none, and for one the account can't move onto, or is
// late to: the account stays on the Offer it has until it has moved.
func (r *InvoiceRunReconciler) nextOffer(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time) (*invoicerun.OfferAt, error) {
	var name string
	var from time.Time
	if next := be.Spec.NextOffer; next != nil {
		if !now.Before(next.From.Add(contractStopGrace)) {
			return nil, nil
		}
		name, from = next.Name, next.From.UTC()
	} else if at, moved := offerAppliesFrom(be); moved {
		name, from = be.Spec.OfferRef.Name, at.UTC()
	}
	if last := be.Status.Offers[len(be.Status.Offers)-1]; name == "" || last.Name == name || !last.From.Time.Before(from) {
		return nil, nil
	}
	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading offer %s, which the account moves onto next: %w", name, err)
	}
	if !validation.OfferIsAssignable(&offer) {
		return nil, nil
	}
	// One that applies from a day gone by was made now.
	madeAt := from
	if today := now.UTC().Truncate(24 * time.Hour); today.After(madeAt) {
		madeAt = today
	}
	return &invoicerun.OfferAt{Offer: &offer, From: from, MadeAt: madeAt}, nil
}

// offerAfterStop is the Offer the account's contract stops onto, from the
// stop, while status.offers doesn't have it yet. The contract's fees are
// known to end then, so an invoice before the stop doesn't charge in advance
// for a period after it, and one due the moment it stops doesn't depend on
// the entitlement controller having moved the account first.
//
// It's nil for a contract that isn't set to stop, and for one that can't
// move onto the Offer, or is late to: the account stays on the contract's
// prices until it has.
func (r *InvoiceRunReconciler) offerAfterStop(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time) (*invoicerun.OfferAt, error) {
	contract := be.Spec.Contract
	if contract == nil || contract.Term == nil || contract.Term.OfferAfterRef == nil {
		return nil, nil
	}
	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: be.Spec.BillingAccountRef.Name}, &account); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	stop := validation.ContractStopDate(contract, validation.AccountInvoiceDay(&account))
	if stop.IsZero() || (!contractMoved(be) && !now.Before(stop.Add(contractStopGrace))) {
		return nil, nil
	}
	name := contract.Term.OfferAfterRef.Name
	if last := be.Status.Offers[len(be.Status.Offers)-1]; last.Name == name || !last.From.Time.Before(stop) {
		return nil, nil
	}
	if !contractMoved(be) {
		if problem, err := validation.OfferAfterRefProblem(ctx, r.client, name); err != nil || problem != "" {
			return nil, err
		}
	}
	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, &offer); err != nil {
		return nil, fmt.Errorf("reading offer %s, which the contract stops onto: %w", name, err)
	}
	return &invoicerun.OfferAt{Offer: &offer, From: stop, MadeAt: stop}, nil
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
			unit, name := l.Unit, l.ServicePricing
			if sp, ok := pricings[l.ServicePricing]; ok {
				name = lineDescription(sp)
				if unit == "" {
					unit = sp.Spec.PricingUnit
				}
			}
			out = append(out, invoicerun.PricedUsage{
				Key: key, Meter: l.MeterDefinition, Name: name, Unit: unit, Quantity: l.Quantity,
				// Usage priced for a part of a period under one Offer is
				// billed for that part.
				Period:                invoicerun.Period{Start: l.StartTime.UTC(), End: l.EndTime.UTC()},
				AmountBeforeDiscounts: before,
				Discount:              discount,
			})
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

// billedLines is what the account's frozen drafts before date billed, or
// all of them without a date, leaving out the voided ones, by name.
func billedLines(drafts []billingv1alpha1.InvoiceDraft, date time.Time, voided map[string]bool) []invoicerun.BilledLine {
	var out []invoicerun.BilledLine
	for _, d := range drafts {
		if building(&d) || voided[d.Name] || (!date.IsZero() && !d.Spec.Date.Time.Before(date)) {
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

// places is what customers call each Location the services are at.
func (r *InvoiceRunReconciler) places(ctx context.Context, services []invoicerun.Service) (map[string]string, error) {
	// Read live: billing only gets Locations, and few services are at one.
	reader := r.live
	if reader == nil {
		reader = r.client
	}
	out := map[string]string{}
	for _, s := range services {
		if _, ok := out[s.Location]; ok || s.Location == "" {
			continue
		}
		place, err := validation.LocationDisplayName(ctx, reader, s.Location)
		if err != nil {
			return nil, err
		}
		out[s.Location] = place
	}
	return out, nil
}

// invoiceLines turns the run's lines into the draft's.
func invoiceLines(lines []invoicerun.Line, run *accountRun, rates map[string]usageRate) []billingv1alpha1.InvoiceLine {
	serviceOf := map[string]invoicerun.Service{}
	for _, s := range run.services {
		serviceOf[s.Key] = s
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
		pricing := serviceOf[l.Key].Pricing
		il.ServiceKey, il.Location = l.Key, serviceOf[l.Key].Location
		if r, ok := rates[l.Key]; ok {
			pricing, il.ServiceKey, il.Rate, il.Unit, il.Location = r.pricing, r.serviceKey, r.rate, r.unit, ""
		}
		il.ServicePricing = pricing
		sp, ok := run.pricings[pricing]
		name := pricing
		if ok {
			name = lineDescription(sp)
			il.SKU = sp.Spec.SKU
			if sp.Spec.Tax != nil {
				il.TaxCode = sp.Spec.Tax.Code
			}
		}
		name = validation.AtLocation(name, run.places[il.Location])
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

// writeDraft creates the account's upcoming draft, or updates it with
// billing's lines, keeping staff's, and moves it to date.
func (r *InvoiceRunReconciler) writeDraft(ctx context.Context, be *billingv1alpha1.BillingEntitlement, upcoming *billingv1alpha1.InvoiceDraft,
	date time.Time, lines []billingv1alpha1.InvoiceLine) (*billingv1alpha1.InvoiceDraft, error) {
	if upcoming == nil {
		return r.createDraft(ctx, be, date, lines)
	}
	draft := upcoming.DeepCopy()
	for _, l := range draft.Spec.Lines {
		if !validation.IsBillingLine(l) {
			lines = append(lines, l)
		}
	}
	if apiequality.Semantic.DeepEqual(lines, draft.Spec.Lines) && draft.Spec.Date.Time.Equal(date) {
		return draft, nil
	}
	draft.Spec.Lines = lines
	draft.Spec.Date = metav1.NewTime(date)
	if err := r.client.Update(ctx, draft); err != nil {
		return nil, fmt.Errorf("updating invoice draft %s: %w", draft.Name, err)
	}
	return draft, nil
}

// createDraft makes the account's upcoming draft, named for its date. A
// draft that moved keeps its name, so the name can be another invoice's:
// then it's numbered.
func (r *InvoiceRunReconciler) createDraft(ctx context.Context, be *billingv1alpha1.BillingEntitlement, date time.Time,
	lines []billingv1alpha1.InvoiceLine) (*billingv1alpha1.InvoiceDraft, error) {
	account := be.Spec.BillingAccountRef.Name
	base := account + "-" + date.Format(time.DateOnly)
	name := base
	for n := 2; ; n++ {
		var existing billingv1alpha1.InvoiceDraft
		err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: name}, &existing)
		if apierrors.IsNotFound(err) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading invoice draft %s: %w", name, err)
		}
		if existing.Spec.Date.Time.Equal(date) && !validation.IsSeparateInvoice(&existing) {
			return nil, fmt.Errorf("the account already has an invoice draft for %s, %s", date.Format(time.DateOnly), name)
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
	draft := &billingv1alpha1.InvoiceDraft{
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
	if err := r.client.Create(ctx, draft); err != nil {
		return nil, fmt.Errorf("creating invoice draft %s: %w", name, err)
	}
	return draft, nil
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
	r.live = mgr.GetAPIReader()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoicerun").
		For(&billingv1alpha1.BillingEntitlement{}).
		// Only a change to a draft's lines, such as staff adding one, builds
		// it again: the run's own status updates don't.
		Watches(&billingv1alpha1.InvoiceDraft{}, handler.EnqueueRequestsFromMapFunc(r.mapDraftToEntitlement),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&billingv1alpha1.Invoice{}, handler.EnqueueRequestsFromMapFunc(r.mapInvoiceToEntitlement),
			builder.WithPredicates(voidedNow())).
		Complete(r)
}

// mapDraftToEntitlement rebuilds an account's invoice when staff change a
// draft, such as adding a line, or make a separate invoice for services.
func (r *InvoiceRunReconciler) mapDraftToEntitlement(ctx context.Context, obj client.Object) []reconcile.Request {
	account := obj.GetLabels()[InvoiceRunAccountLabel]
	if d, ok := obj.(*billingv1alpha1.InvoiceDraft); ok && validation.BillsServicesNow(d) {
		account = d.Spec.BillingAccountRef.Name
	}
	if account == "" {
		return nil
	}
	return r.entitlementsOf(ctx, obj.GetNamespace(), account)
}

// entitlementsOf is the requests for an account's entitlement.
func (r *InvoiceRunReconciler) entitlementsOf(ctx context.Context, namespace, account string) []reconcile.Request {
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
