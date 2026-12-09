// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"testing"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func metricSel(metric string) billingv1alpha1.PriceListPriceSelector {
	return billingv1alpha1.PriceListPriceSelector{Metric: metric}
}

func priced(name, metric string) billingv1alpha1.PriceListItem {
	return billingv1alpha1.PriceListItem{
		Name: name, Kind: billingv1alpha1.PriceListItemKindPriced, Title: name,
		Price: &billingv1alpha1.PriceListPriceRef{PriceListPriceSelector: metricSel(metric)},
	}
}

func TestValidatePriceList(t *testing.T) {
	tests := []struct {
		name     string
		spec     billingv1alpha1.PriceListSpec
		wantErrs int
	}{
		{
			name: "valid",
			spec: billingv1alpha1.PriceListSpec{
				Sections: []billingv1alpha1.PriceListSection{
					{Name: "vpc", Title: "Galactic VPC", Items: []billingv1alpha1.PriceListItem{priced("egress", "egress-pricing")}},
					{Name: "hosted", Title: "Hosted Resources", Items: []billingv1alpha1.PriceListItem{priced("vcpu", "vcpu-pricing")}},
				},
				HiddenPrices: []billingv1alpha1.PriceListPriceSelector{metricSel("tokens-pricing")},
			},
		},
		{
			name: "item name repeated in another section",
			spec: billingv1alpha1.PriceListSpec{
				Sections: []billingv1alpha1.PriceListSection{
					{Name: "vpc", Title: "Galactic VPC", Items: []billingv1alpha1.PriceListItem{priced("egress", "a")}},
					{Name: "hosted", Title: "Hosted Resources", Items: []billingv1alpha1.PriceListItem{priced("egress", "b")}},
				},
			},
			wantErrs: 1,
		},
		{
			name: "shown price is also hidden",
			spec: billingv1alpha1.PriceListSpec{
				Sections: []billingv1alpha1.PriceListSection{
					{Name: "vpc", Title: "Galactic VPC", Items: []billingv1alpha1.PriceListItem{priced("egress", "egress-pricing")}},
				},
				HiddenPrices: []billingv1alpha1.PriceListPriceSelector{metricSel("egress-pricing")},
			},
			wantErrs: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidatePriceList(&billingv1alpha1.PriceList{Spec: tt.spec})
			if len(errs) != tt.wantErrs {
				t.Fatalf("got %d errors, want %d: %v", len(errs), tt.wantErrs, errs)
			}
		})
	}
}
