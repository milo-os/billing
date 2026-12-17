// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestValidateNextOffer(t *testing.T) {
	now := time.Date(2027, time.March, 20, 15, 4, 5, 0, time.UTC)
	day := func(month time.Month, d int) time.Time { return time.Date(2027, month, d, 0, 0, 0, 0, time.UTC) }
	c := entitlementTestClient(t)
	for name, offer := range map[string]billingv1alpha1.OfferSpec{
		"acme-v2": {LaunchStage: billingv1alpha1.OfferLaunchStageGA, ServicePricings: []billingv1alpha1.ServicePricingSnapshot{{Name: "fee"}}},
		"draft":   {LaunchStage: billingv1alpha1.OfferLaunchStageDraft},
	} {
		if err := c.Create(context.Background(), &billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: offer}); err != nil {
			t.Fatal(err)
		}
	}

	// invoiced is an account invoiced for its usage up to 5 March.
	invoiced := func(be *billingv1alpha1.BillingEntitlement) {
		be.Annotations = map[string]string{billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation: "2027-01-05"}
		be.Status.InvoiceSchedule = &billingv1alpha1.InvoiceSchedule{Day: 5, PeriodStart: metav1.NewTime(day(time.March, 5)), NextInvoiceDate: metav1.NewTime(day(time.April, 5))}
		be.Status.Offers = []billingv1alpha1.OfferPeriod{{Name: "bare-metal-acme", From: metav1.NewTime(day(time.January, 1))}}
	}
	for name, tt := range map[string]struct {
		next    billingv1alpha1.NextOffer
		account func(*billingv1alpha1.BillingEntitlement)
		want    string
	}{
		"today":             {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 20))}},
		"next month":        {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.April, 18))}},
		"over a year ahead": {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 22).AddDate(1, 0, 0))}, want: "spec.nextOffer.from"},
		"not midnight":      {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.April, 18).Add(9 * time.Hour))}, want: "spec.nextOffer.from"},
		"no such offer":     {next: billingv1alpha1.NextOffer{Name: "gone", From: metav1.NewTime(day(time.April, 1))}, want: "spec.nextOffer.name"},
		"not published":     {next: billingv1alpha1.NextOffer{Name: "draft", From: metav1.NewTime(day(time.April, 1))}, want: "spec.nextOffer.name"},
		"the one it's on":   {next: billingv1alpha1.NextOffer{Name: "bare-metal-acme", From: metav1.NewTime(day(time.April, 1))}, want: "spec.nextOffer.name"},
		// Usage already invoiced can't be priced again.
		"in the past, not invoiced by billing": {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 19))}, want: "spec.nextOffer.from"},
		"since the last invoice":               {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 5))}, account: invoiced},
		"before the last invoice":              {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 4))}, account: invoiced, want: "spec.nextOffer.from"},
		"before its Offer now": {next: billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(day(time.March, 10))}, want: "spec.nextOffer.from",
			account: func(be *billingv1alpha1.BillingEntitlement) {
				invoiced(be)
				be.Status.Offers = append(be.Status.Offers, billingv1alpha1.OfferPeriod{Name: "x", From: metav1.NewTime(day(time.March, 10).Add(11 * time.Hour))})
			}},
	} {
		t.Run(name, func(t *testing.T) {
			oldBE := contractEntitlement(nil)
			if tt.account != nil {
				tt.account(oldBE)
			}
			be := oldBE.DeepCopy()
			be.Spec.NextOffer = &tt.next
			errs := ValidateBillingEntitlementUpdate(context.Background(), c, oldBE, be, now)
			switch {
			case tt.want == "" && len(errs) > 0:
				t.Errorf("refused: %v", errs)
			case tt.want != "" && (len(errs) != 1 || errs[0].Field != tt.want):
				t.Errorf("errors = %v, want one on %s", errs, tt.want)
			}
		})
	}

	// One that can't be used any more doesn't block other changes.
	stale := contractEntitlement(nil)
	stale.Spec.NextOffer = &billingv1alpha1.NextOffer{Name: "gone", From: metav1.NewTime(day(time.March, 1))}
	if errs := ValidateBillingEntitlementUpdate(context.Background(), c, stale, stale.DeepCopy(), now); len(errs) != 0 {
		t.Errorf("one that was set before and not changed: %v", errs)
	}

	// Before an account's switch date, OpenMeter still bills it.
	waiting := contractEntitlement(nil)
	waiting.Annotations = map[string]string{billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation: "2027-04-01"}
	for from, want := range map[time.Time]int{day(time.March, 25): 1, day(time.April, 1): 0} {
		be := waiting.DeepCopy()
		be.Spec.NextOffer = &billingv1alpha1.NextOffer{Name: "acme-v2", From: metav1.NewTime(from)}
		if errs := ValidateBillingEntitlementUpdate(context.Background(), c, waiting, be, now); len(errs) != want {
			t.Errorf("from %s on an account switching on 1 April: %v, want %d errors", from.Format(time.DateOnly), errs, want)
		}
	}
}

func TestOfferUserNextOffer(t *testing.T) {
	be := contractEntitlement(nil)
	be.Spec.NextOffer = &billingv1alpha1.NextOffer{Name: "acme-v2"}
	if user, _ := offerUser([]billingv1alpha1.BillingEntitlement{*be}, "acme-v2"); user == nil {
		t.Error("an Offer an account moves onto next can be deleted")
	}
}
