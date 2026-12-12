// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
)

const (
	// OrganizationAutoCreateAnnotation set to "false" on an Organization
	// keeps billing from creating its billing account, for organizations
	// nobody should be billed for.
	OrganizationAutoCreateAnnotation = "billing.miloapis.com/auto-create"

	// AutoCreatedAnnotation marks a BillingAccount billing created itself,
	// rather than a client.
	AutoCreatedAnnotation = "billing.miloapis.com/auto-created"

	// displayNameAnnotation is the human-readable name Milo resources carry.
	displayNameAnnotation = "kubernetes.io/display-name"

	// autoCreatedAccountCurrency is the currency of accounts billing
	// creates. Every account is billed in US dollars today.
	autoCreatedAccountCurrency = "USD"
)

// OrganizationBillingAccountReconciler creates each organization's billing
// account from the organization's contact details, so clients don't have
// to. For each Organization it:
//
//   - skips organizations annotated billing.miloapis.com/auto-create=false;
//   - skips organizations whose namespace holds any billing account,
//     whatever its name: whoever created it manages the organization's
//     billing;
//   - waits until the organization's contact details have an email and a
//     name;
//   - creates a billing account named after the organization, with the
//     organization's contact details, as the default for new projects.
//
// Contact details are copied once: billing never updates an account,
// including one it created.
type OrganizationBillingAccountReconciler struct {
	// DryRun logs each organization the reconciler would create an account
	// for, and creates nothing.
	DryRun bool

	client client.Client
	// reader reads billing accounts from the API server rather than the
	// cache, so an account a client created a moment ago isn't missed and
	// doubled.
	reader client.Reader
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizations,verbs=get;list;watch

// Reconcile creates one organization's billing account, if it needs one.
func (r *OrganizationBillingAccountReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("organization", req.Name)

	var org resourcemanagerv1alpha1.Organization
	if err := r.client.Get(ctx, req.NamespacedName, &org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !org.DeletionTimestamp.IsZero() || org.Annotations[OrganizationAutoCreateAnnotation] == "false" {
		return ctrl.Result{}, nil
	}
	namespace := organizationNamespacePrefix + org.Name

	var accounts billingv1alpha1.BillingAccountList
	if err := r.reader.List(ctx, &accounts, client.InNamespace(namespace), client.Limit(1)); err != nil {
		return ctrl.Result{}, fmt.Errorf("list billing accounts: %w", err)
	}
	if len(accounts.Items) > 0 {
		return ctrl.Result{}, nil
	}
	if !contactInfoComplete(org.Spec.ContactInfo) {
		// The organization's update brings it back once its contact
		// details are filled in.
		return ctrl.Result{}, nil
	}

	account := billingAccountForOrganization(&org)
	if r.DryRun {
		logger.Info("dry run: would create the organization's billing account",
			"namespace", account.Namespace, "billingAccount", account.Name)
		return ctrl.Result{}, nil
	}

	if err := r.client.Create(ctx, account); err != nil {
		switch {
		case apierrors.IsAlreadyExists(err):
			// A client created it under the same name first.
			return ctrl.Result{}, nil
		case apierrors.IsInvalid(err):
			// Billing refuses the organization's contact details (an email
			// address it doesn't accept, say). Retrying won't help; the
			// organization's next change brings it back.
			logger.Error(err, "billing refused the organization's contact details; not creating its billing account")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("create billing account: %w", err)
	}
	logger.Info("created the organization's billing account",
		"namespace", account.Namespace, "billingAccount", account.Name)
	return ctrl.Result{}, nil
}

// contactInfoComplete reports whether an organization's contact details
// are enough to create its billing account: the email and name Milo needs
// for onboarding to complete.
func contactInfoComplete(info *resourcemanagerv1alpha1.OrganizationContactInfo) bool {
	return info != nil && info.Email != "" && info.Name != ""
}

// billingAccountForOrganization is the billing account billing creates for
// an organization.
func billingAccountForOrganization(org *resourcemanagerv1alpha1.Organization) *billingv1alpha1.BillingAccount {
	info := org.Spec.ContactInfo
	contact := &billingv1alpha1.BillingContactInfo{
		Email:         info.Email,
		Name:          info.Name,
		BusinessName:  info.BusinessName,
		InvoiceEmails: []string{info.Email},
	}
	if a := info.Address; a != nil {
		contact.Address = &billingv1alpha1.BillingAddress{
			Country:    a.Country,
			Line1:      a.Line1,
			Line2:      a.Line2,
			City:       a.City,
			Region:     a.Region,
			PostalCode: a.PostalCode,
		}
	}

	annotations := map[string]string{AutoCreatedAnnotation: "true"}
	if displayName := org.Annotations[displayNameAnnotation]; displayName != "" {
		annotations[displayNameAnnotation] = displayName
	}

	return &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:        org.Name,
			Namespace:   organizationNamespacePrefix + org.Name,
			Annotations: annotations,
		},
		Spec: billingv1alpha1.BillingAccountSpec{
			CurrencyCode:          autoCreatedAccountCurrency,
			ContactInfo:           contact,
			DefaultForNewProjects: true,
		},
	}
}

// organizationMayNeedAccount passes Organization creates, generic events,
// and updates that change the spec (contact details filled in) or the
// opt-out annotation. Deletions need nothing.
var organizationMayNeedAccount = predicate.Funcs{
	CreateFunc: func(event.CreateEvent) bool { return true },
	DeleteFunc: func(event.DeleteEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectNew.GetDeletionTimestamp().IsZero() &&
			(e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() ||
				e.ObjectOld.GetAnnotations()[OrganizationAutoCreateAnnotation] != e.ObjectNew.GetAnnotations()[OrganizationAutoCreateAnnotation])
	},
	GenericFunc: func(event.GenericEvent) bool { return true },
}

// SetupWithManager sets up the reconciler with the manager.
func (r *OrganizationBillingAccountReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.reader = mgr.GetAPIReader()
	return ctrl.NewControllerManagedBy(mgr).
		Named("organizationbillingaccount").
		For(&resourcemanagerv1alpha1.Organization{}, builder.WithPredicates(organizationMayNeedAccount)).
		Complete(r)
}
