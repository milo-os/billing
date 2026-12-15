// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var (
	cfg          *rest.Config
	k8sClient    client.Client
	cachedClient client.Client
	testEnv      *envtest.Environment
	ctx          context.Context
	cancel       context.CancelFunc
)

func TestControllers(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Controller Suite")
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	ctx, cancel = context.WithCancel(context.TODO())

	By("bootstrapping test environment")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "config", "base", "crd", "bases"),
			filepath.Join("testdata", "crd"),
		},
		ErrorIfCRDPathMissing: true,
	}

	var err error
	cfg, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	err = billingv1alpha1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = resourcemanagerv1alpha1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient).NotTo(BeNil())

	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testOrgNamespace}})).To(Succeed())

	// Start a controller manager with controllers registered
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme.Scheme,
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
	})
	Expect(err).NotTo(HaveOccurred())

	// Add field indexers
	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingAccountBinding{},
		BindingBillingAccountRefField,
		func(obj client.Object) []string {
			binding := obj.(*billingv1alpha1.BillingAccountBinding)
			return []string{binding.Spec.BillingAccountRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingAccountBinding{},
		BindingProjectRefField,
		func(obj client.Object) []string {
			binding := obj.(*billingv1alpha1.BillingAccountBinding)
			return []string{binding.Spec.ProjectRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.Invoice{},
		InvoiceBillingAccountRefField,
		func(obj client.Object) []string {
			invoice := obj.(*billingv1alpha1.Invoice)
			return []string{invoice.Spec.BillingAccountRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingArrangement{},
		ArrangementBillingAccountRefField,
		func(obj client.Object) []string {
			arr := obj.(*billingv1alpha1.BillingArrangement)
			return []string{arr.Spec.BillingAccountRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingArrangement{},
		ArrangementApplicationRefField,
		arrangementApplicationRef,
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingArrangementDecline{},
		DeclineApplicationRefField,
		func(obj client.Object) []string {
			decline := obj.(*billingv1alpha1.BillingArrangementDecline)
			return []string{decline.Spec.ApplicationRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.BillingArrangementApplication{},
		ApplicationBillingAccountRefField,
		func(obj client.Object) []string {
			app := obj.(*billingv1alpha1.BillingArrangementApplication)
			return []string{app.Spec.BillingAccountRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	err = mgr.GetFieldIndexer().IndexField(
		ctx,
		&billingv1alpha1.PaymentMethod{},
		PaymentMethodBillingAccountRefField,
		func(obj client.Object) []string {
			pm := obj.(*billingv1alpha1.PaymentMethod)
			return []string{pm.Spec.BillingAccountRef.Name}
		},
	)
	Expect(err).NotTo(HaveOccurred())

	// Register BillingAccount controller. We use a thin test adapter rather
	// than the production reconciler so that test-specific behavior (e.g.,
	// refetching before status update to avoid stale conflicts) can be
	// exercised against envtest.
	err = ctrl.NewControllerManagedBy(mgr).
		Named("billingaccount-test").
		For(&billingv1alpha1.BillingAccount{}).
		Watches(&billingv1alpha1.BillingAccountBinding{},
			reconcileAccountFromBinding(mgr.GetClient()),
		).
		Watches(&billingv1alpha1.PaymentMethod{},
			reconcileAccountFromPaymentMethod(mgr.GetClient()),
		).
		Watches(&billingv1alpha1.Invoice{},
			reconcileAccountFromInvoice(mgr.GetClient()),
		).
		Watches(&billingv1alpha1.BillingArrangement{},
			reconcileAccountFromArrangement(mgr.GetClient()),
			builder.WithPredicates(predicate.GenerationChangedPredicate{}),
		).
		Watches(&billingv1alpha1.BillingArrangementApplication{},
			reconcileAccountFromApplication(mgr.GetClient()),
		).
		Complete(&testBillingAccountReconciler{client: mgr.GetClient()})
	Expect(err).NotTo(HaveOccurred())

	// Register BillingAccountBinding controller
	bindingReconciler := &testBillingAccountBindingReconciler{
		client:        mgr.GetClient(),
		projectReader: mgr.GetAPIReader(),
	}
	err = ctrl.NewControllerManagedBy(mgr).
		Named("billingaccountbinding-test").
		For(&billingv1alpha1.BillingAccountBinding{}).
		Watches(&resourcemanagerv1alpha1.Project{},
			handler.EnqueueRequestsFromMapFunc(bindingReconciler.requestsForProject),
			builder.WithPredicates(projectTerminatingDeletedOrTransferred),
		).
		Complete(bindingReconciler)
	Expect(err).NotTo(HaveOccurred())

	// Register PaymentMethod controller (test adapter)
	err = ctrl.NewControllerManagedBy(mgr).
		Named("paymentmethod-test").
		For(&billingv1alpha1.PaymentMethod{}).
		Complete(&testPaymentMethodReconciler{client: mgr.GetClient()})
	Expect(err).NotTo(HaveOccurred())

	// The production BillingArrangement and BillingArrangementApplication
	// reconcilers have no envtest-only behaviour to adapt, so register
	// them directly.
	err = (&BillingArrangementReconciler{}).SetupWithManager(mgr)
	Expect(err).NotTo(HaveOccurred())

	err = (&BillingArrangementApplicationReconciler{}).SetupWithManager(mgr)
	Expect(err).NotTo(HaveOccurred())

	err = (&SignupCreditReconciler{}).SetupWithManager(mgr)
	Expect(err).NotTo(HaveOccurred())

	// The production PriceList reconciler, with a short resync so a change to
	// the default Offer in service-catalog shows up quickly.
	err = (&PriceListReconciler{Resync: 500 * time.Millisecond}).SetupWithManager(mgr)
	Expect(err).NotTo(HaveOccurred())

	// Get the cached client from the manager (supports field indexers)
	cachedClient = mgr.GetClient()

	go func() {
		defer GinkgoRecover()
		err = mgr.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
	}()

	// Wait for cache to sync
	Eventually(func() bool {
		return mgr.GetCache().WaitForCacheSync(ctx)
	}, 10*time.Second, 100*time.Millisecond).Should(BeTrue())
})

var _ = AfterSuite(func() {
	cancel()
	By("tearing down the test environment")
	err := testEnv.Stop()
	Expect(err).NotTo(HaveOccurred())
})
