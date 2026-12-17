// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

var invoiceDraftLog = logf.Log.WithName("invoicedraft-webhook")

// SetupInvoiceDraftWebhookWithManager registers the InvoiceDraft defaulting
// and validating webhooks. sends is whether billing sends invoices in this
// environment (invoiceRun On): without it a separate invoice would never
// go out, so none can be made.
func SetupInvoiceDraftWebhookWithManager(mgr ctrl.Manager, sends bool) error {
	webhook := &invoiceDraftWebhook{Client: mgr.GetClient(), reader: mgr.GetAPIReader(), sends: sends}
	return ctrl.NewWebhookManagedBy(mgr, &billingv1alpha1.InvoiceDraft{}).
		WithDefaulter(webhook).
		WithValidator(webhook).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-billing-miloapis-com-v1alpha1-invoicedraft,mutating=true,failurePolicy=fail,sideEffects=None,groups=billing.miloapis.com,resources=invoicedrafts,verbs=create;update,versions=v1alpha1,name=minvoicedraft.kb.io,admissionReviewVersions=v1

// +kubebuilder:webhook:path=/validate-billing-miloapis-com-v1alpha1-invoicedraft,mutating=false,failurePolicy=fail,sideEffects=None,groups=billing.miloapis.com,resources=invoicedrafts,verbs=create;update;delete,versions=v1alpha1,name=vinvoicedraft.kb.io,admissionReviewVersions=v1

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts;billingentitlements;invoices;offers;servicepricings,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get

type invoiceDraftWebhook struct {
	client.Client
	reader client.Reader
	sends  bool
	// now returns the current time; time.Now when unset.
	now func() time.Time
}

var (
	_ admission.Defaulter[*billingv1alpha1.InvoiceDraft] = &invoiceDraftWebhook{}
	_ admission.Validator[*billingv1alpha1.InvoiceDraft] = &invoiceDraftWebhook{}
)

func (r *invoiceDraftWebhook) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// Default fills in the Staff lines being added or changed, works out their
// amounts, and records who did it. A new draft is owned by its billing
// account, and a separate invoice is dated today unless it says otherwise.
// Lines already on the draft are left as they are.
func (r *invoiceDraftWebhook) Default(ctx context.Context, draft *billingv1alpha1.InvoiceDraft) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return errors.NewInternalError(fmt.Errorf("reading the admission request: %w", err))
	}
	var old *billingv1alpha1.InvoiceDraft
	if req.Operation == admissionv1.Update {
		old = &billingv1alpha1.InvoiceDraft{}
		if err := json.Unmarshal(req.OldObject.Raw, old); err != nil {
			return errors.NewInternalError(fmt.Errorf("reading the invoice draft being changed: %w", err))
		}
	}
	if err := r.keepLineChanges(ctx, req, old, draft); err != nil {
		return err
	}
	changed := validation.ChangedStaffLines(old, draft)
	if old != nil && len(changed) == 0 {
		// Lines may still have been removed.
		return r.recordLineChanges(req, old, draft, nil)
	}

	account := r.account(ctx, draft)
	if old == nil {
		if validation.IsSeparateInvoice(draft) && draft.Spec.Date.IsZero() {
			draft.Spec.Date = metav1.NewTime(r.clock().UTC().Truncate(24 * time.Hour))
		}
		if account != nil {
			addOwnerReference(draft, "BillingAccount", account.Name, account.UID)
		}
	}
	var period *billingv1alpha1.BilledPeriod
	if slices.ContainsFunc(changed, func(i int) bool { return draft.Spec.Lines[i].Period == nil }) {
		if period, err = validation.StaffLineDefaultPeriod(ctx, r.reader, account, r.clock()); err != nil {
			return errors.NewInternalError(fmt.Errorf("working out the account's billing period: %w", err))
		}
	}
	var errs field.ErrorList
	for _, i := range changed {
		line := &draft.Spec.Lines[i]
		line.AddedBy = req.UserInfo.Username
		var place string
		if line.Location != "" {
			if place, err = validation.LocationDisplayName(ctx, r.reader, line.Location); err != nil {
				return errors.NewInternalError(err)
			}
		}
		errs = append(errs, validation.CompleteStaffLine(line, validation.StaffLinePricing(ctx, r.reader, line), place, period,
			field.NewPath("spec", "lines").Index(i))...)
	}
	// Refused here rather than in validation: without an amount, the CRD's
	// schema would refuse the line first, for the amount and not for why
	// it couldn't be worked out.
	if err := invalidInvoiceDraft(draft, errs); err != nil {
		return err
	}
	return r.recordLineChanges(req, old, draft, changed)
}

// keepLineChanges puts back the line changes waiting to be recorded on the
// timeline, unless it's billing's controller taking them off as it records
// them.
func (r *invoiceDraftWebhook) keepLineChanges(ctx context.Context, req admission.Request, old, draft *billingv1alpha1.InvoiceDraft) error {
	const key = validation.StaffLineChangesAnnotation
	waiting := ""
	if old != nil {
		waiting = old.Annotations[key]
	}
	if draft.Annotations[key] == waiting {
		return nil
	}
	if billing, err := r.canWriteBillingLines(ctx, req, draft); err != nil || billing {
		return err
	}
	if waiting == "" {
		delete(draft.Annotations, key)
		return nil
	}
	if draft.Annotations == nil {
		draft.Annotations = map[string]string{}
	}
	draft.Annotations[key] = waiting
	return nil
}

// recordLineChanges notes what a request changed in the draft's Staff lines,
// for billing's controller to record on the timeline.
func (r *invoiceDraftWebhook) recordLineChanges(req admission.Request, old, draft *billingv1alpha1.InvoiceDraft, changed []int) error {
	if err := validation.RecordStaffLineChanges(old, draft, changed, req.UserInfo.Username); err != nil {
		return errors.NewInternalError(fmt.Errorf("noting the line changes for the timeline: %w", err))
	}
	return nil
}

// account reads the draft's billing account, or nil when it can't be read;
// validation then reports why.
func (r *invoiceDraftWebhook) account(ctx context.Context, draft *billingv1alpha1.InvoiceDraft) *billingv1alpha1.BillingAccount {
	var account billingv1alpha1.BillingAccount
	key := types.NamespacedName{Namespace: draft.Namespace, Name: draft.Spec.BillingAccountRef.Name}
	if key.Name == "" || r.reader.Get(ctx, key, &account) != nil {
		return nil
	}
	return &account
}

// ValidateCreate implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateCreate(ctx context.Context, obj *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	opts, err := r.options(ctx, nil, obj)
	if err != nil {
		return nil, err
	}
	errs := validation.ValidateInvoiceDraftCreate(obj, opts)
	var account *billingv1alpha1.BillingAccount
	if validation.IsSeparateInvoice(obj) {
		if !r.sends {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "send"),
				"billing doesn't send invoices here yet (invoiceRun is off), so a separate invoice would never go out"))
		}
		var accountErrs field.ErrorList
		account, accountErrs = validation.ValidateSeparateInvoice(ctx, r.reader, obj)
		errs = append(errs, accountErrs...)
		errs = append(errs, validation.ValidateInvoiceDraftDueDate(obj, account)...)
	} else {
		account = r.account(ctx, obj)
	}
	if len(obj.Spec.Services) > 0 {
		errs = append(errs, validation.ValidateInvoiceDraftServiceKeys(ctx, r.reader, obj)...)
	}
	errs = append(errs, validation.ValidateStaffLines(ctx, r.reader, nil, obj, account, r.clock())...)
	return nil, invalidInvoiceDraft(obj, errs)
}

// ValidateUpdate implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateUpdate(ctx context.Context, oldObj, newObj *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	opts, err := r.options(ctx, oldObj, newObj)
	if err != nil {
		return nil, err
	}
	errs := validation.ValidateInvoiceDraftUpdate(oldObj, newObj, opts)
	if len(newObj.Spec.Services) > 0 && !reflect.DeepEqual(oldObj.Spec.Services, newObj.Spec.Services) {
		errs = append(errs, validation.ValidateInvoiceDraftServiceKeys(ctx, r.reader, newObj)...)
	}
	staffLines := len(validation.ChangedStaffLines(oldObj, newObj)) > 0
	dueDate := newObj.Spec.DaysUntilDue != nil && !reflect.DeepEqual(oldObj.Spec.DaysUntilDue, newObj.Spec.DaysUntilDue)
	if staffLines || dueDate {
		account := r.account(ctx, newObj)
		errs = append(errs, validation.ValidateStaffLines(ctx, r.reader, oldObj, newObj, account, r.clock())...)
		if dueDate {
			errs = append(errs, validation.ValidateInvoiceDraftDueDate(newObj, account)...)
		}
	}
	return nil, invalidInvoiceDraft(newObj, errs)
}

// ValidateDelete implements admission.Validator.
func (r *invoiceDraftWebhook) ValidateDelete(ctx context.Context, obj *billingv1alpha1.InvoiceDraft) (admission.Warnings, error) {
	return nil, invalidInvoiceDraft(obj, validation.ValidateInvoiceDraftDelete(ctx, r.reader, obj))
}

// invalidInvoiceDraft is errs as an API error, nil without any.
func invalidInvoiceDraft(d *billingv1alpha1.InvoiceDraft, errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return errors.NewInvalid(billingv1alpha1.GroupVersion.WithKind("InvoiceDraft").GroupKind(), d.Name, errs)
}

// options asks IAM whether the caller may write billing's lines, only when
// the request changes them, makes or moves an upcoming invoice, or puts back
// one being sent, which only billing does.
func (r *invoiceDraftWebhook) options(ctx context.Context, oldObj, newObj *billingv1alpha1.InvoiceDraft) (validation.InvoiceDraftOptions, error) {
	var opts validation.InvoiceDraftOptions
	upcoming := oldObj == nil && !validation.IsSeparateInvoice(newObj)
	moved := oldObj != nil && !oldObj.Spec.Date.Equal(&newObj.Spec.Date)
	if !upcoming && !moved && !validation.PutBack(oldObj, newObj) && !validation.BillingLinesChanged(oldObj, newObj) {
		return opts, nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		invoiceDraftLog.Error(err, "failed to retrieve admission request; denying billing line writes")
		return opts, nil
	}
	opts.CanWriteBillingLines, err = r.canWriteBillingLines(ctx, req, newObj)
	return opts, err
}

// canWriteBillingLines asks IAM whether whoever made a request holds
// invoicedrafts.writeBillingLines: billing's controller.
func (r *invoiceDraftWebhook) canWriteBillingLines(ctx context.Context, req admission.Request, draft *billingv1alpha1.InvoiceDraft) (bool, error) {
	sar := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb:      validation.InvoiceDraftBillingLinesVerb,
				Group:     billingv1alpha1.GroupVersion.Group,
				Resource:  "invoicedrafts",
				Namespace: draft.Namespace,
				Name:      draft.Name,
			},
			User:   req.UserInfo.Username,
			Groups: req.UserInfo.Groups,
			UID:    req.UserInfo.UID,
			Extra:  convertAuthExtra(req.UserInfo.Extra),
		},
	}
	if err := r.Create(ctx, sar); err != nil {
		invoiceDraftLog.Error(err, "failed to evaluate SubjectAccessReview for invoice draft billing lines",
			"invoiceDraft", draft.Name, "user", req.UserInfo.Username)
		return false, errors.NewInternalError(fmt.Errorf("couldn't verify permission to write billing lines: %w", err))
	}
	return sar.Status.Allowed, nil
}
