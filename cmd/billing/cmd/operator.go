// SPDX-License-Identifier: AGPL-3.0-only

package cmd

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	natsgo "github.com/nats-io/nats.go"
	"github.com/spf13/cobra"
	prometheusexporter "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/config"
	"go.miloapis.com/billing/internal/controller"
	"go.miloapis.com/billing/internal/controller/consumer"
	billingwebhooks "go.miloapis.com/billing/internal/webhook/v1alpha1"
	"go.miloapis.com/billing/pkg/features"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
)

var (
	scheme = runtime.NewScheme()
	codecs = serializer.NewCodecFactory(scheme, serializer.EnableStrict)
)

// Controller-runtime requires these permissions at runtime:
// - secrets get;watch for the webhook TLS cert secret (billing-webhook-cert)
// - leases for leader election
// These are framework-level requirements, not tied to any specific reconciler.
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=create;get;update

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(config.AddToScheme(scheme))
	utilruntime.Must(config.RegisterDefaults(scheme))
	utilruntime.Must(billingv1alpha1.AddToScheme(scheme))
	utilruntime.Must(resourcemanagerv1alpha1.AddToScheme(scheme))
	utilruntime.Must(iamv1alpha1.AddToScheme(scheme))
	utilruntime.Must(notificationv1alpha1.AddToScheme(scheme))
}

func newOperatorCommand(info BuildInfo) *cobra.Command {
	var (
		enableLeaderElection    bool
		leaderElectionNamespace string
		probeAddr               string
		serverConfigFile        string
	)

	opts := zap.Options{
		Development: true,
	}

	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Run the billing operator (controller-runtime manager)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

			setupLog := ctrl.Log.WithName("setup")
			if !cmd.Flags().Changed("feature-gates") {
				if envGates := os.Getenv("FEATURE_GATES"); envGates != "" {
					if err := utilfeature.DefaultMutableFeatureGate.Set(envGates); err != nil {
						return fmt.Errorf("setting feature gates from FEATURE_GATES: %w", err)
					}
				}
			}
			setupLog.Info("starting billing operator",
				"version", info.Version,
				"gitCommit", info.GitCommit,
				"gitTreeState", info.GitTreeState,
				"buildDate", info.BuildDate,
				"creditGrantsEnabled", utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants),
			)

			var serverConfig config.BillingOperator
			var configData []byte
			if len(serverConfigFile) > 0 {
				var err error
				configData, err = os.ReadFile(serverConfigFile)
				if err != nil {
					return fmt.Errorf("reading server config from %q: %w", serverConfigFile, err)
				}
			}

			if err := runtime.DecodeInto(codecs.UniversalDecoder(), configData, &serverConfig); err != nil {
				return fmt.Errorf("decoding server config: %w", err)
			}

			setupLog.Info("server config", "config", serverConfig)

			cfg, err := serverConfig.RestConfig()
			if err != nil {
				return fmt.Errorf("loading rest config: %w", err)
			}

			ctx := ctrl.SetupSignalHandler()

			bootstrapClient, err := client.New(cfg, client.Options{Scheme: scheme})
			if err != nil {
				return fmt.Errorf("creating bootstrap client: %w", err)
			}

			// The metrics endpoint's authn/authz filter must validate scrape
			// requests against the LOCAL cluster (where the scraper and this pod
			// live), not the Milo control plane that `cfg` may point at. Resolve
			// the local config via the standard in-cluster / KUBECONFIG resolution.
			metricsAuthConfig, err := ctrl.GetConfig()
			if err != nil {
				return fmt.Errorf("loading local rest config for metrics auth: %w", err)
			}

			metricsServerOptions := serverConfig.MetricsServer.Options(ctx, bootstrapClient, metricsAuthConfig)

			var webhookServer webhook.Server
			if serverConfig.WebhookServer != nil {
				webhookServer = webhook.NewServer(
					serverConfig.WebhookServer.Options(ctx, bootstrapClient),
				)
			} else {
				setupLog.Info("webhookServer not configured; admission webhook server disabled")
			}

			mgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:                        scheme,
				Metrics:                       metricsServerOptions,
				WebhookServer:                 webhookServer,
				HealthProbeBindAddress:        probeAddr,
				LeaderElection:                enableLeaderElection,
				LeaderElectionID:              "billing.miloapis.com",
				LeaderElectionNamespace:       leaderElectionNamespace,
				LeaderElectionConfig:          leaderElectionRestConfig(cfg),
				LeaderElectionReleaseOnCancel: true,
			})
			if err != nil {
				return fmt.Errorf("starting manager: %w", err)
			}

			if err = (&controller.BillingAccountReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating BillingAccount controller: %w", err)
			}
			if err = (&controller.BillingAccountBindingReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating BillingAccountBinding controller: %w", err)
			}
			if serverConfig.DisableProjectAutoBinding {
				setupLog.Info("project auto-binding disabled; projects are bound by clients only")
			} else if err = (&controller.ProjectBillingBinder{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating project billing binder: %w", err)
			}
			switch mode := serverConfig.OrganizationBillingAccounts; mode {
			case "", config.OrganizationBillingAccountsOff:
				setupLog.Info("organization billing account creation off; billing accounts are created by clients only")
			default:
				if err = mode.Validate(); err != nil {
					return err
				}
				dryRun := mode == config.OrganizationBillingAccountsDryRun
				setupLog.Info("creating organizations' billing accounts", "dryRun", dryRun)
				if err = (&controller.OrganizationBillingAccountReconciler{DryRun: dryRun}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating organization billing account controller: %w", err)
				}
			}
			if err = (&controller.MeterDefinitionReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating MeterDefinition controller: %w", err)
			}
			if err = (&controller.MonitoredResourceTypeReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating MonitoredResourceType controller: %w", err)
			}
			if err = (&controller.PaymentMethodReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating PaymentMethod controller: %w", err)
			}
			if err = (&controller.OfferReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating Offer controller: %w", err)
			}
			if err = (&controller.PriceListReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating PriceList controller: %w", err)
			}
			if err = (&controller.BillingEntitlementReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating BillingEntitlement controller: %w", err)
			}
			if err = (&controller.BillingArrangementReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating BillingArrangement controller: %w", err)
			}
			if err = (&controller.BillingArrangementApplicationReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating BillingArrangementApplication controller: %w", err)
			}
			if emails := serverConfig.PaymentTermsApplicationEmails; emails.Disabled {
				setupLog.Info("payment terms application emails disabled")
			} else if err = (&controller.PaymentTermsApplicationEmailReconciler{
				EmailNamespace:         emails.EmailNamespace,
				ReceivedEmailTemplate:  emails.ReceivedTemplate,
				SubmittedEmailTemplate: emails.SubmittedTemplate,
				ApprovedEmailTemplate:  emails.ApprovedTemplate,
				DeclinedEmailTemplate:  emails.DeclinedTemplate,
				SupportEmailAddress:    *emails.SupportEmailAddress,
				PortalURL:              emails.PortalURL,
				StaffPortalURL:         emails.StaffPortalURL,
				MaxEventAge:            emails.MaxEventAge.Duration,
			}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating payment terms application email controller: %w", err)
			}
			if utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants) {
				if err = (&controller.SignupCreditReconciler{}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating SignupCredit controller: %w", err)
				}
				if err = (&controller.CreditGrantReconciler{}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating CreditGrant controller: %w", err)
				}
			} else {
				setupLog.Info("CreditGrants feature gate disabled; skipping the credit controllers")
			}

			switch mode := serverConfig.InvoiceRun; mode {
			case "", config.InvoiceRunOff:
				setupLog.Info("invoice run off; OpenMeter invoices accounts")
			default:
				if err = mode.Validate(); err != nil {
					return err
				}
				if !utilfeature.DefaultFeatureGate.Enabled(features.BillingBuiltInvoices) {
					return fmt.Errorf("invoiceRun %s needs the BillingBuiltInvoices feature gate", mode)
				}
				limits, err := serverConfig.InvoiceChecks.Limits()
				if err != nil {
					return err
				}
				usageScheme := runtime.NewScheme()
				if err = usagev1alpha1.AddToScheme(usageScheme); err != nil {
					return err
				}
				usageClient, err := client.New(mgr.GetConfig(), client.Options{Scheme: usageScheme})
				if err != nil {
					return fmt.Errorf("creating the usage query client: %w", err)
				}
				setupLog.Info("invoice run on: building, freezing and sending accounts' invoice drafts")
				run := &controller.InvoiceRunReconciler{
					Usage:  &controller.UsageQueryPricer{Client: usageClient},
					Limits: limits,
				}
				if err = run.SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating invoice run controller: %w", err)
				}
				if err = (&controller.InvoicePreviewReconciler{Run: run}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating invoice preview controller: %w", err)
				}
				if err = (&controller.InvoiceSendReconciler{}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating invoice send controller: %w", err)
				}
				if emails := serverConfig.PaymentTermsApplicationEmails; serverConfig.InvoiceHeldEmails.Disabled {
					setupLog.Info("held invoice emails disabled")
				} else if err = (&controller.InvoiceHeldEmailReconciler{
					EmailNamespace:      emails.EmailNamespace,
					EmailTemplate:       serverConfig.InvoiceHeldEmails.Template,
					SupportEmailAddress: *emails.SupportEmailAddress,
					StaffPortalURL:      emails.StaffPortalURL,
				}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating held invoice email controller: %w", err)
				}
				if err = (&controller.InvoiceLineActivityReconciler{}).SetupWithManager(mgr); err != nil {
					return fmt.Errorf("creating invoice line activity controller: %w", err)
				}
			}

			if err = controller.AddIndexers(ctx, mgr); err != nil {
				return fmt.Errorf("adding indexers: %w", err)
			}

			if err = controller.AddMeterDefinitionIndexers(ctx, mgr); err != nil {
				return fmt.Errorf("adding MeterDefinition indexers: %w", err)
			}

			// Register the UsageConsumer if NATS is configured (opt-in).
			if serverConfig.Nats.URL != "" {
				setupLog.Info("NATS config present; registering UsageConsumer",
					"url", serverConfig.Nats.URL,
				)

				natsOpts := []natsgo.Option{
					natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) {
						setupLog.Error(err, "NATS disconnected")
					}),
					natsgo.ReconnectHandler(func(nc *natsgo.Conn) {
						setupLog.Info("NATS reconnected", "url", nc.ConnectedUrl())
					}),
					natsgo.ClosedHandler(func(_ *natsgo.Conn) {
						setupLog.Info("NATS connection closed")
					}),
				}

				if serverConfig.Nats.CAFile != "" && serverConfig.Nats.CertFile != "" && serverConfig.Nats.KeyFile != "" {
					natsOpts = append(natsOpts, natsgo.RootCAs(serverConfig.Nats.CAFile))
					natsOpts = append(natsOpts, natsgo.ClientCert(serverConfig.Nats.CertFile, serverConfig.Nats.KeyFile))
				}

				nc, err := natsgo.Connect(serverConfig.Nats.URL, natsOpts...)
				if err != nil {
					return fmt.Errorf("connecting to NATS at %s: %w", serverConfig.Nats.URL, err)
				}

				meterCache, err := consumer.NewMeterDefinitionCache(ctx, mgr.GetCache())
				if err != nil {
					return fmt.Errorf("creating MeterDefinition cache: %w", err)
				}

				bindingCache, err := consumer.NewBillingAccountBindingCache(ctx, mgr.GetCache())
				if err != nil {
					return fmt.Errorf("creating BillingAccountBinding cache: %w", err)
				}

				accountCache, err := consumer.NewBillingAccountCache(ctx, mgr.GetCache())
				if err != nil {
					return fmt.Errorf("creating BillingAccount cache: %w", err)
				}

				promExporter, err := prometheusexporter.New(
					prometheusexporter.WithRegisterer(ctrlmetrics.Registry),
				)
				if err != nil {
					nc.Close()
					return fmt.Errorf("creating Prometheus exporter: %w", err)
				}
				mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(promExporter))

				if err := mgr.Add(meterProviderCloser{mp: mp}); err != nil {
					nc.Close()
					return fmt.Errorf("adding MeterProvider closer to manager: %w", err)
				}

				usageConsumer := &consumer.UsageConsumer{
					Cache:                                 mgr.GetCache(),
					NC:                                    nc,
					MeterCache:                            meterCache,
					BindingCache:                          bindingCache,
					AccountCache:                          accountCache,
					MeterProvider:                         mp,
					Logger:                                ctrl.Log.WithName("usage-consumer"),
					DisableQuarantineOnAttributionFailure: serverConfig.DisableQuarantineOnAttributionFailure,
				}
				if err := mgr.Add(usageConsumer); err != nil {
					nc.Close()
					return fmt.Errorf("adding UsageConsumer to manager: %w", err)
				}

				// Close the NATS connection when the manager stops.
				// mgr.Add wraps the Runnable; we schedule the close via a
				// separate Runnable that blocks until ctx is done.
				if err := mgr.Add(natsCloser{nc: nc}); err != nil {
					return fmt.Errorf("adding NATS closer to manager: %w", err)
				}

				setupLog.Info("UsageConsumer registered")
			} else {
				setupLog.Info("natsConfig not set; UsageConsumer disabled")
			}

			if serverConfig.WebhookServer != nil {
				if err = billingwebhooks.SetupBillingAccountWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingAccount webhook: %w", err)
				}
				if err = billingwebhooks.SetupBillingAccountBindingWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingAccountBinding webhook: %w", err)
				}
				if err = billingwebhooks.SetupMeterDefinitionWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating MeterDefinition webhook: %w", err)
				}
				if err = billingwebhooks.SetupMonitoredResourceTypeWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating MonitoredResourceType webhook: %w", err)
				}
				if err = billingwebhooks.SetupPaymentMethodClassWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating PaymentMethodClass webhook: %w", err)
				}
				if err = billingwebhooks.SetupPaymentMethodWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating PaymentMethod webhook: %w", err)
				}
				if err = billingwebhooks.SetupInvoiceWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating Invoice webhook: %w", err)
				}
				if err = billingwebhooks.SetupServicePricingWebhookWithManager(mgr, serverConfig.SellFromLocationClasses); err != nil {
					return fmt.Errorf("creating ServicePricing webhook: %w", err)
				}
				if err = billingwebhooks.SetupPriceListWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating PriceList webhook: %w", err)
				}
				if err = billingwebhooks.SetupOfferWebhookWithManager(mgr, serverConfig.SellFromLocationClasses); err != nil {
					return fmt.Errorf("creating Offer webhook: %w", err)
				}
				if err = billingwebhooks.SetupBillingArrangementWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingArrangement webhook: %w", err)
				}
				if err = billingwebhooks.SetupBillingArrangementApplicationWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingArrangementApplication webhook: %w", err)
				}
				if err = billingwebhooks.SetupBillingArrangementDeclineWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingArrangementDecline webhook: %w", err)
				}
				if err = billingwebhooks.SetupBillingEntitlementWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating BillingEntitlement webhook: %w", err)
				}
				if err = billingwebhooks.SetupInvoiceRequestWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating InvoiceRequest webhook: %w", err)
				}
				if err = billingwebhooks.SetupCreditGrantWebhookWithManager(mgr); err != nil {
					return fmt.Errorf("creating CreditGrant webhook: %w", err)
				}
				if err = billingwebhooks.SetupInvoiceDraftWebhookWithManager(mgr, serverConfig.InvoiceRun == config.InvoiceRunOn); err != nil {
					return fmt.Errorf("creating InvoiceDraft webhook: %w", err)
				}
			}

			if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
				return fmt.Errorf("setting up health check: %w", err)
			}
			if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
				return fmt.Errorf("setting up ready check: %w", err)
			}

			setupLog.Info("starting manager")
			if err := mgr.Start(ctx); err != nil {
				return fmt.Errorf("running manager: %w", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	cmd.Flags().BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	cmd.Flags().StringVar(&leaderElectionNamespace, "leader-elect-namespace", "", "The namespace to use for leader election.")
	cmd.Flags().StringVar(&serverConfigFile, "server-config", "", "Path to the server config file.")
	utilfeature.DefaultMutableFeatureGate.AddFlag(cmd.Flags())

	// zap.Options.BindFlags accepts *flag.FlagSet (stdlib). Bridge via pflag's
	// AddGoFlagSet so the zap flags are surfaced on the cobra command.
	zapFlags := flag.NewFlagSet("zap", flag.ContinueOnError)
	opts.BindFlags(zapFlags)
	cmd.Flags().AddGoFlagSet(zapFlags)

	return cmd
}

const (
	leaderElectionQPS   = 5
	leaderElectionBurst = 10
)

func leaderElectionRestConfig(base *rest.Config) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.RateLimiter = nil
	cfg.QPS = leaderElectionQPS
	cfg.Burst = leaderElectionBurst
	cfg.Dial = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	return cfg
}

// natsCloser is a manager.Runnable that closes the NATS connection when the
// manager context is cancelled, ensuring a clean shutdown after the consumer
// has stopped.
type natsCloser struct {
	nc *natsgo.Conn
}

func (n natsCloser) Start(ctx context.Context) error {
	<-ctx.Done()
	n.nc.Close()
	return nil
}

// meterProviderCloser is a manager.Runnable that shuts down the OTel MeterProvider
// when the manager context is cancelled, ensuring all metrics are flushed.
type meterProviderCloser struct {
	mp *sdkmetric.MeterProvider
}

func (m meterProviderCloser) Start(ctx context.Context) error {
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.mp.Shutdown(shutdownCtx)
	return nil
}
