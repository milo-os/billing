// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/pkg/features"
)

// validateInvoiceMemoGate refuses setting or changing an invoice memo while
// the InvoiceMemos feature gate is off: the invoice providers wouldn't
// print it yet. A memo already set can be kept or removed. oldMemo is ""
// on create.
func validateInvoiceMemoGate(fldPath *field.Path, oldMemo, newMemo string) field.ErrorList {
	if utilfeature.DefaultFeatureGate.Enabled(features.InvoiceMemos) || newMemo == "" || newMemo == oldMemo {
		return nil
	}
	return field.ErrorList{field.Forbidden(fldPath,
		"invoice memos aren't available yet: the InvoiceMemos feature gate is disabled, so the invoice wouldn't show it; leave invoiceMemo out")}
}

// contractInvoiceMemo is a BillingEntitlement's contract invoice memo, ""
// without one. be may be nil.
func contractInvoiceMemo(be *billingv1alpha1.BillingEntitlement) string {
	if be == nil || be.Spec.Contract == nil {
		return ""
	}
	return be.Spec.Contract.InvoiceMemo
}
