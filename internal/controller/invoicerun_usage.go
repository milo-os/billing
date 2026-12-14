// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	"go.miloapis.com/billing/internal/invoicerun"
)

// UsageQueryPricer prices usage with a priced UsageQuery on the platform,
// served by the usage provider.
type UsageQueryPricer struct {
	// Client creates UsageQueries. Its scheme has the usage API.
	Client client.Client
}

// PriceUsage implements UsagePricer.
func (p *UsageQueryPricer) PriceUsage(ctx context.Context, account types.NamespacedName, period invoicerun.Period,
	offers []usagev1alpha1.UsagePricingOffer) ([]usagev1alpha1.PricedUsageLine, time.Time, error) {
	q := &usagev1alpha1.UsageQuery{Spec: usagev1alpha1.UsageQuerySpec{
		StartTime:       metav1.NewTime(period.Start),
		EndTime:         metav1.NewTime(period.End),
		BillingAccounts: []usagev1alpha1.BillingAccountReference{{Namespace: account.Namespace, Name: account.Name}},
		Pricing:         &usagev1alpha1.UsagePricing{Offers: offers},
	}}
	if err := p.Client.Create(ctx, q); err != nil {
		return nil, time.Time{}, fmt.Errorf("pricing usage for %s: %w", period, err)
	}
	if q.Status.PricingError != "" {
		return nil, time.Time{}, fmt.Errorf("pricing usage for %s: %s", period, q.Status.PricingError)
	}
	var through time.Time
	if q.Status.UsageCompleteThrough != nil {
		through = q.Status.UsageCompleteThrough.UTC()
	}
	return q.Status.Lines, through, nil
}
