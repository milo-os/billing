// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"fmt"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
	"go.miloapis.com/billing/pkg/features"
)

var offerLog = logf.Log.WithName("offer-webhook")

// SetupOfferWebhookWithManager registers the Offer webhook with the manager.
// locationClasses are the LocationClasses billing sells from.
func SetupOfferWebhookWithManager(mgr ctrl.Manager, locationClasses []string) error {
	webhook := &offerWebhook{Client: mgr.GetClient(), reader: mgr.GetAPIReader(), locationClasses: locationClasses}

	return ctrl.NewWebhookManagedBy(mgr, &billingv1alpha1.Offer{}).
		WithValidator(webhook).
		Complete()
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=servicepricings,verbs=get;list;watch
// +kubebuilder:rbac:groups=locations.miloapis.com,resources=locations,verbs=get

// +kubebuilder:webhook:path=/validate-billing-miloapis-com-v1alpha1-offer,mutating=false,failurePolicy=fail,sideEffects=None,groups=billing.miloapis.com,resources=offers,verbs=create;update;delete,versions=v1alpha1,name=voffer.kb.io,admissionReviewVersions=v1

type offerWebhook struct {
	client.Client
	reader          client.Reader
	locationClasses []string
}

var _ admission.Validator[*billingv1alpha1.Offer] = &offerWebhook{}

// callerCanWriteSnapshot reports whether the admission caller holds
// billing.miloapis.com/offers.writeSnapshot. The controller's identity is
// determined by IAM authorization, not by comparing usernames in the webhook.
func (r *offerWebhook) callerCanWriteSnapshot(ctx context.Context, user authenticationv1.UserInfo, offerName string) (bool, error) {
	sar := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb:     validation.OfferSnapshotWriteVerb,
				Group:    billingv1alpha1.GroupVersion.Group,
				Resource: "offers",
				Name:     offerName,
			},
			User:   user.Username,
			Groups: user.Groups,
			UID:    user.UID,
			Extra:  convertAuthExtra(user.Extra),
		},
	}
	if err := r.Create(ctx, sar); err != nil {
		offerLog.Error(err, "failed to evaluate SubjectAccessReview for Offer snapshot write",
			"offer", offerName, "user", user.Username)
		return false, fmt.Errorf("couldn't verify permissions to write Offer pricing snapshot: %w", err)
	}
	return sar.Status.Allowed, nil
}

func convertAuthExtra(in map[string]authenticationv1.ExtraValue) map[string]authorizationv1.ExtraValue {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]authorizationv1.ExtraValue, len(in))
	for k, v := range in {
		out[k] = authorizationv1.ExtraValue(v)
	}
	return out
}

// ValidateCreate implements admission.Validator.
func (r *offerWebhook) ValidateCreate(ctx context.Context, obj *billingv1alpha1.Offer) (admission.Warnings, error) {
	offerLog.Info("validating create", "name", obj.GetName())

	errs := validation.ValidateOfferCreate(obj)
	if obj.Spec.SignupCredit != nil && !utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants) {
		errs = append(errs, field.Forbidden(
			field.NewPath("spec", "signupCredit"),
			"signupCredit cannot be set when the CreditGrants feature gate is disabled",
		))
	}
	errs = append(errs, validation.ValidateOfferServicePricingRefs(ctx, r.Client, obj, r.locationClasses)...)
	errs = append(errs, validateServiceFieldsGate(nil, obj)...)
	if len(errs) > 0 {
		return nil, errors.NewInvalid(
			obj.GetObjectKind().GroupVersionKind().GroupKind(),
			obj.Name,
			errs,
		)
	}

	return nil, nil
}

// ValidateUpdate implements admission.Validator.
func (r *offerWebhook) ValidateUpdate(ctx context.Context, oldObj, newObj *billingv1alpha1.Offer) (admission.Warnings, error) {
	offerLog.Info("validating update", "name", newObj.GetName())

	opts := validation.OfferUpdateOptions{}
	if validation.IsControllerSnapshotFill(oldObj, newObj) {
		req, err := admission.RequestFromContext(ctx)
		if err != nil {
			offerLog.Error(err, "failed to retrieve admission request; denying snapshot writes")
		} else {
			allowed, sarErr := r.callerCanWriteSnapshot(ctx, req.UserInfo, newObj.GetName())
			switch {
			case sarErr != nil:
				offerLog.Error(sarErr, "denying servicePricings snapshot write; authorization check failed",
					"offer", newObj.GetName(), "user", req.UserInfo.Username)
			case allowed:
				opts.AllowSnapshotWrite = true
			default:
				offerLog.Info("denying servicePricings snapshot write; caller lacks offers.writeSnapshot",
					"offer", newObj.GetName(), "user", req.UserInfo.Username)
			}
		}
	}

	errs := validation.ValidateOfferUpdate(oldObj, newObj, opts)
	if newObj.Spec.SignupCredit != nil && !utilfeature.DefaultFeatureGate.Enabled(features.CreditGrants) {
		errs = append(errs, field.Forbidden(
			field.NewPath("spec", "signupCredit"),
			"signupCredit cannot be set when the CreditGrants feature gate is disabled",
		))
	}
	if refsNeedCheck(oldObj, newObj) {
		errs = append(errs, validation.ValidateOfferServicePricingRefs(ctx, r.Client, newObj, r.locationClasses)...)
	}
	errs = append(errs, validateServiceFieldsGate(oldObj, newObj)...)
	if len(errs) > 0 {
		return nil, errors.NewInvalid(
			newObj.GetObjectKind().GroupVersionKind().GroupKind(),
			newObj.Name,
			errs,
		)
	}

	return nil, nil
}

// refsNeedCheck reports whether an update changes which pricings an
// unpublished Offer would snapshot: its refs, or its launch stage (the
// publish). Once the snapshot is written, the refs no longer matter.
func refsNeedCheck(oldObj, newObj *billingv1alpha1.Offer) bool {
	if len(newObj.Spec.ServicePricings) > 0 {
		return false
	}
	return oldObj.Spec.LaunchStage != newObj.Spec.LaunchStage ||
		!apiequality.Semantic.DeepEqual(oldObj.Spec.ServicePricingRefs, newObj.Spec.ServicePricingRefs)
}

// ValidateDelete implements admission.Validator.
func (r *offerWebhook) ValidateDelete(ctx context.Context, obj *billingv1alpha1.Offer) (admission.Warnings, error) {
	offerLog.Info("validating delete", "name", obj.GetName())

	if errs := validation.ValidateOfferDelete(ctx, r.reader, obj); len(errs) > 0 {
		return nil, errors.NewInvalid(billingv1alpha1.GroupVersion.WithKind("Offer").GroupKind(), obj.Name, errs)
	}
	return nil, nil
}

// validateServiceFieldsGate refuses service fields on an Offer line while
// the BillingBuiltInvoices feature gate is off: OpenMeter subscriptions
// don't read them, so they'd bill differently from what the line says. A
// line that already had them can keep them. oldObj is nil on create.
func validateServiceFieldsGate(oldObj, newObj *billingv1alpha1.Offer) field.ErrorList {
	if utilfeature.DefaultFeatureGate.Enabled(features.BillingBuiltInvoices) {
		return nil
	}
	had := map[string]bool{}
	if oldObj != nil {
		for _, ref := range oldObj.Spec.ServicePricingRefs {
			if validation.HasServiceFields(ref) {
				had[validation.ServiceKey(ref)] = true
			}
		}
	}
	var errs field.ErrorList
	for i, ref := range newObj.Spec.ServicePricingRefs {
		if validation.HasServiceFields(ref) && !had[validation.ServiceKey(ref)] {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "servicePricingRefs").Index(i),
				"key, location, startsAt, billingStartsAt, endsAt, alignToInvoiceDate and parentKey can't be set yet: "+
					"the BillingBuiltInvoices feature gate is disabled"))
		}
	}
	return errs
}
