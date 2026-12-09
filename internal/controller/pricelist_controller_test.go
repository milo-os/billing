// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// Service-catalog's phases, as its ServiceConfigurations carry them.
const (
	phasePublished = "Published"
	phaseDraft     = "Draft"
)

// billingService is billing's Service, as config/milo/service.yaml has it.
func billingService() *unstructured.Unstructured {
	return service("billing-miloapis-com", BillingServiceCanonicalName)
}

func service(name, canonical string) *unstructured.Unstructured {
	svc := &unstructured.Unstructured{Object: map[string]any{
		// phase and owner are required by service-catalog's real CRD, which
		// the envtest suite installs.
		"spec": map[string]any{
			"serviceName": canonical,
			"phase":       phasePublished,
			"displayName": canonical,
			"owner":       map[string]any{"producerProjectRef": map[string]any{"name": "datum-cloud"}},
		},
	}}
	svc.SetGroupVersionKind(serviceListGVK.GroupVersion().WithKind("Service"))
	svc.SetName(name)
	return svc
}

func serviceConfiguration(name, serviceRef, phase, defaultOffer string) *unstructured.Unstructured {
	spec := map[string]any{
		"serviceRef": map[string]any{"name": serviceRef},
		"phase":      phase,
	}
	if defaultOffer != "" {
		spec["defaultOffer"] = defaultOffer
	}
	cfg := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	cfg.SetGroupVersionKind(serviceConfigurationListGVK.GroupVersion().WithKind("ServiceConfiguration"))
	cfg.SetName(name)
	return cfg
}

// billingServiceConfiguration is billing's Published ServiceConfiguration,
// as config/milo/service-configuration.yaml has it, with the staff portal's
// defaultOffer.
func billingServiceConfiguration(defaultOffer string) *unstructured.Unstructured {
	return serviceConfiguration("billing-miloapis-com", "billing-miloapis-com", phasePublished, defaultOffer)
}

func publicPriceList() *billingv1alpha1.PriceList {
	return &billingv1alpha1.PriceList{
		ObjectMeta: metav1.ObjectMeta{Name: billingv1alpha1.PublicPriceListName, Generation: 2},
		Spec: billingv1alpha1.PriceListSpec{
			Sections: []billingv1alpha1.PriceListSection{
				{Name: "vpc", Title: "Galactic VPC", Items: []billingv1alpha1.PriceListItem{pricedItem("egress", byMetric("egress"))}},
				{Name: "hosted", Title: "Hosted Resources", Items: []billingv1alpha1.PriceListItem{
					pricedItem("alb-requests", byMetric("alb-requests")), pricedItem("vcpu", byMetric("vcpu")),
					pricedItem("memory", byMetric("memory")), pricedItem("public-ipv4", byMetric("public-ipv4")),
				}},
			},
			HiddenPrices: []billingv1alpha1.PriceListPriceSelector{byMetric("assistant-tokens"), byServicePricing("support")},
		},
	}
}

func namedOffer(name string) *billingv1alpha1.Offer {
	o := publicOffer()
	o.Name = name
	o.Spec.ChargeTypes = []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeUsage, billingv1alpha1.ChargeTypeRecurring}
	return o
}

type priceListFixture struct {
	t  *testing.T
	cl client.Client
	r  *PriceListReconciler
}

func newPriceListFixture(t *testing.T, objs ...client.Object) *priceListFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// Service-catalog's kinds, which billing reads unstructured.
	for _, list := range []schema.GroupVersionKind{serviceListGVK, serviceConfigurationListGVK} {
		item := list
		item.Kind = strings.TrimSuffix(list.Kind, "List")
		scheme.AddKnownTypeWithName(item, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(list, &unstructured.UnstructuredList{})
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&billingv1alpha1.PriceList{}).
		Build()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	return &priceListFixture{t: t, cl: cl, r: &PriceListReconciler{client: cl, reader: cl, now: func() time.Time { return now }}}
}

func (f *priceListFixture) reconcile() *billingv1alpha1.PriceList {
	f.t.Helper()
	res, err := f.r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: billingv1alpha1.PublicPriceListName},
	})
	if err != nil {
		f.t.Fatalf("reconcile: %v", err)
	}
	if res.RequeueAfter != DefaultPriceListResync {
		f.t.Errorf("requeue after %v, want %v", res.RequeueAfter, DefaultPriceListResync)
	}
	var pl billingv1alpha1.PriceList
	if err := f.cl.Get(context.Background(), types.NamespacedName{Name: billingv1alpha1.PublicPriceListName}, &pl); err != nil {
		f.t.Fatal(err)
	}
	return &pl
}

func TestPriceListReconcileFromDefaultOffer(t *testing.T) {
	f := newPriceListFixture(t, publicPriceList(), namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))
	pl := f.reconcile()

	if pl.Status.OfferRef == nil || pl.Status.OfferRef.Name != "payg-v6" {
		t.Fatalf("offerRef = %+v", pl.Status.OfferRef)
	}
	if pl.Status.ObservedGeneration != 2 || pl.Status.ResolvedAt == nil {
		t.Errorf("observedGeneration %d, resolvedAt %v", pl.Status.ObservedGeneration, pl.Status.ResolvedAt)
	}
	if len(pl.Status.Sections) != 2 || len(pl.Status.Sections[1].Items) != 4 {
		t.Errorf("sections = %+v", pl.Status.Sections)
	}
	if len(pl.Status.HiddenPrices) != 2 {
		t.Errorf("hidden = %+v", pl.Status.HiddenPrices)
	}
	if !apimeta.IsStatusConditionTrue(pl.Status.Conditions, ConditionTypeReady) {
		t.Errorf("not Ready: %+v", pl.Status.Conditions)
	}
	if !apimeta.IsStatusConditionTrue(pl.Status.Conditions, ConditionTypeComplete) {
		t.Errorf("not Complete: %+v", pl.Status.Conditions)
	}

	// A second pass with nothing changed leaves the status alone.
	before := pl.ResourceVersion
	if again := f.reconcile(); again.ResourceVersion != before {
		t.Errorf("status rewritten with nothing changed")
	}
}

func TestPriceListFlagsUnlistedPrices(t *testing.T) {
	pl := publicPriceList()
	pl.Spec.HiddenPrices = []billingv1alpha1.PriceListPriceSelector{byMetric("assistant-tokens")}
	f := newPriceListFixture(t, pl, namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))

	got := f.reconcile()
	c := apimeta.FindStatusCondition(got.Status.Conditions, ConditionTypeComplete)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "UnlistedPrices" {
		t.Fatalf("complete = %+v", c)
	}
	if len(got.Status.UnlistedPrices) != 1 || got.Status.UnlistedPrices[0].ServicePricing != "support" {
		t.Errorf("unlisted = %v", got.Status.UnlistedPrices)
	}
	// Flagging doesn't stop the list being served.
	if !apimeta.IsStatusConditionTrue(got.Status.Conditions, ConditionTypeReady) {
		t.Errorf("not Ready: %+v", got.Status.Conditions)
	}
}

func TestPriceListKeepsLastPrices(t *testing.T) {
	tests := []struct {
		name       string
		objs       []client.Object
		wantReason string
	}{
		{"default offer unset", []client.Object{billingService(), billingServiceConfiguration("")}, "DefaultOfferUnset"},
		{"no service configuration", []client.Object{billingService()}, "DefaultOfferUnset"},
		{"no billing service", []client.Object{billingServiceConfiguration("payg-v7")}, "DefaultOfferUnset"},
		{"service configuration in draft", []client.Object{
			billingService(),
			serviceConfiguration("billing-miloapis-com", "billing-miloapis-com", phaseDraft, "payg-v7"),
			namedOffer("payg-v7"),
		}, "DefaultOfferUnset"},
		{"default offer missing", []client.Object{billingService(), billingServiceConfiguration("payg-v7")}, "OfferNotFound"},
		{"default offer still a draft", []client.Object{
			billingService(),
			billingServiceConfiguration("payg-v7"),
			&billingv1alpha1.Offer{ObjectMeta: metav1.ObjectMeta{Name: "payg-v7"}, Spec: billingv1alpha1.OfferSpec{
				LaunchStage: billingv1alpha1.OfferLaunchStageDraft,
				ChargeTypes: []billingv1alpha1.ChargeType{billingv1alpha1.ChargeTypeUsage},
			}},
		}, "OfferNotPublished"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Resolve once against payg-v6, then take the default away.
			first := newPriceListFixture(t, publicPriceList(), namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))
			resolved := first.reconcile()

			pl := resolved.DeepCopy()
			pl.ResourceVersion = ""
			f := newPriceListFixture(t, append(tt.objs, pl)...)
			got := f.reconcile()

			c := apimeta.FindStatusCondition(got.Status.Conditions, ConditionTypeReady)
			if c == nil || c.Status != metav1.ConditionFalse || c.Reason != tt.wantReason {
				t.Fatalf("ready = %+v, want False/%s", c, tt.wantReason)
			}
			if got.Status.OfferRef == nil || got.Status.OfferRef.Name != "payg-v6" || len(got.Status.Sections) != 2 {
				t.Errorf("last prices not kept: offer %+v, %d sections", got.Status.OfferRef, len(got.Status.Sections))
			}
		})
	}
}

// The default Offer is found the way service-catalog finds it when it puts a
// new billing account on an Offer, so the price list and new accounts always
// use the same one.
func TestPriceListFindsDefaultOfferLikeServiceCatalog(t *testing.T) {
	tests := []struct {
		name      string
		objs      []client.Object
		wantOffer string
	}{
		{
			name: "billing's ServiceConfiguration under another name",
			objs: []client.Object{
				billingService(),
				serviceConfiguration("billing", "billing-miloapis-com", phasePublished, "payg-v6"),
			},
			wantOffer: "payg-v6",
		},
		{
			name: "billing's Service under another name",
			objs: []client.Object{
				service("billing", BillingServiceCanonicalName),
				serviceConfiguration("billing", "billing", phasePublished, "payg-v6"),
			},
			wantOffer: "payg-v6",
		},
		{
			name: "another service's defaultOffer is ignored",
			objs: []client.Object{
				billingService(),
				service("compute", "compute.datumapis.com"),
				serviceConfiguration("compute", "compute", phasePublished, "payg-v7"),
				billingServiceConfiguration("payg-v6"),
			},
			wantOffer: "payg-v6",
		},
		{
			name: "a draft ServiceConfiguration beside the published one is ignored",
			objs: []client.Object{
				billingService(),
				serviceConfiguration("billing-draft", "billing-miloapis-com", phaseDraft, "payg-v7"),
				billingServiceConfiguration("payg-v6"),
			},
			wantOffer: "payg-v6",
		},
		{
			name: "a published ServiceConfiguration without defaultOffer is skipped",
			objs: []client.Object{
				billingService(),
				serviceConfiguration("billing-a", "billing-miloapis-com", phasePublished, ""),
				serviceConfiguration("billing-b", "billing-miloapis-com", phasePublished, "payg-v6"),
			},
			wantOffer: "payg-v6",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := append([]client.Object{publicPriceList(), namedOffer("payg-v6"), namedOffer("payg-v7")}, tt.objs...)
			got := newPriceListFixture(t, objs...).reconcile()

			if !apimeta.IsStatusConditionTrue(got.Status.Conditions, ConditionTypeReady) {
				t.Fatalf("not Ready: %+v", got.Status.Conditions)
			}
			if got.Status.OfferRef == nil || got.Status.OfferRef.Name != tt.wantOffer {
				t.Errorf("offer = %+v, want %s", got.Status.OfferRef, tt.wantOffer)
			}
		})
	}
}

func TestPriceListsForOffer(t *testing.T) {
	tests := []struct {
		name string
		objs []client.Object
		want []string
	}{
		{"no price lists", nil, nil},
		{"one price list", []client.Object{publicPriceList()}, []string{"public"}},
		{"every price list", []client.Object{
			publicPriceList(),
			&billingv1alpha1.PriceList{ObjectMeta: metav1.ObjectMeta{Name: "partner"}},
		}, []string{"partner", "public"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPriceListFixture(t, tt.objs...)
			// Whichever Offer changed, and even one that is gone, queues them all.
			reqs := f.r.priceListsForOffer(context.Background(), namedOffer("payg-v6"))
			var got []string
			for _, r := range reqs {
				if r.Namespace != "" {
					t.Errorf("request %v is namespaced; a PriceList is cluster-scoped", r)
				}
				got = append(got, r.Name)
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("requests = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPriceListsForOfferListError(t *testing.T) {
	f := newPriceListFixture(t, publicPriceList())
	f.r.client = fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("boom")
		},
	}).Build()
	if reqs := f.r.priceListsForOffer(context.Background(), namedOffer("payg-v6")); len(reqs) != 0 {
		t.Errorf("requests = %v, want none when listing fails", reqs)
	}
}

// The metrics carry what the alerts need: whether the list is Ready and
// Complete, and how much staff have to fix.
func TestPriceListMetrics(t *testing.T) {
	pl := publicPriceList()
	pl.Spec.HiddenPrices = []billingv1alpha1.PriceListPriceSelector{byMetric("assistant-tokens")}
	pl.Spec.Sections[0].Items = append(pl.Spec.Sections[0].Items, pricedItem("tunnels", byMetric("tunnels")))
	f := newPriceListFixture(t, pl, namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))
	t.Cleanup(func() { forgetPriceListMetrics(billingv1alpha1.PublicPriceListName) })

	f.reconcile()

	name := billingv1alpha1.PublicPriceListName
	for _, tt := range []struct {
		metric string
		gauge  *prometheus.GaugeVec
		want   float64
	}{
		{MetricPriceListReady, priceListReady, 1},
		{MetricPriceListComplete, priceListComplete, 0},
		{MetricPriceListUnlistedPrices, priceListUnlistedPrices, 1},       // the support fee
		{MetricPriceListItemsWithoutPrice, priceListItemsWithoutPrice, 1}, // tunnels
	} {
		if got := testutil.ToFloat64(tt.gauge.WithLabelValues(name)); got != tt.want {
			t.Errorf("%s = %v, want %v", tt.metric, got, tt.want)
		}
	}

	// A deleted PriceList stops reporting, so it can't alert.
	if err := f.cl.Delete(context.Background(), pl); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: name},
	}); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(priceListComplete); n != 0 {
		t.Errorf("%s still has %d series after the PriceList was deleted", MetricPriceListComplete, n)
	}
}

// Without service-catalog there's no default Offer to read: the list keeps
// its last prices and says why, rather than that no default is set.
func TestPriceListWithoutServiceCatalog(t *testing.T) {
	first := newPriceListFixture(t, publicPriceList(), namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))
	pl := first.reconcile().DeepCopy()
	pl.ResourceVersion = ""

	f := newPriceListFixture(t, pl)
	f.r.reader = interceptor.NewClient(f.cl.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			gvk := list.GetObjectKind().GroupVersionKind()
			return &apimeta.NoKindMatchError{GroupKind: gvk.GroupKind(), SearchedVersions: []string{gvk.Version}}
		},
	})
	got := f.reconcile()

	c := apimeta.FindStatusCondition(got.Status.Conditions, ConditionTypeReady)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ServiceCatalogNotInstalled" {
		t.Fatalf("ready = %+v, want False/ServiceCatalogNotInstalled", c)
	}
	if got.Status.OfferRef == nil || got.Status.OfferRef.Name != "payg-v6" {
		t.Errorf("last prices not kept: offer %+v", got.Status.OfferRef)
	}
}

// While the default Offer can't be read, ready drops to 0 and complete keeps
// the last resolution's value, so BillingPriceListNotReady fires and
// BillingPriceListIncomplete doesn't for the same cause.
func TestPriceListMetricsWhileOfferUnreadable(t *testing.T) {
	name := billingv1alpha1.PublicPriceListName
	t.Cleanup(func() { forgetPriceListMetrics(name) })

	first := newPriceListFixture(t, publicPriceList(), namedOffer("payg-v6"), billingService(), billingServiceConfiguration("payg-v6"))
	pl := first.reconcile().DeepCopy()
	if !apimeta.IsStatusConditionTrue(pl.Status.Conditions, ConditionTypeComplete) {
		t.Fatalf("first resolution not complete: %+v", pl.Status.Conditions)
	}
	pl.ResourceVersion = ""

	// The default Offer is gone.
	newPriceListFixture(t, pl, billingService(), billingServiceConfiguration("payg-v7")).reconcile()

	if got := testutil.ToFloat64(priceListReady.WithLabelValues(name)); got != 0 {
		t.Errorf("%s = %v, want 0", MetricPriceListReady, got)
	}
	if got := testutil.ToFloat64(priceListComplete.WithLabelValues(name)); got != 1 {
		t.Errorf("%s = %v, want 1 (the last resolution's)", MetricPriceListComplete, got)
	}
}
