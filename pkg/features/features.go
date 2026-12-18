// SPDX-License-Identifier: AGPL-3.0-only

// Package features defines feature gates for the Billing operator and webhooks.
//
// Feature gates follow the Kubernetes pattern for managing feature lifecycle:
//   - Alpha: Disabled by default, may be removed without notice
//   - Beta: Enabled by default, API may change
//   - GA: Enabled by default, stable
//
// Usage:
//
//	import (
//	    utilfeature "k8s.io/apiserver/pkg/util/feature"
//	    "go.miloapis.com/billing/pkg/features"
//	)
//
//	if utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants) {
//	    // feature is enabled
//	}
package features

import (
	"k8s.io/apimachinery/pkg/util/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
)

const (
	// BillingBuiltInvoices lets Offer lines carry their own service dates
	// (key, startsAt, billingStartsAt, endsAt, alignToInvoiceDate and
	// parentKey) and a BillingEntitlement its invoiceDay. Billing's invoice
	// run reads them; OpenMeter subscriptions don't, so it stays off where
	// OpenMeter still invoices.
	//
	// owner: @datum-cloud/platform
	// alpha: v0.19.0
	BillingBuiltInvoices featuregate.Feature = "BillingBuiltInvoices"

	// CreditGrants enables CreditGrant creation, Offer signupCredit
	// configuration, and automated signup credit reconciliation.
	//
	// owner: @datum-cloud/platform
	// alpha: v0.6.0
	CreditGrants featuregate.Feature = "CreditGrants"

	// ContractStop is deprecated and does nothing: the contract it let
	// staff stop was removed. It stays registered so a deployment that
	// still sets it starts, and goes once none does.
	//
	// owner: @datum-cloud/platform
	// alpha: v0.14.0
	ContractStop featuregate.Feature = "ContractStop"
)

func init() {
	runtime.Must(utilfeature.DefaultMutableFeatureGate.Add(defaultFeatureGates))
}

// defaultFeatureGates defines the default state of Billing feature gates.
// Features are listed in alphabetical order.
var defaultFeatureGates = map[featuregate.Feature]featuregate.FeatureSpec{
	BillingBuiltInvoices: {
		Default:    false,
		PreRelease: featuregate.Alpha,
	},
	CreditGrants: {
		Default:    false,
		PreRelease: featuregate.Alpha,
	},
	ContractStop: {
		Default:    false,
		PreRelease: featuregate.Deprecated,
	},
}
