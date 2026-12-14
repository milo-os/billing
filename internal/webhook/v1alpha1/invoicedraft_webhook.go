// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"fmt"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

var invoiceDraftLog = logf.Log.WithName("invoicedraft-webhook")

// SetupInvoiceDraftWebhookWithManager registers the InvoiceDraft
// validating webhook.
func SetupInvoiceDraftWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &billingv1alpha1.InvoiceDraft{}).
		WithValidator(&invoiceDraftWebhook{Client: mgr.GetClient()}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-billing-miloapis-com-v1alpha1-invoicedraft,mutating=false,failurePolicy=fail,sideEffects=None,groups=billing.miloapis.com,resources=invoicedrafts,verbs=create;update,versions=v1alpha1,name=vinvoicedraft.kb.io,admissionReviewVersions=v1

type invoiceDraftWebhook struct {
	client.Client
}

var _ admission.Validator[*billingv1alpha1.InvoiceDraft] = &invoiceDraftWebhook{}

// ValidateCreate implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateCreate(ctx context.Context, obj *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	opts, err := r.options(ctx, nil, obj)
	if err != nil {
		return nil, err
	}
	if errs := validation.ValidateInvoiceDraftCreate(obj, opts); len(errs) > 0 {
		return nil, errors.NewInvalid(obj.GetObjectKind().GroupVersionKind().GroupKind(), obj.Name, errs)
	}
	return nil, nil
}

// ValidateUpdate implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateUpdate(ctx context.Context, oldObj, newObj *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	opts, err := r.options(ctx, oldObj, newObj)
	if err != nil {
		return nil, err
	}
	if errs := validation.ValidateInvoiceDraftUpdate(oldObj, newObj, opts); len(errs) > 0 {
		return nil, errors.NewInvalid(newObj.GetObjectKind().GroupVersionKind().GroupKind(), newObj.Name, errs)
	}
	return nil, nil
}

// ValidateDelete implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateDelete(context.Context, *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	return nil, nil
}

// options asks IAM whether the caller may write billing's lines, only when
// the request changes them.
func (r *invoiceDraftWebhook) options(ctx context.Context, oldObj, newObj *billingv1alpha1.InvoiceDraft) (validation.InvoiceDraftOptions, error) {
	var opts validation.InvoiceDraftOptions
	if !validation.BillingLinesChanged(oldObj, newObj) {
		return opts, nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		invoiceDraftLog.Error(err, "failed to retrieve admission request; denying billing line writes")
		return opts, nil
	}
	sar := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb:      validation.InvoiceDraftBillingLinesVerb,
				Group:     billingv1alpha1.GroupVersion.Group,
				Resource:  "invoicedrafts",
				Namespace: newObj.Namespace,
				Name:      newObj.Name,
			},
			User:   req.UserInfo.Username,
			Groups: req.UserInfo.Groups,
			UID:    req.UserInfo.UID,
			Extra:  convertAuthExtra(req.UserInfo.Extra),
		},
	}
	if err := r.Create(ctx, sar); err != nil {
		invoiceDraftLog.Error(err, "failed to evaluate SubjectAccessReview for invoice draft billing lines",
			"invoiceDraft", newObj.Name, "user", req.UserInfo.Username)
		return opts, errors.NewInternalError(fmt.Errorf("couldn't verify permission to write billing lines: %w", err))
	}
	opts.CanWriteBillingLines = sar.Status.Allowed
	return opts, nil
}
