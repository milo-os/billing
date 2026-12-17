// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"math/big"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
	"go.miloapis.com/billing/internal/validation"
)

// firstUseCheck is how often billing looks whether an account that hasn't
// used anything has.
const firstUseCheck = time.Hour

// neverSubscribed reports whether openmeter-provider says OpenMeter has
// never had a subscription for the account, and won't: billing invoices it
// from the start. An account with one that has ended isn't reported so.
// OpenMeter invoiced it, and starting it here would bill that again.
func neverSubscribed(be *billingv1alpha1.BillingEntitlement) bool {
	c := apimeta.FindStatusCondition(be.Status.Conditions, openMeterSubscriptionSynced)
	return c != nil && c.Status == metav1.ConditionTrue && c.Reason == openMeterReasonNeverSubscribed
}

// invoicedSince is the day an account first used anything, when billing has
// invoiced it from the start.
func invoicedSince(be *billingv1alpha1.BillingEntitlement) (since time.Time, own bool, err error) {
	v, own := be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation]
	if !own {
		return time.Time{}, false, nil
	}
	if since, err = time.Parse(time.DateOnly, v); err != nil {
		return time.Time{}, true, fmt.Errorf("reading the day the account was first used %q: %w", v, err)
	}
	return since, true, nil
}

// startAccount takes an account OpenMeter never had a subscription for,
// once it has used something. Its invoice day is the first day it used
// anything, a service or usage, with the 29th to the 31st moved to the 1st,
// unless its contract bills on a day staff set. Its first invoice date is
// the first with something to bill, recorded as its switch date, and its
// Offer and contract can go on changing, since OpenMeter bills none of it.
func (r *InvoiceRunReconciler) startAccount(ctx context.Context, be *billingv1alpha1.BillingEntitlement, now time.Time) (ctrl.Result, error) {
	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: be.Namespace, Name: be.Spec.BillingAccountRef.Name}, &account); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	offers, _, err := r.offerHistory(ctx, be, now, nil)
	if err != nil {
		return ctrl.Result{}, err
	}
	// A contract that bills on a set day counts its fees' periods from that
	// day, the first in part. Every other service counts from its start.
	var anchor time.Time
	setDay, set := validation.ContractSetBillingDay(runningContract(be), validation.AccountInvoiceDay(&account))
	if set {
		anchor = time.Date(2025, time.January, int(setDay), 0, 0, 0, 0, time.UTC)
	}
	services, err := invoicerun.ServicesFromOffers(offers, invoicerun.OpenMeterPeriods{Anchor: anchor})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("building the account's services: %w", err)
	}

	since, err := r.firstUse(ctx, be, services, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	if since.IsZero() {
		if err := r.setCondition(ctx, be, metav1.ConditionTrue, "NotUsedYet",
			"billing builds the account's invoices; its invoice day is the first day it uses anything"); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: firstUseCheck}, nil
	}

	day := be.Spec.InvoiceDay
	if day == 0 {
		if day = validation.InvoiceDayFor(since); set {
			day = setDay
		}
	}
	first, err := firstInvoiceDate(services, since, int(day), now)
	if err != nil {
		return ctrl.Result{}, err
	}
	base := be.DeepCopy()
	be.Spec.InvoiceDay = day
	if be.Annotations == nil {
		be.Annotations = map[string]string{}
	}
	be.Annotations[billingv1alpha1.BillingEntitlementInvoicedSinceAnnotation] = since.Format(time.DateOnly)
	be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation] = first.Format(time.DateOnly)
	if set {
		be.Annotations[billingv1alpha1.BillingEntitlementInvoiceRunPeriodAnchorAnnotation] = anchor.Format(time.DateOnly)
	}
	if err := r.client.Patch(ctx, be, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("recording the account's first invoice date: %w", err)
	}
	log.FromContext(ctx).Info("billing invoices the account from the start", "billingAccount", account.Name,
		"firstUsed", since.Format(time.DateOnly), "invoiceDay", day, "firstInvoice", first.Format(time.DateOnly))
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

// firstInvoiceDate is the date of an account's first invoice: its first
// invoice date with something to bill. One only billed for usage has
// nothing on the day it starts. Dates that have gone by, for a contract
// that started in the past, go on one invoice for the latest of them.
func firstInvoiceDate(services []invoicerun.Service, since time.Time, day int, now time.Time) (time.Time, error) {
	date := invoicerun.InvoiceDateOnOrAfter(since, day)
	if date.Equal(since) {
		lines, err := invoicerun.Lines(invoicerun.Input{Date: date, InvoiceDay: day, Services: services})
		if err != nil {
			return time.Time{}, fmt.Errorf("working out the account's first invoice: %w", err)
		}
		if len(lines) == 0 {
			date = invoicerun.NextInvoiceDate(date, day)
		}
	}
	for next := invoicerun.NextInvoiceDate(date, day); !next.After(now); next = invoicerun.NextInvoiceDate(date, day) {
		date = next
	}
	return date, nil
}

// firstUse is the first day the account used anything: the day its first
// service starts, which can be ahead of now, or the first day with usage
// before that. Zero when it hasn't, and nothing says when it will.
func (r *InvoiceRunReconciler) firstUse(ctx context.Context, be *billingv1alpha1.BillingEntitlement, services []invoicerun.Service, now time.Time) (time.Time, error) {
	var service time.Time
	for _, svc := range services {
		if service.IsZero() || svc.StartsAt.Before(service) {
			service = svc.StartsAt
		}
	}
	// Usage is only billed on an Offer, so nothing before the first counts.
	from := be.Status.Offers[0].From.UTC()
	day := from.Truncate(24 * time.Hour)
	if !service.IsZero() && !service.After(day) {
		return service, nil
	}
	until := now
	if !service.IsZero() && service.Before(until) {
		until = service
	}
	used, err := r.firstUsage(ctx, be, from, until)
	if err != nil || !used.IsZero() {
		return used, err
	}
	if !service.IsZero() && !service.After(now) {
		return service, nil
	}
	// It may be used before a service due to start later is.
	return time.Time{}, nil
}

// firstUsage is the first day between from and until with usage the
// account's Offers price, zero when there's none. It asks for ever shorter
// spans from the start, rather than for every day.
func (r *InvoiceRunReconciler) firstUsage(ctx context.Context, be *billingv1alpha1.BillingEntitlement, from, until time.Time) (time.Time, error) {
	if !from.Before(until) {
		return time.Time{}, nil
	}
	account := types.NamespacedName{Namespace: be.Namespace, Name: be.Spec.BillingAccountRef.Name}
	usedBy := func(end time.Time) (bool, error) {
		if r.Usage == nil {
			return false, fmt.Errorf("no usage provider")
		}
		if end.After(until) {
			end = until
		}
		p := invoicerun.Period{Start: from, End: end}
		lines, _, err := r.Usage.PriceUsage(ctx, account, p, offersOver(be.Status.Offers, p))
		if err != nil {
			return false, fmt.Errorf("looking for the account's first usage: %w", err)
		}
		for _, l := range lines {
			if q, ok := new(big.Rat).SetString(l.Quantity); ok && q.Sign() > 0 {
				return true, nil
			}
		}
		return false, nil
	}
	if used, err := usedBy(until); err != nil || !used {
		return time.Time{}, err
	}
	first := from.Truncate(24 * time.Hour)
	lo, hi := 0, int(until.Sub(first)/(24*time.Hour))
	for lo < hi {
		mid := (lo + hi) / 2
		used, err := usedBy(first.AddDate(0, 0, mid+1))
		if err != nil {
			return time.Time{}, err
		}
		if used {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return first.AddDate(0, 0, lo), nil
}
