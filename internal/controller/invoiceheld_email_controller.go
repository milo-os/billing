// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// InvoiceHeldEmailReconciler tells the support mailbox when billing holds an
// invoice, so it doesn't wait for someone to look in the staff portal. Help
// Scout opens a conversation for it.
//
// Each held invoice is told of once: its Email is named from the draft's
// UID, so one held for another reason later, or brought up to date, doesn't
// send again. Like PaymentTermsApplicationEmailReconciler, it creates Milo
// notification Emails and reads Milo's resources straight from the API
// server.
type InvoiceHeldEmailReconciler struct {
	// client reads billing's resources, from the cache, and creates Emails.
	client client.Client
	// reader reads Milo's Organizations and Emails.
	reader client.Reader

	// EmailNamespace is where Email resources are created, kept as a
	// central audit trail.
	EmailNamespace string
	EmailTemplate  string
	// SupportEmailAddress receives the emails. Empty sends none.
	SupportEmailAddress string
	// StaffPortalURL is the staff portal's base URL, for the invoice's link.
	StaffPortalURL string
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoicedrafts,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizations,verbs=get;list;watch
// +kubebuilder:rbac:groups=notification.miloapis.com,resources=emails,verbs=get;list;watch;create

// Reconcile emails support about a held invoice, once.
func (r *InvoiceHeldEmailReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var draft billingv1alpha1.InvoiceDraft
	if err := r.client.Get(ctx, req.NamespacedName, &draft); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !waitsForStaff(&draft) || !draft.DeletionTimestamp.IsZero() || r.SupportEmailAddress == "" {
		return ctrl.Result{}, nil
	}

	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: draft.Namespace, Name: draft.Spec.BillingAccountRef.Name}, &account); err != nil {
		// Its drafts are going with it.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	orgName := strings.TrimPrefix(draft.Namespace, organizationNamespacePrefix)
	orgDisplayName := orgName
	var org resourcemanagerv1alpha1.Organization
	switch err := r.reader.Get(ctx, types.NamespacedName{Name: orgName}, &org); {
	case err == nil:
		if name := org.Annotations[displayNameAnnotation]; name != "" {
			orgDisplayName = name
		}
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, fmt.Errorf("getting organization %q: %w", orgName, err)
	}

	// Email variables can't be empty, so blank values are sent as a dash.
	variable := func(name, value string) notificationv1alpha1.EmailVariable {
		return notificationv1alpha1.EmailVariable{Name: name, Value: orDash(value)}
	}
	email := &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{Name: "invoice-held-" + string(draft.UID), Namespace: r.EmailNamespace},
		Spec: notificationv1alpha1.EmailSpec{
			Priority:    notificationv1alpha1.EmailPriorityNormal,
			TemplateRef: notificationv1alpha1.TemplateReference{Name: r.EmailTemplate},
			Recipient:   notificationv1alpha1.EmailRecipient{EmailAddress: r.SupportEmailAddress},
			Variables: []notificationv1alpha1.EmailVariable{
				variable("AccountName", billingAccountDisplayName(&account)),
				variable("OrganizationName", orgDisplayName),
				variable("InvoiceDate", draft.Spec.Date.UTC().Format("January 2, 2006")),
				variable("Amount", usagereport.FormatMoney(draft.Status.Total, "USD")),
				variable("Reasons", holdReasons(draft.Status.Holds)),
				variable("ReviewUrl", fmt.Sprintf("%s/customers/billing-accounts/%s/%s/invoices",
					strings.TrimRight(r.StaffPortalURL, "/"), url.PathEscape(orgName), url.PathEscape(account.Name))),
			},
		},
	}
	created, err := createEmailOnce(ctx, r.client, r.reader, email)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("emailing support about held invoice %s: %w", draft.Name, err)
	}
	if created {
		log.FromContext(ctx).Info("emailed support about a held invoice", "invoiceDraft", draft.Name, "email", email.Name)
	}
	return ctrl.Result{}, nil
}

// waitsForStaff reports whether an invoice is held for a reason staff have
// to look at, and haven't released.
func waitsForStaff(d *billingv1alpha1.InvoiceDraft) bool {
	return d.Status.Phase == billingv1alpha1.InvoiceDraftPhaseHeld && !d.Spec.Release && len(d.Status.Holds) > 0
}

// holdReasons is why an invoice is held, a sentence to a line.
func holdReasons(holds []billingv1alpha1.InvoiceDraftHold) string {
	out := make([]string, 0, len(holds))
	for _, h := range holds {
		m := strings.TrimSpace(h.Message)
		if m == "" {
			continue
		}
		first, size := utf8.DecodeRuneInString(m)
		m = string(unicode.ToUpper(first)) + m[size:]
		if !strings.HasSuffix(m, ".") {
			m += "."
		}
		out = append(out, m)
	}
	return strings.Join(out, "\n")
}

// billingAccountDisplayName is what staff know an account as.
func billingAccountDisplayName(a *billingv1alpha1.BillingAccount) string {
	if name := a.Annotations[displayNameAnnotation]; name != "" {
		return name
	}
	if c := a.Spec.ContactInfo; c != nil && c.BusinessName != "" {
		return c.BusinessName
	}
	return a.Name
}

// SetupWithManager sets up the controller with the Manager. A control plane
// that doesn't serve Milo's notification Emails skips it.
func (r *InvoiceHeldEmailReconciler) SetupWithManager(mgr ctrl.Manager) error {
	served, err := emailsServed(mgr)
	if err != nil {
		return err
	}
	if !served {
		mgr.GetLogger().Info("Milo's notification Email API isn't served, so support isn't emailed about held invoices")
		return nil
	}
	r.client = mgr.GetClient()
	r.reader = mgr.GetAPIReader()
	return ctrl.NewControllerManagedBy(mgr).
		Named("invoice-held-email").
		For(&billingv1alpha1.InvoiceDraft{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			d, ok := obj.(*billingv1alpha1.InvoiceDraft)
			return ok && waitsForStaff(d)
		}))).
		Complete(r)
}
