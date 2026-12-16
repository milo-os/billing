// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"crypto/tls"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"go.miloapis.com/billing/internal/invoicerun"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:defaulter-gen=true

// BillingOperator is the configuration for the billing operator.
type BillingOperator struct {
	metav1.TypeMeta

	MetricsServer MetricsServerConfig `json:"metricsServer"`

	// WebhookServer configures the admission webhook server. When unset, the
	// manager runs without an admission webhook server and no serving cert
	// is required.
	WebhookServer *WebhookServerConfig `json:"webhookServer,omitempty"`

	// KubeconfigPath is the path to the kubeconfig file pointing at the Milo
	// API server where billing resources (BillingAccount,
	// BillingAccountBinding) are stored. When empty the controller falls back
	// to in-cluster config / $KUBECONFIG via ctrl.GetConfig(), which is
	// useful for local development where the controller and API server share
	// a cluster.
	KubeconfigPath string `json:"kubeconfigPath,omitempty"`

	// Nats configures the NATS JetStream connection used by the
	// UsageConsumer.
	Nats NATSConfig `json:"nats"`

	// DisableProjectAutoBinding stops billing binding new projects to their
	// organization's billing account. With it unset, a project without a
	// billing account is bound to the organization's only ready account, or
	// to the one marked defaultForNewProjects.
	DisableProjectAutoBinding bool `json:"disableProjectAutoBinding,omitempty"`

	// OrganizationBillingAccounts sets whether billing creates each
	// organization's billing account from the organization's contact
	// details, for organizations without one:
	//
	//   - Off (the default, or unset): it creates none; clients do.
	//   - DryRun: it logs each organization it would create an account
	//     for, and creates none.
	//   - On: it creates them.
	OrganizationBillingAccounts OrganizationBillingAccountsMode `json:"organizationBillingAccounts,omitempty"`

	// DisableQuarantineOnAttributionFailure disables publishing quarantined
	// events to NATS when attribution fails (e.g. no billing account/binding exists).
	// TODO: Disable / remove this configuration once all projects have a billing account.
	DisableQuarantineOnAttributionFailure bool `json:"disableQuarantineOnAttributionFailure,omitempty"`

	// EnableChargeDueDates isn't used any more: it was for charges, which
	// have been removed. It's still accepted, so a configuration that sets
	// it keeps loading.
	//
	// Deprecated: remove it from the configuration.
	EnableChargeDueDates bool `json:"enableChargeDueDates,omitempty"`

	// PaymentTermsApplicationEmails configures the emails sent about
	// payment terms applications.
	PaymentTermsApplicationEmails PaymentTermsApplicationEmailsConfig `json:"paymentTermsApplicationEmails"`

	// InvoiceRun sets whether billing builds accounts' invoices:
	//
	//   - Off (the default, or unset): it doesn't. OpenMeter invoices.
	//   - On: it keeps each account's upcoming InvoiceDraft up to date and
	//     freezes it on its date, from the account's switch date: its first
	//     invoice date after this is turned on. Needs the
	//     BillingBuiltInvoices feature gate, and the Invoice Operator role
	//     and platform usage queries for billing's controller.
	InvoiceRun InvoiceRunMode `json:"invoiceRun,omitempty"`

	// SellFromLocationClasses are the LocationClasses of the Milo Locations
	// billing sells from: the only ones a ServicePricing can list. Defaults
	// to datum-managed, Datum's own Locations, and datum-colocation, places
	// it sells from where no workloads run.
	SellFromLocationClasses []string `json:"sellFromLocationClasses,omitempty"`

	// InvoiceChecks sets when an invoice looks wrong enough to be held for
	// staff instead of sent.
	InvoiceChecks InvoiceChecksConfig `json:"invoiceChecks"`

	// InvoiceHeldEmails configures the email support gets when an invoice is
	// held.
	InvoiceHeldEmails InvoiceHeldEmailsConfig `json:"invoiceHeldEmails"`
}

// +k8s:deepcopy-gen=true

// InvoiceHeldEmailsConfig configures the email support gets when billing
// holds an invoice. It's sent the same way as the notice of a payment terms
// application: to paymentTermsApplicationEmails' supportEmailAddress, from
// its emailNamespace, with links to its staffPortalURL.
type InvoiceHeldEmailsConfig struct {
	// Disabled turns the emails off.
	Disabled bool `json:"disabled,omitempty"`

	// Template is the EmailTemplate. Defaults to the template's published
	// name.
	Template string `json:"template,omitempty"`
}

// SetDefaults_InvoiceHeldEmailsConfig sets defaults for
// InvoiceHeldEmailsConfig.
func SetDefaults_InvoiceHeldEmailsConfig(obj *InvoiceHeldEmailsConfig) {
	if obj.Template == "" {
		obj.Template = "emailtemplates.notification.miloapis.com-invoiceheldemailtemplate"
	}
}

// +k8s:deepcopy-gen=true

// InvoiceChecksConfig sets the limits an invoice is held over. Amounts are
// decimal strings in US dollars, after discounts and before tax. Separate
// invoices staff make aren't checked.
type InvoiceChecksConfig struct {
	// Disabled lists checks to turn off: UsageChange, LateUsage and
	// LargeFirstInvoice.
	Disabled []string `json:"disabled,omitempty"`

	// UsageChangePercent holds an invoice when a meter's usage went up or
	// down by more than this from the period before, by the day. Defaults
	// to 30.
	UsageChangePercent int64 `json:"usageChangePercent,omitempty"`

	// UsageChangeAmount is how much the change has to make to the cost for
	// UsageChangePercent to count, so small accounts aren't held for small
	// amounts. Defaults to 100.
	UsageChangeAmount string `json:"usageChangeAmount,omitempty"`

	// LateUsageAmount holds an invoice with more than this of usage for
	// periods already invoiced. Defaults to 100.
	LateUsageAmount string `json:"lateUsageAmount,omitempty"`

	// FirstInvoiceAmount holds an account's first invoice, or its first
	// usage, when it's over this. Defaults to 5000.
	FirstInvoiceAmount string `json:"firstInvoiceAmount,omitempty"`
}

// SetDefaults_InvoiceChecksConfig sets defaults for InvoiceChecksConfig.
func SetDefaults_InvoiceChecksConfig(obj *InvoiceChecksConfig) {
	if obj.UsageChangePercent == 0 {
		obj.UsageChangePercent = 30
	}
	if obj.UsageChangeAmount == "" {
		obj.UsageChangeAmount = "100"
	}
	if obj.LateUsageAmount == "" {
		obj.LateUsageAmount = "100"
	}
	if obj.FirstInvoiceAmount == "" {
		obj.FirstInvoiceAmount = "5000"
	}
}

// Limits reads the limits, with an error for a check that doesn't exist or
// an amount that isn't one.
func (c InvoiceChecksConfig) Limits() (invoicerun.Limits, error) {
	for _, name := range c.Disabled {
		if !slices.Contains(invoicerun.Checks(), name) {
			return invoicerun.Limits{}, fmt.Errorf("invoiceChecks.disabled: %q isn't a check; they are %s", name, strings.Join(invoicerun.Checks(), ", "))
		}
	}
	if c.UsageChangePercent < 0 {
		return invoicerun.Limits{}, fmt.Errorf("invoiceChecks.usageChangePercent can't be negative")
	}
	limits := invoicerun.Limits{Off: c.Disabled, UsageChangePercent: c.UsageChangePercent}
	for _, a := range []struct {
		name, value string
		to          **big.Rat
	}{
		{"usageChangeAmount", c.UsageChangeAmount, &limits.UsageChangeAmount},
		{"lateUsageAmount", c.LateUsageAmount, &limits.LateUsage},
		{"firstInvoiceAmount", c.FirstInvoiceAmount, &limits.FirstInvoice},
	} {
		r, ok := new(big.Rat).SetString(a.value)
		if !ok || r.Sign() < 0 {
			return invoicerun.Limits{}, fmt.Errorf("invoiceChecks.%s must be an amount such as \"100\", not %q", a.name, a.value)
		}
		*a.to = r
	}
	return limits, nil
}

// InvoiceRunMode is whether billing builds invoices. See
// BillingOperator.InvoiceRun.
type InvoiceRunMode string

const (
	InvoiceRunOff InvoiceRunMode = "Off"
	InvoiceRunOn  InvoiceRunMode = "On"
)

// Validate reports an error for a mode other than Off, On or unset.
func (m InvoiceRunMode) Validate() error {
	switch m {
	case "", InvoiceRunOff, InvoiceRunOn:
		return nil
	}
	return fmt.Errorf("invoiceRun must be %s or %s, not %q", InvoiceRunOff, InvoiceRunOn, m)
}

// OrganizationBillingAccountsMode is whether billing creates organizations'
// billing accounts. See BillingOperator.OrganizationBillingAccounts.
type OrganizationBillingAccountsMode string

const (
	OrganizationBillingAccountsOff    OrganizationBillingAccountsMode = "Off"
	OrganizationBillingAccountsDryRun OrganizationBillingAccountsMode = "DryRun"
	OrganizationBillingAccountsOn     OrganizationBillingAccountsMode = "On"
)

// Validate reports an error for a mode other than Off, DryRun, On or unset.
func (m OrganizationBillingAccountsMode) Validate() error {
	switch m {
	case "", OrganizationBillingAccountsOff, OrganizationBillingAccountsDryRun, OrganizationBillingAccountsOn:
		return nil
	}
	return fmt.Errorf("organizationBillingAccounts must be %s, %s or %s, not %q",
		OrganizationBillingAccountsOff, OrganizationBillingAccountsDryRun, OrganizationBillingAccountsOn, m)
}

// +k8s:deepcopy-gen=true

// PaymentTermsApplicationEmailsConfig configures the emails sent about
// payment terms applications: a confirmation to the applicant and a notice
// to support when one is submitted, and the decision to the applicant.
// They're Milo notification Emails using the templates in
// datum-cloud/email-templates.
type PaymentTermsApplicationEmailsConfig struct {
	// Disabled turns the emails off.
	Disabled bool `json:"disabled,omitempty"`

	// EmailNamespace is the Milo namespace Emails are created in, kept as a
	// central audit trail. Defaults to milo-system.
	EmailNamespace string `json:"emailNamespace,omitempty"`

	// The EmailTemplates of each email. Default to the templates'
	// published names.
	ReceivedTemplate  string `json:"receivedTemplate,omitempty"`
	SubmittedTemplate string `json:"submittedTemplate,omitempty"`
	ApprovedTemplate  string `json:"approvedTemplate,omitempty"`
	DeclinedTemplate  string `json:"declinedTemplate,omitempty"`

	// SupportEmailAddress receives a notice of each new application, which
	// Help Scout turns into a conversation. Defaults to support@datum.net;
	// an empty string sends none.
	SupportEmailAddress *string `json:"supportEmailAddress,omitempty"`

	// PortalURL is the cloud portal base URL linked from the applicant's
	// emails. Defaults to https://cloud.datum.net.
	PortalURL string `json:"portalURL,omitempty"`

	// StaffPortalURL is the staff portal base URL linked from the support
	// notice. Defaults to https://staff.datum.net.
	StaffPortalURL string `json:"staffPortalURL,omitempty"`

	// MaxEventAge is how long after an application is submitted or decided
	// its email may still be sent, so a first rollout, or catching up after
	// an outage, doesn't email people about old applications. Defaults to
	// 72h.
	MaxEventAge metav1.Duration `json:"maxEventAge,omitempty"`
}

// SetDefaults_PaymentTermsApplicationEmailsConfig sets defaults for
// PaymentTermsApplicationEmailsConfig.
func SetDefaults_PaymentTermsApplicationEmailsConfig(obj *PaymentTermsApplicationEmailsConfig) {
	if obj.EmailNamespace == "" {
		obj.EmailNamespace = "milo-system"
	}
	if obj.ReceivedTemplate == "" {
		obj.ReceivedTemplate = "emailtemplates.notification.miloapis.com-paymenttermsapplicationreceivedemailtemplate"
	}
	if obj.SubmittedTemplate == "" {
		obj.SubmittedTemplate = "emailtemplates.notification.miloapis.com-paymenttermsapplicationsubmittedemailtemplate"
	}
	if obj.ApprovedTemplate == "" {
		obj.ApprovedTemplate = "emailtemplates.notification.miloapis.com-paymenttermsapplicationapprovedemailtemplate"
	}
	if obj.DeclinedTemplate == "" {
		obj.DeclinedTemplate = "emailtemplates.notification.miloapis.com-paymenttermsapplicationdeclinedemailtemplate"
	}
	if obj.SupportEmailAddress == nil {
		support := "support@datum.net"
		obj.SupportEmailAddress = &support
	}
	if obj.PortalURL == "" {
		obj.PortalURL = "https://cloud.datum.net"
	}
	if obj.StaffPortalURL == "" {
		obj.StaffPortalURL = "https://staff.datum.net"
	}
	if obj.MaxEventAge.Duration == 0 {
		obj.MaxEventAge = metav1.Duration{Duration: 72 * time.Hour}
	}
}

// +k8s:deepcopy-gen=true

// NATSConfig configures the NATS JetStream connection.
type NATSConfig struct {
	// URL is the NATS server URL (e.g. "nats://nats.nats-system.svc:4222").
	//
	// +kubebuilder:validation:Required
	URL string `json:"url"`

	// CAFile is the path to the NATS CA certificate file.
	CAFile string `json:"caFile,omitempty"`

	// CertFile is the path to the NATS client certificate file.
	CertFile string `json:"certFile,omitempty"`

	// KeyFile is the path to the NATS client private key file.
	KeyFile string `json:"keyFile,omitempty"`
}

// RestConfig returns the *rest.Config used to connect to the Milo API server.
// When KubeconfigPath is empty it falls back to the standard
// controller-runtime config resolution (in-cluster / $KUBECONFIG).
func (c *BillingOperator) RestConfig() (*rest.Config, error) {
	if c.KubeconfigPath == "" {
		return ctrl.GetConfig()
	}
	return clientcmd.BuildConfigFromFlags("", c.KubeconfigPath)
}

// +k8s:deepcopy-gen=true

// WebhookServerConfig configures the admission webhook server.
type WebhookServerConfig struct {
	// Host is the address that the server will listen on.
	// Defaults to "" - all addresses.
	Host string `json:"host"`

	// Port is the port number that the server will serve.
	// It will be defaulted to 9443 if unspecified.
	Port int `json:"port"`

	// TLS is the TLS configuration for the webhook server.
	TLS TLSConfig `json:"tls"`

	// ClientCAName is the CA certificate name which server used to verify remote(client)'s certificate.
	ClientCAName string `json:"clientCAName"`
}

func SetDefaults_WebhookServerConfig(obj *WebhookServerConfig) {
	if obj.TLS.CertDir == "" {
		obj.TLS.CertDir = filepath.Join(os.TempDir(), "k8s-webhook-server", "serving-certs")
	}
}

func (c *WebhookServerConfig) Options(ctx context.Context, secretsClient client.Client) webhook.Options {
	opts := webhook.Options{
		Host:     c.Host,
		Port:     c.Port,
		CertDir:  c.TLS.CertDir,
		CertName: c.TLS.CertName,
		KeyName:  c.TLS.KeyName,
	}

	if secretRef := c.TLS.SecretRef; secretRef != nil {
		opts.TLSOpts = c.TLS.Options(ctx, secretsClient)
	}

	return opts
}

// +k8s:deepcopy-gen=true

// MetricsServerConfig configures the metrics server.
type MetricsServerConfig struct {
	// SecureServing enables serving metrics via https.
	SecureServing *bool `json:"secureServing,omitempty"`

	// BindAddress is the bind address for the metrics server.
	BindAddress string `json:"bindAddress"`

	// TLS is the TLS configuration for the metrics server.
	TLS TLSConfig `json:"tls"`
}

func SetDefaults_MetricsServerConfig(obj *MetricsServerConfig) {
	if obj.SecureServing == nil {
		obj.SecureServing = ptr.To(true)
	}

	if obj.BindAddress == "" {
		obj.BindAddress = "0"
	}

	if len(obj.TLS.CertDir) == 0 {
		obj.TLS.CertDir = filepath.Join(os.TempDir(), "k8s-metrics-server", "serving-certs")
	}
}

// Options builds the controller-runtime metrics server options.
//
// authConfig is the rest.Config used by the metrics endpoint's
// authentication/authorization filter to run TokenReview and
// SubjectAccessReview. It must point at the cluster where the metrics
// scraper (e.g. vmagent) lives — i.e. the local/in-cluster apiserver —
// NOT the manager's client config, which targets the Milo control plane.
// The scraper authenticates with a local-cluster ServiceAccount token, so
// sending TokenReview to Milo fails with "jwt token is not active" because
// Milo cannot validate a token it did not issue.
//
// When authConfig is nil the filter falls back to the config the metrics
// server passes in (safe for single-cluster deployments).
func (c *MetricsServerConfig) Options(ctx context.Context, secretsClient client.Client, authConfig *rest.Config) metricsserver.Options {
	secureServing := c.SecureServing != nil && *c.SecureServing

	opts := metricsserver.Options{
		SecureServing: secureServing,
		BindAddress:   c.BindAddress,
		CertDir:       c.TLS.CertDir,
		CertName:      c.TLS.CertName,
		KeyName:       c.TLS.KeyName,
	}

	if secureServing {
		if authConfig != nil {
			opts.FilterProvider = func(_ *rest.Config, _ *http.Client) (metricsserver.Filter, error) {
				httpClient, err := rest.HTTPClientFor(authConfig)
				if err != nil {
					return nil, err
				}
				return filters.WithAuthenticationAndAuthorization(authConfig, httpClient)
			}
		} else {
			opts.FilterProvider = filters.WithAuthenticationAndAuthorization
		}
	}

	if secretRef := c.TLS.SecretRef; secretRef != nil {
		opts.TLSOpts = c.TLS.Options(ctx, secretsClient)
	}

	return opts
}

// +k8s:deepcopy-gen=true

// TLSConfig configures TLS certificate management.
type TLSConfig struct {
	// SecretRef is a reference to a secret that contains the server key and certificate.
	SecretRef *corev1.ObjectReference `json:"secretRef,omitempty"`

	// CertDir is the directory that contains the server key and certificate.
	CertDir string `json:"certDir"`

	// CertName is the server certificate name. Defaults to tls.crt.
	CertName string `json:"certName"`

	// KeyName is the server key name. Defaults to tls.key.
	KeyName string `json:"keyName"`
}

func (c *TLSConfig) Options(ctx context.Context, secretsClient client.Client) []func(*tls.Config) {
	var tlsOpts []func(*tls.Config)

	if secretRef := c.SecretRef; secretRef != nil {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			logger := ctrl.Log.WithName("tls-client")
			c.GetCertificate = func(clientHello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				logger.Info("getting certificate")

				var secret corev1.Secret
				secretObjectKey := types.NamespacedName{
					Name:      secretRef.Name,
					Namespace: secretRef.Namespace,
				}
				if err := secretsClient.Get(ctx, secretObjectKey, &secret); err != nil {
					return nil, fmt.Errorf("failed to get secret: %w", err)
				}

				cert, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
				if err != nil {
					return nil, fmt.Errorf("failed to parse certificate: %w", err)
				}

				return &cert, nil
			}
		})
	}

	return tlsOpts
}

func SetDefaults_TLSConfig(obj *TLSConfig) {
	if len(obj.CertName) == 0 {
		obj.CertName = "tls.crt"
	}

	if len(obj.KeyName) == 0 {
		obj.KeyName = "tls.key"
	}
}

// SetDefaults_BillingOperator sets defaults for BillingOperator.
// The generated SetObjectDefaults_BillingOperator handles calling nested
// defaults (MetricsServerConfig, WebhookServerConfig, TLSConfig), so this
// function only sets top-level defaults.
func SetDefaults_BillingOperator(obj *BillingOperator) {
	// Nested configuration is defaulted by its own SetDefaults_* function,
	// which the generated SetObjectDefaults_BillingOperator calls.
	if len(obj.SellFromLocationClasses) == 0 {
		obj.SellFromLocationClasses = []string{"datum-managed", "datum-colocation"}
	}
}

func init() {
	SchemeBuilder.Register(&BillingOperator{})
}
