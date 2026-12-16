// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/pkg/features"
)

// creditWorld is the invoice run's account with credits, and turns credits
// on.
func creditWorld(t *testing.T, grants ...*billingv1alpha1.CreditGrant) client.Client {
	t.Helper()
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.CreditGrants, true)
	cl := switched(t)
	for _, g := range grants {
		if err := cl.Create(context.Background(), g); err != nil {
			t.Fatal(err)
		}
	}
	return cl
}

// credit is a grant of an amount made on a day, good for days after it, or
// for good when that's zero.
func credit(name, amount, made string, days int, services ...string) *billingv1alpha1.CreditGrant {
	g := &billingv1alpha1.CreditGrant{
		ObjectMeta: metav1.ObjectMeta{Namespace: runNS, Name: name, CreationTimestamp: metav1.NewTime(runDay(made))},
		Spec: billingv1alpha1.CreditGrantSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"}, Amount: amount, Currency: "USD",
			Reason: billingv1alpha1.CreditGrantReasonGoodwill, Description: "for the outage", Services: services,
		},
	}
	if days > 0 {
		g.Spec.ExpiresAfter = &metav1.Duration{Duration: time.Duration(days) * 24 * time.Hour}
	}
	return g
}

// sendAt sends a draft that's ready to go.
func sendAt(t *testing.T, cl client.Client, name, now string) {
	t.Helper()
	r := &InvoiceSendReconciler{client: cl, live: cl, now: func() time.Time { return runDay(now) }}
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: name}}); err != nil {
		t.Fatal(err)
	}
}

// freeze makes a draft ready to send: the account's monthly one, or a
// separate one staff sent.
func freeze(t *testing.T, cl client.Client, name, date string, separate bool) {
	t.Helper()
	d := separateInvoice(billingv1alpha1.InvoiceDraftSendNow)
	d.Name, d.Spec.Date = name, metav1.NewTime(runDay(date))
	if !separate {
		d.Spec.Send = billingv1alpha1.InvoiceDraftSendOnDate
		d.Labels = map[string]string{InvoiceRunAccountLabel: "acme"}
	}
	if err := cl.Create(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	setDraftPhase(t, cl, d, billingv1alpha1.InvoiceDraftPhaseFrozen)
}

// settle has the provider report what an invoice used of each credit, as
// "name amount".
func settle(t *testing.T, cl client.Client, invoice, total string, used ...string) {
	t.Helper()
	inv, ok := getInvoice(t, cl, invoice)
	if !ok {
		t.Fatalf("no invoice %s", invoice)
	}
	inv.Status.CreditsApplied, inv.Status.Credits = total, nil
	for _, u := range used {
		grant, amount, _ := strings.Cut(u, " ")
		inv.Status.Credits = append(inv.Status.Credits, billingv1alpha1.AppliedCredit{Grant: grant, Amount: amount})
	}
	if err := cl.Status().Update(context.Background(), inv); err != nil {
		t.Fatal(err)
	}
}

func offered(t *testing.T, cl client.Client, invoice string) string {
	t.Helper()
	inv, ok := getInvoice(t, cl, invoice)
	if !ok {
		return "not sent"
	}
	var out []string
	for _, c := range inv.Spec.Credits {
		s := c.Grant + " " + c.Amount
		if len(c.Services) > 0 {
			s += " for " + strings.Join(c.Services, "+")
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// grantAt is a grant's status, worked out at now: its phase, what's used of
// it and what's left.
func grantAt(t *testing.T, cl client.Client, name, now string) (string, reconcile.Result) {
	t.Helper()
	r := &CreditGrantReconciler{client: cl, now: func() time.Time { return runDay(now) }}
	key := types.NamespacedName{Namespace: runNS, Name: name}
	res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key})
	if err != nil {
		t.Fatal(err)
	}
	var g billingv1alpha1.CreditGrant
	if err := cl.Get(context.Background(), key, &g); err != nil {
		t.Fatal(err)
	}
	if c := apimeta.FindStatusCondition(g.Status.Conditions, billingv1alpha1.CreditGrantConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("%s: Ready = %+v", name, c)
	}
	return string(g.Status.Phase) + " used " + g.Status.Used + " left " + g.Status.Remaining, res
}

func TestInvoiceOffersCreditsInOrder(t *testing.T) {
	other := credit("other-account", "10.00", "2026-01-01", 0)
	other.Spec.BillingAccountRef.Name = "other"
	voided := credit("voided", "10.00", "2026-01-01", 0)
	voided.Spec.Voided = true
	cl := creditWorld(t,
		credit("new", "40.00", "2027-01-05", 0),
		credit("old", "30.00", "2026-06-01", 0),
		credit("racks", "25.5", "2027-01-06", 0, "rack"),
		credit("ends-later", "20.00", "2026-12-01", 90),
		credit("ends-first", "10.00", "2027-01-01", 30),
		credit("ended", "5.00", "2026-06-01", 30),
		other, voided,
	)
	freeze(t, cl, "acme-2027-01-15", "2027-01-15", false)
	sendAt(t, cl, "acme-2027-01-15", "2027-01-15T04:00:00Z")
	want := "ends-first 10.00, ends-later 20.00, racks 25.50 for rack, old 30.00, new 40.00"
	if got := offered(t, cl, "acme-2027-01-15"); got != want {
		t.Errorf("offered %q, want %q", got, want)
	}
}

// A credit is offered to one invoice at a time, and the next gets what's
// left of it.
func TestInvoicesShareACredit(t *testing.T) {
	cl := creditWorld(t, credit("goodwill", "100.00", "2027-01-01", 0))
	freeze(t, cl, "first", "2027-01-15", true)
	freeze(t, cl, "second", "2027-01-15", true)
	sendAt(t, cl, "first", "2027-01-15T04:00:00Z")
	sendAt(t, cl, "second", "2027-01-15T04:00:01Z")
	if got := offered(t, cl, "first"); got != "goodwill 100.00" {
		t.Errorf("first was offered %q", got)
	}
	if got := offered(t, cl, "second"); got != "not sent" {
		t.Fatalf("second was offered %q before first had settled", got)
	}
	d := getDraft(t, cl, "second")
	c := apimeta.FindStatusCondition(d.Status.Conditions, billingv1alpha1.InvoiceDraftConditionSent)
	if d.Status.Phase != billingv1alpha1.InvoiceDraftPhaseFrozen || c == nil || c.Reason != billingv1alpha1.InvoiceDraftReasonWaitingForCredit || !strings.Contains(c.Message, "first") {
		t.Errorf("second is %s, Sent = %+v, want it waiting for first", d.Status.Phase, c)
	}

	// Reconciled again for first, whose draft is already sent, nothing
	// changes, and first settling brings second back.
	sendAt(t, cl, "first", "2027-01-15T04:00:02Z")
	settle(t, cl, "first", "70.00", "goodwill 70.00")
	first, _ := getInvoice(t, cl, "first")
	r := &InvoiceSendReconciler{client: cl, live: cl}
	if reqs := r.draftsWaitingForCredit(context.Background(), first); len(reqs) != 1 || reqs[0].Name != "second" {
		t.Errorf("first settling reconciles %v, want second", reqs)
	}
	sendAt(t, cl, "second", "2027-01-15T04:01:00Z")
	if got := offered(t, cl, "second"); got != "goodwill 30.00" {
		t.Errorf("second was offered %q, want the 30.00 left", got)
	}
	if c := apimeta.FindStatusCondition(getDraft(t, cl, "second").Status.Conditions, billingv1alpha1.InvoiceDraftConditionSent); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Sent = %+v once it's sent", c)
	}
	settle(t, cl, "second", "30.00", "goodwill 30.00")

	// All used: the next is offered none, and waits for nothing.
	freeze(t, cl, "third", "2027-01-16", true)
	sendAt(t, cl, "third", "2027-01-16T04:00:00Z")
	if got := offered(t, cl, "third"); got != "" {
		t.Errorf("third was offered %q, want nothing", got)
	}
	if got, _ := grantAt(t, cl, "goodwill", "2027-01-16"); got != "Active used 100.00 left 0.00" {
		t.Errorf("goodwill is %s", got)
	}

	// Voiding the first gives back what it used.
	settle(t, cl, "first", "0.00")
	if got, _ := grantAt(t, cl, "goodwill", "2027-01-17"); got != "Active used 30.00 left 70.00" {
		t.Errorf("goodwill is %s after its invoice was voided", got)
	}
}

// An account without credit isn't held up, and neither is anyone while
// credits are off.
func TestInvoiceWithoutCreditDoesntWait(t *testing.T) {
	cl := creditWorld(t)
	freeze(t, cl, "first", "2027-01-15", true)
	sendAt(t, cl, "first", "2027-01-15T04:00:00Z")
	if err := cl.Create(context.Background(), credit("goodwill", "100.00", "2027-01-15T05:00:00Z", 0)); err != nil {
		t.Fatal(err)
	}
	// first was offered nothing, so nothing is waiting on it.
	freeze(t, cl, "second", "2027-01-15", true)
	sendAt(t, cl, "second", "2027-01-15T06:00:00Z")
	if got := offered(t, cl, "second"); got != "goodwill 100.00" {
		t.Errorf("second was offered %q", got)
	}

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.CreditGrants, false)
	freeze(t, cl, "third", "2027-01-15", true)
	sendAt(t, cl, "third", "2027-01-15T07:00:00Z")
	if got := offered(t, cl, "third"); got != "" {
		t.Errorf("third was offered %q with credits off", got)
	}
}

// A 30 day credit made on 20 December expires on 19 January. The invoice of
// 15 February is for a month it was good in; one staff send after it has
// expired isn't.
func TestExpiredCreditPaysForThePeriodItExpiredIn(t *testing.T) {
	cl := creditWorld(t, credit("welcome", "50.00", "2026-12-20", 30))
	if got, res := grantAt(t, cl, "welcome", "2027-01-18"); got != "Active used 0.00 left 50.00" || res.RequeueAfter < 24*time.Hour || res.RequeueAfter > 25*time.Hour {
		t.Errorf("welcome is %s, looked at again in %s, want when it expires", got, res.RequeueAfter)
	}
	draft := separateInvoice(billingv1alpha1.InvoiceDraftSendOnDate)
	draft.Name, draft.Spec.Date = "acme-2027-02-15", metav1.NewTime(runDay("2027-02-15"))
	if err := cl.Create(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	if got, _ := grantAt(t, cl, "welcome", "2027-01-20"); got != "Expired used 0.00 left 50.00" {
		t.Errorf("welcome is %s with the invoice for its last period to come", got)
	}

	freeze(t, cl, "separate", "2027-02-01", true)
	sendAt(t, cl, "separate", "2027-02-01T04:00:00Z")
	if got := offered(t, cl, "separate"); got != "" {
		t.Errorf("the separate invoice was offered %q, an expired credit", got)
	}

	setDraftPhase(t, cl, draft, billingv1alpha1.InvoiceDraftPhaseFrozen)
	sendAt(t, cl, "acme-2027-02-15", "2027-02-15T04:00:00Z")
	if got := offered(t, cl, "acme-2027-02-15"); got != "welcome 50.00" {
		t.Errorf("the February invoice was offered %q", got)
	}
	settle(t, cl, "acme-2027-02-15", "20.00", "welcome 20.00")
	if got, _ := grantAt(t, cl, "welcome", "2027-02-15T05:00:00Z"); got != "Expired used 20.00 left 0.00" {
		t.Errorf("welcome is %s after its last invoice", got)
	}
	freeze(t, cl, "acme-2027-03-15", "2027-03-15", false)
	sendAt(t, cl, "acme-2027-03-15", "2027-03-15T04:00:00Z")
	if got := offered(t, cl, "acme-2027-03-15"); got != "" {
		t.Errorf("the March invoice was offered %q", got)
	}
}

func TestVoidedCredit(t *testing.T) {
	cl := creditWorld(t, credit("mistake", "50.00", "2027-01-01", 0))
	freeze(t, cl, "first", "2027-01-15", true)
	sendAt(t, cl, "first", "2027-01-15T04:00:00Z")
	settle(t, cl, "first", "20.00", "mistake 20.00")
	var g billingv1alpha1.CreditGrant
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: runNS, Name: "mistake"}, &g); err != nil {
		t.Fatal(err)
	}
	g.Spec.Voided = true
	if err := cl.Update(context.Background(), &g); err != nil {
		t.Fatal(err)
	}
	if got, _ := grantAt(t, cl, "mistake", "2027-01-16"); got != "Voided used 20.00 left 0.00" {
		t.Errorf("mistake is %s", got)
	}
}

func TestCreditGrantReconciledForItsAccount(t *testing.T) {
	other := credit("other", "1.00", "2027-01-01", 0)
	other.Spec.BillingAccountRef.Name = "other"
	cl := creditWorld(t, credit("a", "1.00", "2027-01-01", 0), credit("b", "1.00", "2027-01-01", 0), other)
	r := &CreditGrantReconciler{client: cl}
	var got []string
	for _, req := range r.grantsOfAccount(func(client.Object) string { return "acme" })(context.Background(), &billingv1alpha1.Invoice{ObjectMeta: metav1.ObjectMeta{Namespace: runNS}}) {
		got = append(got, req.Name)
	}
	if slices.Sort(got); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("reconciles %v, want a and b", got)
	}
}
