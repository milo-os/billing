// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"

	"k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

// SetupPriceListWebhookWithManager registers the PriceList webhook with the
// manager.
func SetupPriceListWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &billingv1alpha1.PriceList{}).
		WithValidator(&priceListWebhook{}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-billing-miloapis-com-v1alpha1-pricelist,mutating=false,failurePolicy=fail,sideEffects=None,groups=billing.miloapis.com,resources=pricelists,verbs=create;update,versions=v1alpha1,name=vpricelist.kb.io,admissionReviewVersions=v1

type priceListWebhook struct{}

var _ admission.Validator[*billingv1alpha1.PriceList] = &priceListWebhook{}

// ValidateCreate implements admission.Validator.
func (w *priceListWebhook) ValidateCreate(_ context.Context, obj *billingv1alpha1.PriceList) (admission.Warnings, error) {
	return nil, priceListInvalid(obj)
}

// ValidateUpdate implements admission.Validator.
func (w *priceListWebhook) ValidateUpdate(_ context.Context, _, newObj *billingv1alpha1.PriceList) (admission.Warnings, error) {
	return nil, priceListInvalid(newObj)
}

// ValidateDelete implements admission.Validator.
func (w *priceListWebhook) ValidateDelete(_ context.Context, _ *billingv1alpha1.PriceList) (admission.Warnings, error) {
	return nil, nil
}

func priceListInvalid(obj *billingv1alpha1.PriceList) error {
	if errs := validation.ValidatePriceList(obj); len(errs) > 0 {
		return errors.NewInvalid(billingv1alpha1.GroupVersion.WithKind("PriceList").GroupKind(), obj.Name, errs)
	}
	return nil
}
