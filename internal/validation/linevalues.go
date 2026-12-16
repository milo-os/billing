// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// What a line on an invoice comes to, and the dates it's for.

// serviceDateLayout is how the dates of a service period are written.
const serviceDateLayout = "2006-01-02"

// Bounds on a line's service period, counted from the day it's added. They
// catch typos in the year, not real lines.
const (
	servicePeriodMaxYearsBack  = 2
	servicePeriodMaxYearsAhead = 5
	servicePeriodMaxYearsLong  = 5
)

// accountBillingDay is the day of the month an account bills on, for a
// line's default service period: its contract's billing day from the
// contract's start until it stops, and otherwise its invoice day.
func accountBillingDay(account *billingv1alpha1.BillingAccount, now time.Time) int32 {
	if account != nil && account.Status.Contract != nil &&
		account.Status.Contract.BillingDayOfMonth > 0 &&
		!account.Status.Contract.StartsAt.After(now) &&
		!account.Status.Contract.StoppedBy(now) {
		return account.Status.Contract.BillingDayOfMonth
	}
	return AccountInvoiceDay(account)
}

// billingPeriodContaining is the billing period now's UTC day is in, for an
// account billed on billingDay.
func billingPeriodContaining(billingDay int32, now time.Time) billingv1alpha1.ServicePeriod {
	day := int(billingDay)
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	start := billingDateIn(today.Year(), today.Month(), day)
	if start.After(today) {
		start = billingDateIn(today.Year(), today.Month()-1, day)
	}
	next := billingDateIn(start.Year(), start.Month()+1, day)
	return billingv1alpha1.ServicePeriod{
		Start: start.Format(serviceDateLayout),
		End:   next.AddDate(0, 0, -1).Format(serviceDateLayout),
	}
}

// billingDateIn is day of the given month, or the month's last day when
// it's shorter. month may be out of range; it's normalized.
func billingDateIn(year int, month time.Month, day int) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	if last := first.AddDate(0, 1, -1).Day(); day > last {
		day = last
	}
	return time.Date(first.Year(), first.Month(), day, 0, 0, 0, 0, time.UTC)
}

// defaultPricingNamespace is where the catalog's ServicePricings live.
const defaultPricingNamespace = "milo-system"

// lineAmounts works out what a staff line comes to, rounded to
// the cent, and what its discount takes off.
func lineAmounts(quantity, unitAmount, discountPercent string) (total, discount *big.Rat, err error) {
	qty, ok := new(big.Rat).SetString(quantity)
	if !ok || qty.Sign() <= 0 {
		return nil, nil, fmt.Errorf("quantity %q isn't a positive decimal", quantity)
	}
	unit, ok := new(big.Rat).SetString(unitAmount)
	if !ok || unit.Sign() < 0 {
		return nil, nil, fmt.Errorf("unitAmount %q isn't a decimal amount", unitAmount)
	}
	exact := new(big.Rat).Mul(qty, unit)
	total, ok = roundToCents(exact)
	if !ok {
		return nil, nil, fmt.Errorf("%s × %s comes to %s, exactly half a cent, which Stripe may round either way; change the quantity or the price",
			quantity, unitAmount, exact.FloatString(3))
	}
	discount = new(big.Rat)
	if discountPercent != "" {
		pct, ok := new(big.Rat).SetString(discountPercent)
		if !ok || pct.Sign() <= 0 || pct.Cmp(big.NewRat(100, 1)) > 0 {
			return nil, nil, fmt.Errorf("discountPercent %q must be more than 0 and at most 100", discountPercent)
		}
		discount.Mul(total, new(big.Rat).Quo(pct, big.NewRat(100, 1)))
		if !wholeCents(discount) {
			return nil, nil, fmt.Errorf("a %s%% discount on %s comes to %s, which isn't whole cents; change the discount",
				discountPercent, total.FloatString(2), discount.FloatString(4))
		}
	}
	return total, discount, nil
}

// roundToCents rounds a non-negative r to the nearest cent. It returns
// false when r is exactly half a cent from two, a tie Stripe may round
// differently.
func roundToCents(r *big.Rat) (*big.Rat, bool) {
	cents := new(big.Rat).Mul(r, big.NewRat(100, 1))
	if cents.IsInt() {
		return r, true
	}
	whole := new(big.Int).Quo(cents.Num(), cents.Denom())
	frac := new(big.Rat).Sub(cents, new(big.Rat).SetInt(whole))
	switch frac.Cmp(big.NewRat(1, 2)) {
	case 0:
		return nil, false
	case 1:
		whole.Add(whole, big.NewInt(1))
	}
	return new(big.Rat).SetFrac(whole, big.NewInt(100)), true
}

// wholeCents reports whether r is a whole number of cents.
func wholeCents(r *big.Rat) bool {
	return new(big.Rat).Mul(r, big.NewRat(100, 1)).IsInt()
}

// unitAmountMaxDecimals is the most decimal places a line's unit price
// may have, as spec.unitAmount's pattern allows.
const unitAmountMaxDecimals = 12

// UnitAmountString returns amount as a line's unit price: at least two
// decimal places, and no trailing zeros past them ("300" is "300.00",
// "26.4807290" is "26.480729"). It returns false for a negative amount, or
// one with more than twelve decimal places that aren't zeros.
func UnitAmountString(amount string) (string, bool) {
	r, ok := new(big.Rat).SetString(amount)
	if !ok || r.Sign() < 0 {
		return "", false
	}
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(unitAmountMaxDecimals), nil)))
	if !scaled.IsInt() {
		return "", false
	}
	s := r.FloatString(unitAmountMaxDecimals)
	s = strings.TrimRight(s, "0")
	if dot := strings.IndexByte(s, '.'); len(s)-dot-1 < 2 {
		s += strings.Repeat("0", 2-(len(s)-dot-1))
	}
	return s, true
}

// accountSentInvoices reports whether the account's invoices are sent to
// be paid by their due date (an Invoice payment arrangement), rather than
// charged to its payment method.
func accountSentInvoices(account *billingv1alpha1.BillingAccount) bool {
	arr := account.Status.PaymentArrangement
	return arr != nil && arr.Type == billingv1alpha1.BillingArrangementTypeInvoice
}

func equalDays(a, b *int32) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// accountContractHasPricing reports whether the account's Offer, through
// its BillingEntitlement, references the named pricing.
func accountContractHasPricing(ctx context.Context, c client.Reader, account *billingv1alpha1.BillingAccount,
	pricingNamespace, pricingName string) (bool, error) {
	var entitlements billingv1alpha1.BillingEntitlementList
	if err := c.List(ctx, &entitlements, client.InNamespace(account.Namespace)); err != nil {
		return false, fmt.Errorf("listing billing entitlements: %w", err)
	}
	for _, ent := range entitlements.Items {
		if ent.Spec.BillingAccountRef.Name != account.Name || !ent.DeletionTimestamp.IsZero() {
			continue
		}
		var offer billingv1alpha1.Offer
		if err := c.Get(ctx, types.NamespacedName{Name: ent.Spec.OfferRef.Name}, &offer); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return false, fmt.Errorf("reading offer %q: %w", ent.Spec.OfferRef.Name, err)
		}
		for _, ref := range offer.Spec.ServicePricingRefs {
			refNS := ref.Namespace
			if refNS == "" {
				refNS = defaultPricingNamespace
			}
			if ref.Name == pricingName && refNS == pricingNamespace {
				return true, nil
			}
		}
	}
	return false, nil
}

// accountGoing reports whether obj's billing account or namespace is being
// deleted or already gone. Records kept for an account's history are let go
// with it.
func accountGoing(ctx context.Context, c client.Reader, obj client.Object, accountName string) (bool, error) {
	if c == nil {
		return false, nil
	}
	if obj.GetNamespace() != "" {
		var ns corev1.Namespace
		if err := c.Get(ctx, client.ObjectKey{Name: obj.GetNamespace()}, &ns); err == nil && !ns.DeletionTimestamp.IsZero() {
			return true, nil
		}
	}
	if accountName == "" {
		return false, nil
	}
	var account billingv1alpha1.BillingAccount
	if err := c.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: accountName}, &account); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("reading billing account: %w", err)
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "BillingAccount" && ref.UID != "" && ref.UID != account.UID {
			return true, nil
		}
	}
	return !account.DeletionTimestamp.IsZero(), nil
}
