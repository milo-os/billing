// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"go.miloapis.com/billing/pkg/features"
)

func TestValidateInvoiceMemoGate(t *testing.T) {
	path := field.NewPath("spec", "invoiceMemo")
	const memo = "Per order form 2026-118"

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.InvoiceMemos, false)
	for _, tt := range []struct {
		name          string
		old, new      string
		wantForbidden bool
	}{
		{name: "no memo", wantForbidden: false},
		{name: "memo set", new: memo, wantForbidden: true},
		{name: "memo changed", old: memo, new: "Another memo", wantForbidden: true},
		{name: "memo kept", old: memo, new: memo, wantForbidden: false},
		{name: "memo removed", old: memo, wantForbidden: false},
	} {
		t.Run("gate off, "+tt.name, func(t *testing.T) {
			if errs := validateInvoiceMemoGate(path, tt.old, tt.new); (len(errs) > 0) != tt.wantForbidden {
				t.Errorf("validateInvoiceMemoGate(%q, %q) = %v, want forbidden %v", tt.old, tt.new, errs, tt.wantForbidden)
			}
		})
	}

	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.InvoiceMemos, true)
	if errs := validateInvoiceMemoGate(path, "", memo); len(errs) > 0 {
		t.Errorf("gate on: validateInvoiceMemoGate() = %v, want no errors", errs)
	}
}
