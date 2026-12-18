// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// januaryUsage is $20 of compute so far.
func januaryUsage() *fakeUsage {
	return &fakeUsage{amounts: map[string]string{"2027-01-15": "20"}, complete: runDay("2027-01-20")}
}

// previewed asks for a preview and returns it as billing leaves it.
func previewed(t *testing.T, cl client.Client, name, now string, spec billingv1alpha1.InvoiceRequestSpec) *billingv1alpha1.InvoiceRequest {
	t.Helper()
	spec.BillingAccountRef.Name = "acme"
	if spec.Mode == "" {
		spec.Mode = billingv1alpha1.InvoiceRequestModePreview
	}
	ir := &billingv1alpha1.InvoiceRequest{ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: name}, Spec: spec}
	if err := cl.Create(context.Background(), ir); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return runDay(now) }
	r := &InvoicePreviewReconciler{client: cl, Run: &InvoiceRunReconciler{client: cl, Usage: januaryUsage(), now: clock}}
	// A second pass changes nothing.
	for range 2 {
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Get(context.Background(), client.ObjectKeyFromObject(ir), ir); err != nil {
		t.Fatal(err)
	}
	return ir
}

func completed(ir *billingv1alpha1.InvoiceRequest) metav1.Condition {
	if c := apimeta.FindStatusCondition(ir.Status.Conditions, billingv1alpha1.InvoiceRequestConditionCompleted); c != nil {
		return *c
	}
	return metav1.Condition{}
}

func showLines(lines []billingv1alpha1.InvoiceLine) string {
	return showDraft(&billingv1alpha1.InvoiceDraft{Spec: billingv1alpha1.InvoiceDraftSpec{Lines: lines}})
}

// runsInvoices is switched's account on 20 January, once its first invoice
// from billing has gone and the next is built, with a staff line on it.
func runsInvoices(t *testing.T) client.Client {
	t.Helper()
	cl := switched(t)
	for _, at := range []string{"2027-01-15T01:00:00Z", "2027-01-15T01:00:01Z", "2027-01-20T09:00:00Z"} {
		reconcileRun(t, cl, januaryUsage(), at)
	}
	draft := getDraft(t, cl, "acme-2027-02-15")
	draft.Spec.Lines = append(draft.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00",
	})
	if err := cl.Update(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	return cl
}

// draftOffer is an Offer staff haven't published: a third rack, a setup fee
// and the same two racks at a new price.
func draftOffer(t *testing.T, cl client.Client) *billingv1alpha1.Offer {
	t.Helper()
	fee := func(name, amount string, chargeType billingv1alpha1.ChargeType) *billingv1alpha1.ServicePricing {
		p := &billingv1alpha1.ServicePricing{
			ObjectMeta: metav1.ObjectMeta{Namespace: billingv1alpha1.DefaultServicePricingNamespace, Name: name},
			Spec:       billingv1alpha1.ServicePricingSpec{ChargeType: chargeType, Amount: amount, Currency: "USD", DisplayName: name},
		}
		if chargeType == billingv1alpha1.ChargeTypeRecurring {
			p.Spec.Interval = billingv1alpha1.ChargeIntervalMonthly
		}
		return p
	}
	offer := &billingv1alpha1.Offer{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-v2", Labels: map[string]string{billingv1alpha1.ContractBillingAccountLabel: "acme"}},
		Spec: billingv1alpha1.OfferSpec{
			LaunchStage: billingv1alpha1.OfferLaunchStageDraft,
			ServicePricingRefs: []billingv1alpha1.ServicePricingRef{
				{Name: "rack-v2", Key: "rack", Quantity: 2},
				{Name: "third-rack"},
				{Name: "setup"},
			},
		},
	}
	for _, obj := range []client.Object{
		fee("rack-v2", "900", billingv1alpha1.ChargeTypeRecurring), fee("third-rack", "1000", billingv1alpha1.ChargeTypeRecurring),
		fee("setup", "500", billingv1alpha1.ChargeTypeOneTime), offer,
	} {
		if err := cl.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	return offer
}

func TestInvoicePreview(t *testing.T) {
	cl := runsInvoices(t)
	before := showDraft(getDraft(t, cl, "acme-2027-02-15"))
	ir := previewed(t, cl, "next", "2027-01-20T10:00:00Z", billingv1alpha1.InvoiceRequestSpec{})
	if got := showLines(ir.Status.InvoiceLines); got != before {
		t.Errorf("preview:\n%s\nwant the upcoming invoice:\n%s", got, before)
	}
	if ir.Status.Phase != billingv1alpha1.InvoiceRequestPhasePending || ir.Status.Total != "2170.00" ||
		!ir.Status.InvoiceDate.Equal(ptrTime("2027-02-15")) || completed(ir).Reason != previewReasonWaitingForTax {
		t.Errorf("status = %+v, want it waiting for tax", ir.Status)
	}
}

// What staff see before publishing is what the account is invoiced after.
func TestInvoicePreviewOfAnOfferChange(t *testing.T) {
	for name, from := range map[string]string{"straight away": "", "from a later day": "2027-01-25"} {
		t.Run(name, func(t *testing.T) {
			cl := runsInvoices(t)
			before := showDraft(getDraft(t, cl, "acme-2027-02-15"))
			offer := draftOffer(t, cl)
			change := &billingv1alpha1.InvoiceRequestOfferChange{OfferRef: billingv1alpha1.OfferReference{Name: offer.Name}}
			if from != "" {
				change.From = ptrTime(from)
			}
			ir := previewed(t, cl, "change", "2027-01-20T10:00:00Z", billingv1alpha1.InvoiceRequestSpec{OfferChange: change})
			preview := showLines(ir.Status.InvoiceLines)
			for _, want := range []string{"third-rack", "setup", "Remote hands", "Usage Compute 20.00"} {
				if !strings.Contains(preview, want) {
					t.Errorf("preview is missing %q:\n%s", want, preview)
				}
			}
			if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != before {
				t.Fatalf("the preview changed the invoice:\n%s", got)
			}

			// Publish it and move the account, as the portal does.
			snapshots, err := offerSnapshots(context.Background(), cl, offer)
			if err != nil {
				t.Fatal(err)
			}
			offer.Spec.LaunchStage, offer.Spec.ServicePricings = billingv1alpha1.OfferLaunchStageGA, snapshots
			if err := cl.Update(context.Background(), offer); err != nil {
				t.Fatal(err)
			}
			be := getEntitlement(t, cl)
			if from != "" {
				be.Spec.NextOffer = &billingv1alpha1.NextOffer{Name: offer.Name, From: *ptrTime(from)}
				if err := cl.Update(context.Background(), be); err != nil {
					t.Fatal(err)
				}
			} else {
				at := ptrTime("2027-01-20T10:05:00Z")
				be.Status.Offers = append(be.Status.Offers, billingv1alpha1.OfferPeriod{Name: offer.Name, From: *at, MadeAt: at})
				if err := cl.Status().Update(context.Background(), be); err != nil {
					t.Fatal(err)
				}
			}
			reconcileRun(t, cl, januaryUsage(), "2027-01-20T10:10:00Z")
			if got := showDraft(getDraft(t, cl, "acme-2027-02-15")); got != preview {
				t.Errorf("the invoice:\n%s\nwant what was previewed:\n%s", got, preview)
			}
		})
	}
}

func TestInvoicePreviewProblems(t *testing.T) {
	cl := runsInvoices(t)
	offer := draftOffer(t, cl)
	change := func(name string, from *metav1.Time) billingv1alpha1.InvoiceRequestSpec {
		return billingv1alpha1.InvoiceRequestSpec{OfferChange: &billingv1alpha1.InvoiceRequestOfferChange{OfferRef: billingv1alpha1.OfferReference{Name: name}, From: from}}
	}
	fails := func(name string, spec billingv1alpha1.InvoiceRequestSpec, want string) {
		t.Helper()
		ir := previewed(t, cl, name, "2027-01-20T10:00:00Z", spec)
		if ir.Status.Phase != billingv1alpha1.InvoiceRequestPhaseFailed || completed(ir).Status != metav1.ConditionTrue || !strings.Contains(completed(ir).Message, want) || ir.Status.CompletedAt == nil {
			t.Errorf("%s: %s, %q, want Failed saying %q", name, ir.Status.Phase, completed(ir).Message, want)
		}
	}
	fails("missing", change("nope", nil), "not found")
	fails("too-early", change(offer.Name, ptrTime("2026-12-01")), "was on another offer until 2026-12-15")
	offer.Labels[billingv1alpha1.ContractBillingAccountLabel] = "globex"
	if err := cl.Update(context.Background(), offer); err != nil {
		t.Fatal(err)
	}
	fails("another-customers", change(offer.Name, nil), "another billing account's")

	// Billing answers every request: no other provider builds invoices.
	fails("issue", billingv1alpha1.InvoiceRequestSpec{Mode: billingv1alpha1.InvoiceRequestModeIssue}, "Issue isn't supported")

	// An account billing doesn't invoice yet has no upcoming invoice.
	cl = runWorld(t, 15)
	ir := previewed(t, cl, "not-yet", "2027-01-10", billingv1alpha1.InvoiceRequestSpec{})
	if ir.Status.Phase != billingv1alpha1.InvoiceRequestPhaseSucceeded || completed(ir).Reason != billingv1alpha1.InvoiceRequestReasonNothingToInvoice ||
		!strings.Contains(completed(ir).Message, "doesn't invoice this account yet") {
		t.Errorf("not invoiced by billing yet: %s, %+v", ir.Status.Phase, completed(ir))
	}
	fails("not-ours", change("acme-v1", nil), "doesn't invoice this account yet")
}
