// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

const (
	// ConditionTypeComplete is False on a PriceList while one of the Offer's
	// prices is neither shown nor hidden, or an item has no price.
	ConditionTypeComplete = billingv1alpha1.PriceListConditionComplete

	// BillingServiceCanonicalName is billing's Service spec.serviceName.
	// Its Published ServiceConfiguration carries spec.defaultOffer.
	BillingServiceCanonicalName = "billing.miloapis.com"

	// DefaultPriceListResync is how often a PriceList checks the default
	// Offer. Staff set the default in service-catalog, which billing doesn't
	// watch, so the pricing page follows within this long.
	DefaultPriceListResync = time.Minute
)

// serviceListGVK and serviceConfigurationListGVK are service-catalog's Service and
// ServiceConfiguration lists. Billing reads them unstructured because
// service-catalog, which owns the types, imports billing.
var (
	serviceListGVK = schema.GroupVersionKind{
		Group: "services.miloapis.com", Version: "v1alpha1", Kind: "ServiceList",
	}
	serviceConfigurationListGVK = schema.GroupVersionKind{
		Group: "services.miloapis.com", Version: "v1alpha1", Kind: "ServiceConfigurationList",
	}
)

// servicePhasePublished is service-catalog's Published phase.
const servicePhasePublished = "Published"

// PriceListReconciler fills in a PriceList's status from the default Offer.
type PriceListReconciler struct {
	// Resync overrides DefaultPriceListResync.
	Resync time.Duration

	client client.Client
	// reader lists Services and ServiceConfigurations without a cache, so
	// billing needs only list on them, not watch.
	reader client.Reader
	now    func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=pricelists,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=pricelists/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch
// +kubebuilder:rbac:groups=services.miloapis.com,resources=services,verbs=list
// +kubebuilder:rbac:groups=services.miloapis.com,resources=serviceconfigurations,verbs=list

func (r *PriceListReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var pl billingv1alpha1.PriceList
	if err := r.client.Get(ctx, req.NamespacedName, &pl); err != nil {
		if apierrors.IsNotFound(err) {
			forgetPriceListMetrics(req.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	status := pl.Status.DeepCopy()
	resync := ctrl.Result{RequeueAfter: r.resync()}

	offer, reason, message, err := r.offerFor(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if offer == nil {
		// Keep the last prices: the pricing page never goes blank. Complete
		// and ObservedGeneration stay as they were too, because they describe
		// those prices; a spec edit made now is resolved once the default
		// Offer can be read again. Only Ready, at this generation, says the
		// prices may be out of date, and BillingPriceListNotReady alerts on it.
		logger.Info("price list keeps its last prices", "reason", reason, "message", message)
		apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type: ConditionTypeReady, Status: metav1.ConditionFalse, ObservedGeneration: pl.Generation,
			Reason: reason, Message: message,
		})
		return resync, r.updateStatus(ctx, &pl, status)
	}

	resolved := resolvePriceList(pl.Spec, offer)
	offerRef := &billingv1alpha1.OfferReference{Name: offer.Name}
	changed := !equality.Semantic.DeepEqual(status.OfferRef, offerRef) ||
		!equality.Semantic.DeepEqual(status.Sections, resolved.Sections) ||
		!equality.Semantic.DeepEqual(status.HiddenPrices, resolved.HiddenPrices)
	status.OfferRef = offerRef
	status.Sections = resolved.Sections
	status.HiddenPrices = resolved.HiddenPrices
	status.UnlistedPrices = resolved.UnlistedPrices
	status.ItemsWithoutPrice = resolved.ItemsWithoutPrice
	status.ObservedGeneration = pl.Generation
	if changed || status.ResolvedAt == nil {
		now := metav1.NewTime(r.clock())
		status.ResolvedAt = &now
	}

	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: ConditionTypeReady, Status: metav1.ConditionTrue, ObservedGeneration: pl.Generation,
		Reason: "PricesResolved", Message: fmt.Sprintf("Prices are from Offer %s.", offer.Name),
	})
	apimeta.SetStatusCondition(&status.Conditions, completeCondition(resolved, pl.Generation))

	return resync, r.updateStatus(ctx, &pl, status)
}

// offerFor is the default Offer, or nil with a condition reason and message
// saying why there's none to show.
func (r *PriceListReconciler) offerFor(ctx context.Context) (*billingv1alpha1.Offer, string, string, error) {
	name, err := r.defaultOffer(ctx)
	if errors.Is(err, errServiceCatalogNotInstalled) {
		return nil, "ServiceCatalogNotInstalled", fmt.Sprintf(
			"The API server doesn't serve service-catalog's Service and ServiceConfiguration (%s), where the default Offer is set; the price list keeps its last prices.",
			serviceListGVK.Group), nil
	}
	if err != nil {
		return nil, "", "", err
	}
	if name == "" {
		return nil, "DefaultOfferUnset", fmt.Sprintf(
			"No Published ServiceConfiguration for Service %s sets spec.defaultOffer; the price list keeps its last prices.",
			BillingServiceCanonicalName), nil
	}

	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, "OfferNotFound", fmt.Sprintf(
				"Default Offer %s doesn't exist; the price list keeps its last prices.", name), nil
		}
		return nil, "", "", err
	}
	if offer.Spec.LaunchStage != billingv1alpha1.OfferLaunchStageGA || len(offer.Spec.ServicePricings) == 0 {
		return nil, "OfferNotPublished", fmt.Sprintf(
			"Default Offer %s isn't published with its prices yet; the price list keeps its last prices.", name), nil
	}
	return &offer, "", "", nil
}

// defaultOffer is the default Offer's name, found the way service-catalog
// finds it when it puts a new billing account on an Offer: the Service
// whose spec.serviceName is billing.miloapis.com, then the first Published
// ServiceConfiguration for that Service that sets spec.defaultOffer. Empty
// when there's none.
func (r *PriceListReconciler) defaultOffer(ctx context.Context) (string, error) {
	services, err := r.listServiceCatalog(ctx, serviceListGVK)
	if err != nil {
		return "", err
	}
	billingService := ""
	for _, svc := range services.Items {
		if name, _, _ := unstructured.NestedString(svc.Object, "spec", "serviceName"); name == BillingServiceCanonicalName {
			billingService = svc.GetName()
			break
		}
	}
	if billingService == "" {
		return "", nil
	}

	configs, err := r.listServiceCatalog(ctx, serviceConfigurationListGVK)
	if err != nil {
		return "", err
	}
	for _, cfg := range configs.Items {
		serviceRef, _, _ := unstructured.NestedString(cfg.Object, "spec", "serviceRef", "name")
		phase, _, _ := unstructured.NestedString(cfg.Object, "spec", "phase")
		offer, _, _ := unstructured.NestedString(cfg.Object, "spec", "defaultOffer")
		if serviceRef == billingService && phase == servicePhasePublished && offer != "" {
			return offer, nil
		}
	}
	return "", nil
}

// errServiceCatalogNotInstalled is returned when the API server doesn't
// serve service-catalog's kinds, so staff see that cause rather than an
// unset default Offer.
var errServiceCatalogNotInstalled = errors.New("service-catalog is not installed")

// listServiceCatalog lists one of service-catalog's kinds.
func (r *PriceListReconciler) listServiceCatalog(ctx context.Context, gvk schema.GroupVersionKind) (*unstructured.UnstructuredList, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk)
	if err := r.reader.List(ctx, list); err != nil {
		if apimeta.IsNoMatchError(err) {
			return nil, errServiceCatalogNotInstalled
		}
		return nil, fmt.Errorf("listing %s: %w", gvk.Kind, err)
	}
	return list, nil
}

// completeCondition flags to staff what's billed but off the page, and what
// the page would show without a price.
func completeCondition(resolved resolvedPriceList, generation int64) metav1.Condition {
	var problems []string
	if len(resolved.UnlistedPrices) > 0 {
		names := make([]string, 0, len(resolved.UnlistedPrices))
		for _, p := range resolved.UnlistedPrices {
			name := p.ServicePricing
			if p.Metric != "" {
				name = p.Metric
			}
			if len(p.UnshownRates) > 0 {
				rates := make([]string, 0, len(p.UnshownRates))
				for _, r := range p.UnshownRates {
					if r.Match == nil {
						rates = append(rates, "every other value")
					} else {
						rates = append(rates, r.Match.Dimension+": "+r.Match.Value)
					}
				}
				name += " (no item shows its rate for " + strings.Join(rates, ", ") + ")"
			}
			names = append(names, name)
		}
		problems = append(problems, "prices neither shown nor hidden: "+strings.Join(names, ", "))
	}
	if len(resolved.ItemsWithoutPrice) > 0 {
		items := make([]string, 0, len(resolved.ItemsWithoutPrice))
		for _, it := range resolved.ItemsWithoutPrice {
			items = append(items, it.Item+" ("+it.Reason+")")
		}
		problems = append(problems, "items left off the page: "+strings.Join(items, ", "))
	}
	if len(problems) == 0 {
		return metav1.Condition{
			Type: ConditionTypeComplete, Status: metav1.ConditionTrue, ObservedGeneration: generation,
			Reason: "AllPricesPlaced", Message: "Every price is shown or hidden, and every item has its price.",
		}
	}
	reason := "UnlistedPrices"
	if len(resolved.UnlistedPrices) == 0 {
		reason = "ItemsWithoutPrice"
	}
	return metav1.Condition{
		Type: ConditionTypeComplete, Status: metav1.ConditionFalse, ObservedGeneration: generation,
		Reason: reason, Message: strings.Join(problems, "; ") + ".",
	}
}

// updateStatus writes status when it changed, and publishes it as metrics
// once it's stored.
func (r *PriceListReconciler) updateStatus(ctx context.Context, pl *billingv1alpha1.PriceList, status *billingv1alpha1.PriceListStatus) error {
	if !equality.Semantic.DeepEqual(pl.Status, *status) {
		updated := pl.DeepCopy()
		updated.Status = *status
		if err := r.client.Status().Update(ctx, updated); err != nil {
			return err
		}
		pl = updated
	}
	recordPriceListMetrics(pl)
	return nil
}

func (r *PriceListReconciler) resync() time.Duration {
	if r.Resync > 0 {
		return r.Resync
	}
	return DefaultPriceListResync
}

func (r *PriceListReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// priceListsForOffer queues every PriceList when an Offer changes: an Offer
// becoming published, or a display change, can change any of them.
func (r *PriceListReconciler) priceListsForOffer(ctx context.Context, _ client.Object) []reconcile.Request {
	var lists billingv1alpha1.PriceListList
	if err := r.client.List(ctx, &lists); err != nil {
		log.FromContext(ctx).Error(err, "listing PriceLists for an Offer change")
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(lists.Items))
	for _, pl := range lists.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: pl.Name}})
	}
	return reqs
}

// SetupWithManager sets up the controller with the Manager.
func (r *PriceListReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.reader = mgr.GetAPIReader()
	return ctrl.NewControllerManagedBy(mgr).
		Named("billing-pricelist").
		For(&billingv1alpha1.PriceList{}).
		Watches(&billingv1alpha1.Offer{}, handler.EnqueueRequestsFromMapFunc(r.priceListsForOffer)).
		Complete(r)
}
