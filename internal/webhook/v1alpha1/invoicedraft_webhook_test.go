// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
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
	w := &invoiceDraftWebhook{Client: cl}

	day := time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)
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
	staff := billingv1alpha1.InvoiceLine{Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands", Amount: "150.00"}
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
}
