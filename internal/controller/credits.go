// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
	"go.miloapis.com/billing/pkg/credits"
	"go.miloapis.com/billing/pkg/features"
)

const (
	// creditWaitRequeue is how soon a draft waiting for credit is looked at
	// again, if the invoice it waits for hasn't brought it back.
	creditWaitRequeue = time.Minute
	// maxInvoiceCredits is the most credits an Invoice names.
	maxInvoiceCredits = 50
)

// grantLedger is where a credit stands: what it was, and what invoices have
// used of it, in cents.
type grantLedger struct {
	amount, used int64
}

func (l grantLedger) left() int64 { return max(l.amount-l.used, 0) }

// ledgerOf adds up what invoices have used of a grant.
func ledgerOf(g *billingv1alpha1.CreditGrant, invoices []billingv1alpha1.Invoice) (grantLedger, error) {
	amount, err := credits.Cents(g.Spec.Amount)
	if err != nil {
		return grantLedger{}, fmt.Errorf("credit grant %s: %w", g.Name, err)
	}
	l := grantLedger{amount: amount}
	for _, inv := range invoices {
		for _, c := range inv.Status.Credits {
			if c.Grant != g.Name {
				continue
			}
			used, err := credits.Cents(c.Amount)
			if err != nil {
				return grantLedger{}, fmt.Errorf("credit on invoice %s: %w", inv.Name, err)
			}
			l.used += used
		}
	}
	return l, nil
}

// creditSettled reports whether the provider has settled what an invoice
// uses of the credits it was offered.
func creditSettled(inv *billingv1alpha1.Invoice) bool {
	return len(inv.Spec.Credits) == 0 || inv.Status.CreditsApplied != ""
}

// grantExpiry is when a grant expires, zero for one that doesn't. A grant is
// active from when it's made.
func grantExpiry(g *billingv1alpha1.CreditGrant) time.Time {
	if g.Spec.ExpiresAfter == nil {
		return time.Time{}
	}
	return g.CreationTimestamp.Add(g.Spec.ExpiresAfter.Duration)
}

// paysFor reports whether a grant can be used on the invoice for a draft,
// sent now. An account's monthly invoice goes out after the month it's for,
// so a credit that was still good in that month pays for it. Any other
// invoice needs a credit that's good today.
func paysFor(g *billingv1alpha1.CreditGrant, d *billingv1alpha1.InvoiceDraft, now time.Time) bool {
	if g.Spec.Voided || !g.DeletionTimestamp.IsZero() {
		return false
	}
	expiry := grantExpiry(g)
	if expiry.IsZero() || now.Before(expiry) {
		return true
	}
	return !validation.IsSeparateInvoice(d) && invoicePeriod(d).Start.Time.Before(expiry)
}

// creditOrder is the order credits are used in: the one expiring first,
// then one limited to some services before one that pays for anything, then
// the oldest.
func creditOrder(a, b *billingv1alpha1.CreditGrant) int {
	ea, eb := grantExpiry(a), grantExpiry(b)
	switch {
	case ea.IsZero() != eb.IsZero():
		if ea.IsZero() {
			return 1
		}
		return -1
	case !ea.Equal(eb):
		return ea.Compare(eb)
	case (len(a.Spec.Services) > 0) != (len(b.Spec.Services) > 0):
		if len(a.Spec.Services) > 0 {
			return -1
		}
		return 1
	}
	return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Name, b.Name))
}

// invoiceCredits is the credits the invoice for a draft may use, in order.
// waitingFor is an earlier invoice of the account's that has to settle what
// it uses first.
func (r *InvoiceSendReconciler) invoiceCredits(ctx context.Context, d *billingv1alpha1.InvoiceDraft) (offered []billingv1alpha1.InvoiceCredit, waitingFor string, err error) {
	if !utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants) {
		return nil, "", nil
	}
	account := d.Spec.BillingAccountRef.Name
	var list billingv1alpha1.CreditGrantList
	if err := r.live.List(ctx, &list, client.InNamespace(d.Namespace)); err != nil {
		return nil, "", fmt.Errorf("listing credit grants: %w", err)
	}
	now := nowFrom(r.now)
	var grants []*billingv1alpha1.CreditGrant
	for i := range list.Items {
		if g := &list.Items[i]; g.Spec.BillingAccountRef.Name == account && paysFor(g, d, now) {
			grants = append(grants, g)
		}
	}
	if len(grants) == 0 {
		return nil, "", nil
	}

	var invoices billingv1alpha1.InvoiceList
	if err := r.live.List(ctx, &invoices, client.InNamespace(d.Namespace)); err != nil {
		return nil, "", fmt.Errorf("listing invoices: %w", err)
	}
	invoices.Items = slices.DeleteFunc(invoices.Items, func(inv billingv1alpha1.Invoice) bool {
		return inv.Spec.BillingAccountRef.Name != account
	})
	for i := range invoices.Items {
		// This draft's own Invoice is one a retry finds it already made.
		if inv := &invoices.Items[i]; inv.Name != d.Name && !creditSettled(inv) {
			return nil, inv.Name, nil
		}
	}

	slices.SortFunc(grants, creditOrder)
	for _, g := range grants {
		ledger, err := ledgerOf(g, invoices.Items)
		if err != nil {
			return nil, "", err
		}
		if ledger.left() == 0 {
			continue
		}
		offered = append(offered, billingv1alpha1.InvoiceCredit{
			Grant: g.Name, Amount: credits.Format(ledger.left()), Services: g.Spec.Services,
		})
		if len(offered) == maxInvoiceCredits {
			break
		}
	}
	return offered, "", nil
}

// waitForCredit says on a draft which invoice it's waiting for.
func (r *InvoiceSendReconciler) waitForCredit(ctx context.Context, d *billingv1alpha1.InvoiceDraft, invoice string) error {
	base := d.DeepCopy()
	apimeta.SetStatusCondition(&d.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.InvoiceDraftConditionSent, Status: metav1.ConditionFalse, Reason: billingv1alpha1.InvoiceDraftReasonWaitingForCredit,
		Message: fmt.Sprintf("Waiting to know what invoice %s uses of the account's credit", invoice), ObservedGeneration: d.Generation,
	})
	if apiequality.Semantic.DeepEqual(base.Status, d.Status) {
		return nil
	}
	if err := r.client.Status().Update(ctx, d); err != nil {
		return fmt.Errorf("updating invoice draft %s: %w", d.Name, err)
	}
	log.FromContext(ctx).Info("an invoice is waiting for credit", "invoiceDraft", d.Name, "waitingFor", invoice)
	return nil
}

// draftsWaitingForCredit is the account's drafts that were waiting for an
// invoice to settle what credit it uses.
func (r *InvoiceSendReconciler) draftsWaitingForCredit(ctx context.Context, obj client.Object) []reconcile.Request {
	inv, ok := obj.(*billingv1alpha1.Invoice)
	if !ok || len(inv.Spec.Credits) == 0 || !creditSettled(inv) {
		return nil
	}
	var drafts billingv1alpha1.InvoiceDraftList
	if err := r.client.List(ctx, &drafts, client.InNamespace(inv.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "listing the drafts waiting for an invoice's credit", "invoice", inv.Name)
		return nil
	}
	var out []reconcile.Request
	for i := range drafts.Items {
		d := &drafts.Items[i]
		if d.Spec.BillingAccountRef.Name == inv.Spec.BillingAccountRef.Name && readyToSend(d) {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: d.Namespace, Name: d.Name}})
		}
	}
	return out
}
