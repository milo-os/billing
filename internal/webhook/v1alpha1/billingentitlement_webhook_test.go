// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"testing"

	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/pkg/features"
)

func TestValidateInvoiceDayGate(t *testing.T) {
	withDay := func(d int32) *billingv1alpha1.BillingEntitlement {
		return &billingv1alpha1.BillingEntitlement{Spec: billingv1alpha1.BillingEntitlementSpec{InvoiceDay: d}}
	}
	if errs := validateInvoiceDayGate(nil, withDay(15)); len(errs) == 0 {
		t.Error("setting invoiceDay with the gate off: no error")
	}
	if errs := validateInvoiceDayGate(withDay(0), withDay(0)); len(errs) > 0 {
		t.Errorf("no invoiceDay with the gate off: %v", errs)
	}
	if errs := validateInvoiceDayGate(withDay(15), withDay(15)); len(errs) > 0 {
		t.Errorf("invoiceDay unchanged with the gate off: %v", errs)
	}

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.BillingBuiltInvoices, true)
	if errs := validateInvoiceDayGate(withDay(15), withDay(1)); len(errs) > 0 {
		t.Errorf("moving invoiceDay with the gate on: %v", errs)
	}
}
