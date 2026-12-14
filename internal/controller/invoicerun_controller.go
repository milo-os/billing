// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
// date, and freezes it on its date. Sending a frozen draft comes next.
//
// For each BillingEntitlement it:
//  1. sets spec.invoiceDay from the account's first Offer, when unset;
//  2. works out the next invoice date: a month after the last frozen
//     draft's, or, for an account just switched, the first invoice date
//     from today, its switch date;
//  3. builds the lines due on it with internal/invoicerun, from the
//     account's Offers over time, its usage priced by the usage provider,
//     and the lines on its frozen drafts;
//  4. writes them to the draft named <account>-<date>, keeping staff
//     lines;
//  5. on the date, once usage is complete, freezes the draft and moves on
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

	if be.Spec.InvoiceDay == 0 {
		base := be.DeepCopy()
		be.Spec.InvoiceDay = validation.InvoiceDayFor(be.Status.Offers[0].From.Time)
		if err := r.client.Patch(ctx, &be, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, fmt.Errorf("setting the invoice day: %w", err)
		}
		logger.Info("set the account's invoice day from its first use", "billingAccount", account, "invoiceDay", be.Spec.InvoiceDay)
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	invoiceDay := int(be.Spec.InvoiceDay)

	drafts, err := r.accountDrafts(ctx, be.Namespace, account)
	if err != nil {
		return ctrl.Result{}, err
	}
	first, date := invoiceDates(drafts, invoiceDay, now)

	offers, pricings, err := r.offerHistory(ctx, &be)
	if err != nil {
		return ctrl.Result{}, err
	}
	services, err := invoicerun.ServicesFromOffers(offers)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("building the account's services: %w", err)
	}

	usageStart := be.Status.Offers[0].From.Time
	if shadowStart := first.AddDate(0, -1, 0); shadowStart.After(usageStart) {
		usageStart = shadowStart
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
		case usageErr == nil && !complete.Before(date):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
			result = ctrl.Result{RequeueAfter: time.Second}
		case now.After(date.Add(r.usageWait())):
			status.Phase = billingv1alpha1.InvoiceDraftPhaseHeld
			msg := fmt.Sprintf("usage is complete through %s, not the invoice date", complete.Format(time.RFC3339))
			if usageErr != nil {
				msg = "usage couldn't be priced: " + usageErr.Error()
			}
			status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: "MissingDays", Message: msg}}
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

// accountDrafts lists the account's invoice drafts that billing builds.
func (r *InvoiceRunReconciler) accountDrafts(ctx context.Context, namespace, account string) ([]billingv1alpha1.InvoiceDraft, error) {
	var list billingv1alpha1.InvoiceDraftList
	if err := r.client.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels{InvoiceRunAccountLabel: account}); err != nil {
		return nil, fmt.Errorf("listing invoice drafts: %w", err)
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Spec.Date.Before(&list.Items[j].Spec.Date) })
	return list.Items, nil
}

// invoiceDates returns the account's switch date, the first invoice date
// billing built for it, and the date of the invoice to build now: the one
// after the last frozen draft, or, before any, the first invoice date from
// today.
func invoiceDates(drafts []billingv1alpha1.InvoiceDraft, invoiceDay int, now time.Time) (first, next time.Time) {
	today := now.Truncate(24 * time.Hour)
	next = time.Date(today.Year(), today.Month(), invoiceDay, 0, 0, 0, 0, time.UTC)
	if next.Before(today) {
		next = next.AddDate(0, 1, 0)
	}
	if len(drafts) == 0 {
		return next, next
	}
	first = drafts[0].Spec.Date.UTC()
	next = first
	for _, d := range drafts {
		if d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseDraft && d.Status.Phase != "" {
			next = invoicerun.NextInvoiceDate(d.Spec.Date.UTC())
		}
	}
	return first, next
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
		Complete(r)
}

// mapDraftToEntitlement rebuilds an account's invoice when staff change a
// draft, such as adding a line.
func (r *InvoiceRunReconciler) mapDraftToEntitlement(ctx context.Context, obj client.Object) []reconcile.Request {
	account := obj.GetLabels()[InvoiceRunAccountLabel]
	if account == "" {
		return nil
	}
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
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
