// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"strings"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// forServices is a separate invoice that bills services, at generation 3,
// with the lines billing has written for them.
func forServices(send billingv1alpha1.InvoiceDraftSend, keys []string, billed ...string) *billingv1alpha1.InvoiceDraft {
	d := separate(send)
	for _, k := range keys {
		d.Spec.Services = append(d.Spec.Services, billingv1alpha1.InvoiceDraftService{Key: k})
	}
	for _, k := range billed {
		l := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
		l.ServiceKey = k
		d.Spec.Lines = append(d.Spec.Lines, l)
	}
	d.Generation, d.Status.ObservedGeneration = 3, 3
	return d
}

func checkErrors(t *testing.T, errs field.ErrorList, want string) {
	t.Helper()
	switch {
	case want == "" && len(errs) > 0:
		t.Errorf("errors = %v, want none", errs)
	case want != "" && !strings.Contains(errs.ToAggregate().Error(), want):
		t.Errorf("errors = %v, want %q", errs, want)
	}
}

func TestValidateInvoiceDraftServicesCreate(t *testing.T) {
	manual, now := billingv1alpha1.InvoiceDraftSendManual, billingv1alpha1.InvoiceDraftSendNow
	for _, tt := range []struct {
		name, want string
		draft      *billingv1alpha1.InvoiceDraft
	}{
		{"for a service", "", forServices(manual, []string{"rack"})},
		{"sent before anyone has seen it", "look at the lines", forServices(now, []string{"rack"})},
		{"with lines staff wrote for it", "only billing writes", forServices(manual, []string{"rack"}, "rack")},
		{"already sent", "sendGeneration", func() *billingv1alpha1.InvoiceDraft {
			d := forServices(manual, []string{"rack"})
			d.Spec.SendGeneration = 1
			return d
		}()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkErrors(t, ValidateInvoiceDraftCreate(tt.draft, InvoiceDraftOptions{}), tt.want)
		})
	}
	upcoming := invoiceDraft("")
	upcoming.Spec.Services = []billingv1alpha1.InvoiceDraftService{{Key: "rack"}}
	checkErrors(t, ValidateInvoiceDraftCreate(upcoming, InvoiceDraftOptions{CanWriteBillingLines: true}), "on a separate invoice")
}

func TestValidateInvoiceDraftServicesUpdate(t *testing.T) {
	manual, now := billingv1alpha1.InvoiceDraftSendManual, billingv1alpha1.InvoiceDraftSendNow
	rack := []string{"rack"}
	send := func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send, d.Spec.SendGeneration = now, 3 }
	billing := InvoiceDraftOptions{CanWriteBillingLines: true}
	for _, tt := range []struct {
		name   string
		old    *billingv1alpha1.InvoiceDraft
		change func(*billingv1alpha1.InvoiceDraft)
		opts   InvoiceDraftOptions
		want   string
	}{
		{"send what they saw", forServices(manual, rack, "rack"), send, InvoiceDraftOptions{}, ""},
		{"send without saying which version", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send = now }, InvoiceDraftOptions{}, "names the metadata.generation"},
		{"send an older version", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send, d.Spec.SendGeneration = now, 2 }, InvoiceDraftOptions{}, "has changed since"},
		{"send before billing has caught up", func() *billingv1alpha1.InvoiceDraft {
			d := forServices(manual, rack, "rack")
			d.Status.ObservedGeneration = 2
			return d
		}(), send, InvoiceDraftOptions{}, "still writing"},
		{"send a service with nothing left", forServices(manual, []string{"install", "rack"}, "rack"), send, InvoiceDraftOptions{}, "nothing left to invoice"},
		{"send and add a service", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) {
			send(d)
			d.Spec.Services = append(d.Spec.Services, billingv1alpha1.InvoiceDraftService{Key: "power"})
		}, InvoiceDraftOptions{}, "look at them first"},
		{"add a service", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) {
			d.Spec.Services = append(d.Spec.Services, billingv1alpha1.InvoiceDraftService{Key: "power"})
		}, InvoiceDraftOptions{}, ""},
		{"take the last service off", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Services = nil }, InvoiceDraftOptions{}, ""},
		{"take it off once it's being sent", forServices(now, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Services = nil }, InvoiceDraftOptions{}, "can't change"},
		{"name a version without sending", forServices(manual, rack, "rack"), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.SendGeneration = 3 }, InvoiceDraftOptions{}, "set once"},
		{"billing puts one back", sent(forServices(now, rack, "rack")), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send, d.Spec.SendGeneration = manual, 0 }, billing, ""},
		{"staff put one back", sent(forServices(now, rack, "rack")), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send, d.Spec.SendGeneration = manual, 0 }, InvoiceDraftOptions{}, "can't change from Now to Manual"},
		{"billing puts back one that's frozen", func() *billingv1alpha1.InvoiceDraft {
			d := sent(forServices(now, rack, "rack"))
			d.Status.Phase = billingv1alpha1.InvoiceDraftPhaseFrozen
			return d
		}(), func(d *billingv1alpha1.InvoiceDraft) { d.Spec.Send, d.Spec.SendGeneration = manual, 0 }, billing, "can't change from Now to Manual"},
		{"name services on the upcoming invoice", invoiceDraft(billingv1alpha1.InvoiceDraftPhaseDraft), func(d *billingv1alpha1.InvoiceDraft) {
			d.Spec.Services = []billingv1alpha1.InvoiceDraftService{{Key: "rack"}}
		}, InvoiceDraftOptions{}, "bills every service already"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changed := tt.old.DeepCopy()
			tt.change(changed)
			checkErrors(t, ValidateInvoiceDraftUpdate(tt.old, changed, tt.opts), tt.want)
		})
	}
}

// sent is a draft staff sent at its generation.
func sent(d *billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	d.Spec.SendGeneration = d.Generation - 1
	return d
}

func TestValidateInvoiceDraftServiceKeys(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	fee := func(key string, charge billingv1alpha1.ChargeType) billingv1alpha1.ServicePricingSnapshot {
		return billingv1alpha1.ServicePricingSnapshot{Name: key + "-v1", Key: key, Spec: billingv1alpha1.ServicePricingSpec{ChargeType: charge}}
	}
	offer := func(name string, fees ...billingv1alpha1.ServicePricingSnapshot) *billingv1alpha1.Offer {
		return &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: billingv1alpha1.OfferSpec{ServicePricings: fees}}
	}
	be := &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Namespace: "organization-acme", Name: "acme"},
		Spec:       billingv1alpha1.BillingEntitlementSpec{BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"}},
		Status:     billingv1alpha1.BillingEntitlementStatus{Offers: []billingv1alpha1.OfferPeriod{{Name: "acme-v1"}, {Name: "acme-v2"}}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(be).WithObjects(be,
		offer("acme-v1", fee("install", billingv1alpha1.ChargeTypeOneTime)),
		offer("acme-v2", fee("rack", billingv1alpha1.ChargeTypeRecurring), fee("cpu", billingv1alpha1.ChargeTypeUsage))).Build()
	check := func(want string, keys ...string) {
		t.Helper()
		d := forServices(billingv1alpha1.InvoiceDraftSendManual, keys)
		d.Namespace = "organization-acme"
		checkErrors(t, ValidateInvoiceDraftServiceKeys(context.Background(), cl, d), want)
	}

	check("doesn't build billing account", "rack")
	apimeta.SetStatusCondition(&be.Status.Conditions, metav1.Condition{
		Type: billingv1alpha1.BillingEntitlementConditionInvoiceRun, Status: metav1.ConditionTrue, Reason: "Switched",
	})
	if err := cl.Status().Update(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	check("", "rack", "install")
	check("spec.services[1].key", "rack", "cpu")
	check("isn't a recurring or one-time fee", "someone-elses")
}
