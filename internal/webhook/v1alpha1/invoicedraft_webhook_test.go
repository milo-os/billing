// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

func TestInvoiceDraftWebhook_BillingLines(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := authorizationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const controller = "system:serviceaccount:billing-system:billing-controller-manager"
	sars := 0
	cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			sar, ok := obj.(*authorizationv1.SubjectAccessReview)
			if !ok {
				return c.Create(ctx, obj, opts...)
			}
			sars++
			attrs := sar.Spec.ResourceAttributes
			if attrs.Verb != validation.InvoiceDraftBillingLinesVerb || attrs.Resource != "invoicedrafts" ||
				attrs.Namespace != "organization-acme" || attrs.Name != "acme-2027-01-15" {
				t.Fatalf("SubjectAccessReview for %+v", attrs)
			}
			sar.Status.Allowed = sar.Spec.User == controller
			return nil
		},
	}).Build()
	day := time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)
	w := &invoiceDraftWebhook{Client: cl, reader: cl, now: func() time.Time { return day }}
	draft := func(lines ...billingv1alpha1.InvoiceLine) *billingv1alpha1.InvoiceDraft {
		return &billingv1alpha1.InvoiceDraft{
			ObjectMeta: metav1.ObjectMeta{Namespace: "organization-acme", Name: "acme-2027-01-15"},
			Spec:       billingv1alpha1.InvoiceDraftSpec{Date: metav1.NewTime(day), Lines: lines},
			Status:     billingv1alpha1.InvoiceDraftStatus{Phase: billingv1alpha1.InvoiceDraftPhaseDraft},
		}
	}
	service := billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceService, Description: "Rack, Dallas", Amount: "1000.00",
		Period: &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(day), End: metav1.NewTime(day.AddDate(0, 1, 0))},
	}
	staff := billingv1alpha1.InvoiceLine{Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00",
		Period: &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(day), End: metav1.NewTime(day.AddDate(0, 0, 1))}}
	as := func(user string) context.Context {
		return admission.NewContextWithRequest(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UserInfo: authenticationv1.UserInfo{Username: user},
		}})
	}

	if _, err := w.ValidateUpdate(as(controller), draft(staff), draft(service, staff)); err != nil {
		t.Errorf("billing adding its line: %v", err)
	}
	if _, err := w.ValidateUpdate(as("staff@example.com"), draft(staff), draft(service, staff)); !apierrors.IsInvalid(err) {
		t.Errorf("staff adding a billing line: err = %v, want Invalid", err)
	}
	before := sars
	if _, err := w.ValidateUpdate(as("staff@example.com"), draft(service), draft(service, staff)); err != nil {
		t.Errorf("staff adding their line: %v", err)
	}
	if sars != before {
		t.Error("asked IAM about an update that doesn't touch billing's lines")
	}

	// Only billing moves an upcoming invoice, and only while it's building it.
	moved := draft(service)
	moved.Spec.Date = metav1.NewTime(day.AddDate(0, 0, 5))
	if _, err := w.ValidateUpdate(as(controller), draft(service), moved); err != nil {
		t.Errorf("billing moving the upcoming invoice: %v", err)
	}
	if _, err := w.ValidateUpdate(as("staff@example.com"), draft(service), moved); !apierrors.IsInvalid(err) {
		t.Errorf("staff moving the upcoming invoice: err = %v, want Invalid", err)
	}
	frozen := draft(service)
	frozen.Status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
	if _, err := w.ValidateUpdate(as(controller), frozen, moved); !apierrors.IsInvalid(err) {
		t.Errorf("billing moving a frozen invoice: err = %v, want Invalid", err)
	}

	// Only billing puts back a separate invoice that's being sent.
	sending := draft(service)
	sending.Spec.Send, sending.Spec.SendGeneration = billingv1alpha1.InvoiceDraftSendNow, 1
	putBack := draft(service)
	putBack.Spec.Send = billingv1alpha1.InvoiceDraftSendManual
	if _, err := w.ValidateUpdate(as(controller), sending, putBack); err != nil {
		t.Errorf("billing putting back an invoice being sent: %v", err)
	}
	if _, err := w.ValidateUpdate(as("staff@example.com"), sending, putBack); !apierrors.IsInvalid(err) {
		t.Errorf("staff putting back an invoice being sent: err = %v, want Invalid", err)
	}

	// The services on a separate invoice are checked against the account's.
	unknown := draft(service)
	unknown.Spec.Send, unknown.Spec.Services = billingv1alpha1.InvoiceDraftSendManual, []billingv1alpha1.InvoiceDraftService{{Key: "rack"}}
	if _, err := w.ValidateUpdate(as("staff@example.com"), putBack, unknown); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.services") {
		t.Errorf("naming a service of an account billing doesn't invoice: err = %v, want Invalid", err)
	}

	// Whoever asks is who added the line, whatever they say.
	claimed := draft(staff)
	claimed.Spec.Lines[0].Quantity, claimed.Spec.Lines[0].UnitAmount, claimed.Spec.Lines[0].AddedBy = "1", "150.00", "sam@example.com"
	if err := w.Default(as("staff@example.com"), claimed); err != nil {
		t.Fatal(err)
	}
	if got := claimed.Spec.Lines[0].AddedBy; got != "staff@example.com" {
		t.Errorf("a line staff say sam added was added by %s", got)
	}
	if _, err := w.ValidateCreate(as(controller), draft()); err != nil {
		t.Errorf("billing making an upcoming invoice with nothing on it yet: %v", err)
	}
	if _, err := w.ValidateCreate(as("staff@example.com"), draft()); !apierrors.IsInvalid(err) {
		t.Errorf("staff making the upcoming invoice: err = %v, want Invalid", err)
	}
}

func TestInvoiceDraftWebhook_StaffLines(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	account := &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "organization-acme", Name: "acme", UID: "acme-uid"},
		Spec:       billingv1alpha1.BillingAccountSpec{CurrencyCode: "USD"},
		Status: billingv1alpha1.BillingAccountStatus{Conditions: []metav1.Condition{{
			Type: billingv1alpha1.BillingAccountConditionInvoiceWriterReady, Status: metav1.ConditionTrue,
		}}},
	}
	install := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Namespace: "milo-system", Name: "install-v1"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime, DisplayName: "Cross connect install", Amount: "300", SKU: "XC-INSTALL",
		},
	}
	if err := authorizationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// No one here is billing's controller.
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(account, install).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*authorizationv1.SubjectAccessReview); ok {
				return nil
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	now := time.Date(2027, time.January, 20, 15, 0, 0, 0, time.UTC)
	w := &invoiceDraftWebhook{Client: cl, reader: cl, sends: true, now: func() time.Time { return now }}
	request := func(op admissionv1.Operation, user string, old *billingv1alpha1.InvoiceDraft) context.Context {
		req := admissionv1.AdmissionRequest{Operation: op, UserInfo: authenticationv1.UserInfo{Username: user}}
		if old != nil {
			raw, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			req.OldObject = runtime.RawExtension{Raw: raw}
		}
		return admission.NewContextWithRequest(context.Background(), admission.Request{AdmissionRequest: req})
	}

	draft := &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Namespace: "organization-acme", GenerateName: "acme-"},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Send:              billingv1alpha1.InvoiceDraftSendManual,
			Lines:             []billingv1alpha1.InvoiceLine{{Source: billingv1alpha1.InvoiceLineSourceStaff, ServicePricing: "install-v1", Quantity: "2"}},
		},
	}
	create := request(admissionv1.Create, "sam@example.com", nil)
	if err := w.Default(create, draft); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ValidateCreate(create, draft); err != nil {
		t.Fatalf("a separate invoice from the price list: %v", err)
	}
	if got := draft.Spec.Date.UTC(); !got.Equal(time.Date(2027, time.January, 20, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("date = %s, want today", got)
	}
	if len(draft.OwnerReferences) != 1 || draft.OwnerReferences[0].UID != "acme-uid" {
		t.Errorf("owners = %+v, want the billing account", draft.OwnerReferences)
	}
	if l := draft.Spec.Lines[0]; l.Description != "Cross connect install" || l.Amount != "600.00" || l.SKU != "XC-INSTALL" || l.AddedBy != "sam@example.com" {
		t.Errorf("line = %+v", l)
	}

	// A price that changes later doesn't change a line already there, and
	// someone else adding a line doesn't take over the first.
	install.Spec.Amount = "999"
	if err := cl.Update(context.Background(), install); err != nil {
		t.Fatal(err)
	}
	changed := draft.DeepCopy()
	changed.Spec.Lines = append(changed.Spec.Lines, billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Quantity: "1", UnitAmount: "150",
	})
	update := request(admissionv1.Update, "alex@example.com", draft)
	if err := w.Default(update, changed); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ValidateUpdate(update, draft, changed); err != nil {
		t.Fatalf("adding a line: %v", err)
	}
	first, second := changed.Spec.Lines[0], changed.Spec.Lines[1]
	if first.Amount != "600.00" || first.AddedBy != "sam@example.com" || second.Amount != "150.00" || second.AddedBy != "alex@example.com" {
		t.Errorf("lines = %+v\n%+v", first, second)
	}

	// Both changes are noted for the timeline, and nobody but billing's
	// controller can take them off or make one up.
	waiting := changed.Annotations[validation.StaffLineChangesAnnotation]
	if got, err := validation.StaffLineChanges(changed); err != nil || len(got) != 2 || got[0].By != "sam@example.com" || got[1].By != "alex@example.com" || got[1].Description != "Remote hands" {
		t.Errorf("changes = %+v (%v)", got, err)
	}
	for _, value := range []string{"", `[{"reason":"InvoiceLineRemoved","by":"sam@example.com","description":"Made up"}]`} {
		tampered := changed.DeepCopy()
		tampered.Annotations[validation.StaffLineChangesAnnotation] = value
		if err := w.Default(request(admissionv1.Update, "alex@example.com", changed), tampered); err != nil {
			t.Fatal(err)
		}
		if got := tampered.Annotations[validation.StaffLineChangesAnnotation]; got != waiting {
			t.Errorf("changes = %s, want them as they were: %s", got, waiting)
		}
	}
	removed := changed.DeepCopy()
	removed.Spec.Lines = removed.Spec.Lines[1:]
	if err := w.Default(request(admissionv1.Update, "alex@example.com", changed), removed); err != nil {
		t.Fatal(err)
	}
	if got, err := validation.StaffLineChanges(removed); err != nil || len(got) != 3 || got[2].Reason != billingv1alpha1.EventReasonInvoiceLineRemoved || got[2].Description != "Cross connect install" {
		t.Errorf("changes after a removal = %+v (%v)", got, err)
	}

	// Refused for why, not for the amount it's left without.
	bad := draft.DeepCopy()
	bad.Spec.Lines[0].Quantity = ""
	if err := w.Default(update, bad); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "a quantity is required") {
		t.Errorf("a line with no quantity: err = %v", err)
	}

	w.sends = false
	if _, err := w.ValidateCreate(create, draft); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "never go out") {
		t.Errorf("where billing doesn't send invoices: err = %v", err)
	}
}
