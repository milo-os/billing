// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

const heldTemplate = "tmpl-held"

// heldDraft is Acme's invoice of 1 February, held for two reasons.
func heldDraft() *billingv1alpha1.InvoiceDraft {
	return &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-billing-2027-02-01", Namespace: emailTestOrgNamespace, UID: "draft-uid"},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme-billing"},
			Date:              metav1.NewTime(runDay("2027-02-01")),
		},
		Status: billingv1alpha1.InvoiceDraftStatus{
			Phase: billingv1alpha1.InvoiceDraftPhaseHeld, Total: "4150.00",
			Holds: []billingv1alpha1.InvoiceDraftHold{
				{Check: "LargeFirstInvoice", Message: "it's the account's first invoice and comes to $4150.00, over the limit of $1000.00"},
				{Check: "LateUsage", Message: "$120.00 of usage arrived late."},
			},
		},
	}
}

func newHeldReconciler(objs ...client.Object) (*InvoiceHeldEmailReconciler, client.Client) {
	c := fake.NewClientBuilder().WithScheme(emailTestScheme()).WithObjects(objs...).
		WithStatusSubresource(&billingv1alpha1.InvoiceDraft{}).Build()
	return &InvoiceHeldEmailReconciler{
		client: c, reader: c, EmailNamespace: emailTestNamespace, EmailTemplate: heldTemplate,
		SupportEmailAddress: "support@datum.net", StaffPortalURL: "https://staff.datum.net/",
	}, c
}

func reconcileHeld(t *testing.T, r *InvoiceHeldEmailReconciler) {
	t.Helper()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: emailTestOrgNamespace, Name: "acme-billing-2027-02-01"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

// Support is told of a held invoice once, however often it's brought up to
// date or whatever it's held for next.
func TestInvoiceHeldEmail(t *testing.T) {
	r, c := newHeldReconciler(append(emailTestFixtures(), heldDraft())...)
	reconcileHeld(t, r)

	email := sentEmailsByTemplate(t, c)[heldTemplate]
	if email.Spec.Recipient.EmailAddress != "support@datum.net" {
		t.Errorf("it goes to %+v, want support@datum.net", email.Spec.Recipient)
	}
	assertVariables(t, email, map[string]string{
		"AccountName":      "acme-billing",
		"OrganizationName": "Acme Corp",
		"InvoiceDate":      "February 1, 2027",
		"Amount":           "$4,150.00",
		"Reasons":          "It's the account's first invoice and comes to $4150.00, over the limit of $1000.00.\n$120.00 of usage arrived late.",
		"ReviewUrl":        "https://staff.datum.net/customers/billing-accounts/acme/acme-billing/invoices",
	})

	var draft billingv1alpha1.InvoiceDraft
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(heldDraft()), &draft); err != nil {
		t.Fatal(err)
	}
	draft.Status.Holds = []billingv1alpha1.InvoiceDraftHold{{Check: "UsageChange", Message: "compute is up"}}
	if err := c.Status().Update(context.Background(), &draft); err != nil {
		t.Fatal(err)
	}
	reconcileHeld(t, r)
	if n := len(sentEmailsByTemplate(t, c)); n != 1 {
		t.Errorf("sent %d emails, want 1", n)
	}
}

func TestInvoiceHeldEmailNamesTheAccount(t *testing.T) {
	account := func(displayName, businessName string) *billingv1alpha1.BillingAccount {
		a := &billingv1alpha1.BillingAccount{ObjectMeta: metav1.ObjectMeta{Name: "acme-billing"}}
		if displayName != "" {
			a.Annotations = map[string]string{displayNameAnnotation: displayName}
		}
		if businessName != "" {
			a.Spec.ContactInfo = &billingv1alpha1.BillingContactInfo{BusinessName: businessName}
		}
		return a
	}
	for _, tc := range []struct{ displayName, businessName, want string }{
		{"Acme Operations", "Acme Ltd", "Acme Operations"},
		{"", "Acme Ltd", "Acme Ltd"},
		{"", "", "acme-billing"},
	} {
		if got := billingAccountDisplayName(account(tc.displayName, tc.businessName)); got != tc.want {
			t.Errorf("display name %q and business name %q: %q, want %q", tc.displayName, tc.businessName, got, tc.want)
		}
	}
}

func TestInvoiceHeldEmailSendsNothing(t *testing.T) {
	for name, change := range map[string]func(*InvoiceHeldEmailReconciler, *billingv1alpha1.InvoiceDraft){
		"it isn't held": func(_ *InvoiceHeldEmailReconciler, d *billingv1alpha1.InvoiceDraft) {
			d.Status.Phase, d.Status.Holds = billingv1alpha1.InvoiceDraftPhaseDraft, nil
		},
		"staff released it": func(_ *InvoiceHeldEmailReconciler, d *billingv1alpha1.InvoiceDraft) {
			d.Spec.Release, d.Spec.ReleaseGeneration = true, 1
		},
		"nothing is wrong any more": func(_ *InvoiceHeldEmailReconciler, d *billingv1alpha1.InvoiceDraft) { d.Status.Holds = nil },
		"its account is gone": func(_ *InvoiceHeldEmailReconciler, d *billingv1alpha1.InvoiceDraft) {
			d.Spec.BillingAccountRef.Name = "gone"
		},
		"there's no support address": func(r *InvoiceHeldEmailReconciler, _ *billingv1alpha1.InvoiceDraft) {
			r.SupportEmailAddress = ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, settings := heldDraft(), &InvoiceHeldEmailReconciler{SupportEmailAddress: "support@datum.net"}
			change(settings, d)
			r, c := newHeldReconciler(append(emailTestFixtures(), d)...)
			r.SupportEmailAddress = settings.SupportEmailAddress
			reconcileHeld(t, r)
			if sent := sentEmailsByTemplate(t, c); len(sent) != 0 {
				t.Errorf("sent %v", sent)
			}
		})
	}
}

func TestHoldReasons(t *testing.T) {
	got := holdReasons([]billingv1alpha1.InvoiceDraftHold{{Message: "élan usage is up"}, {Message: " "}, {Message: "it has 300 lines."}})
	if want := "Élan usage is up.\nIt has 300 lines."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
