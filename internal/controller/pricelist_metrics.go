// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"github.com/prometheus/client_golang/prometheus"
	apimeta "k8s.io/apimachinery/pkg/api/meta"

	"go.miloapis.com/instrumentation/labels"
	"go.miloapis.com/instrumentation/metrics"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// The PriceList metrics tell staff, through the alerts in
// config/components/prometheus-controller-manager/alerts.yaml, when the
// pricing page needs them. go.miloapis.com/instrumentation/metrics registers
// them on controller-runtime's registry, which the manager serves at
// /metrics, so they need no wiring in the operator.
//
// Only the replica holding the leader lease reconciles, so only it sets
// them; the other replica exports no PriceList series.
const (
	MetricPriceListReady             = "billing_pricelist_ready"
	MetricPriceListComplete          = "billing_pricelist_complete"
	MetricPriceListUnlistedPrices    = "billing_pricelist_unlisted_prices"
	MetricPriceListItemsWithoutPrice = "billing_pricelist_items_without_price"
)

var (
	priceListReady = metrics.NewGaugeVec(prometheus.GaugeOpts{
		Name: MetricPriceListReady,
		Help: "1 while the PriceList shows prices from the default Offer, 0 while the default Offer can't be read and it keeps its last prices.",
	}, []string{labels.ResourceName})

	priceListComplete = metrics.NewGaugeVec(prometheus.GaugeOpts{
		Name: MetricPriceListComplete,
		Help: "1 while every price in the default Offer is shown or hidden and every item has its price, 0 while staff need to update the PriceList.",
	}, []string{labels.ResourceName})

	priceListUnlistedPrices = metrics.NewGaugeVec(prometheus.GaugeOpts{
		Name: MetricPriceListUnlistedPrices,
		Help: "Prices in the default Offer that the PriceList neither shows nor hides: billed, but off the pricing page.",
	}, []string{labels.ResourceName})

	priceListItemsWithoutPrice = metrics.NewGaugeVec(prometheus.GaugeOpts{
		Name: MetricPriceListItemsWithoutPrice,
		Help: "Priced items left off the pricing page because the default Offer has no price for them.",
	}, []string{labels.ResourceName})
)

// recordPriceListMetrics publishes pl's status. A condition that isn't set
// yet reads as 0, so a PriceList that has never resolved alerts too.
func recordPriceListMetrics(pl *billingv1alpha1.PriceList) {
	name := pl.Name
	priceListReady.WithLabelValues(name).Set(conditionValue(pl, ConditionTypeReady))
	priceListComplete.WithLabelValues(name).Set(conditionValue(pl, ConditionTypeComplete))
	priceListUnlistedPrices.WithLabelValues(name).Set(float64(len(pl.Status.UnlistedPrices)))
	priceListItemsWithoutPrice.WithLabelValues(name).Set(float64(len(pl.Status.ItemsWithoutPrice)))
}

// forgetPriceListMetrics drops a deleted PriceList's series, so it doesn't
// alert after it's gone.
func forgetPriceListMetrics(name string) {
	priceListReady.DeleteLabelValues(name)
	priceListComplete.DeleteLabelValues(name)
	priceListUnlistedPrices.DeleteLabelValues(name)
	priceListItemsWithoutPrice.DeleteLabelValues(name)
}

func conditionValue(pl *billingv1alpha1.PriceList, conditionType string) float64 {
	if apimeta.IsStatusConditionTrue(pl.Status.Conditions, conditionType) {
		return 1
	}
	return 0
}
