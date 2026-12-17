// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"fmt"

	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	billingv1alpha1ac "go.miloapis.com/billing/applyconfiguration/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

const (
	billingAccountFinalizer = "billing.miloapis.com/billing-account"

	// billingAccountFieldOwner is the field manager name used by this
	// reconciler when it server-side-applies finalizer changes. SSA
	// scopes our writes to the fields we declare in the apply payload,
	// so other managers' writes to spec / status / other finalizers
	// stay intact even when we apply a stale copy.
	billingAccountFieldOwner = "billing-controller"
)

// BillingAccountReconciler reconciles a BillingAccount object.
type BillingAccountReconciler struct {
	client client.Client
	// live reads Locations, which aren't worth a cache: few accounts have
	// services at one, and they hardly change.
	live     client.Reader
	recorder record.EventRecorder
	now      func() time.Time
}

// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts/finalizers,verbs=update
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccountbindings,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=paymentmethods,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=invoices,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingarrangements,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingarrangementapplications,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingentitlements,verbs=get;list;watch
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=offers,verbs=get;list;watch
// +kubebuilder:rbac:groups=locations.miloapis.com,resources=locations,verbs=get

func (r *BillingAccountReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var account billingv1alpha1.BillingAccount
	if err := r.client.Get(ctx, req.NamespacedName, &account); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Handle deletion with finalizer
	if !account.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, r.client, &account)
	}

	// Ensure finalizer is present via Server-Side Apply. SSA declares
	// ownership of only the fields in the apply payload (here just
	// metadata.finalizers), so other managers' writes to spec — e.g.
	// contactInfo.invoiceEmails set by the portal at create time —
	// stay intact even when our local copy hasn't observed them yet.
	// A full Update would PUT our stale spec back and strip such
	// fields.
	if !controllerutil.ContainsFinalizer(&account, billingAccountFinalizer) {
		if err := r.client.Apply(ctx,
			billingv1alpha1ac.BillingAccount(account.Name, account.Namespace).
				WithFinalizers(billingAccountFinalizer),
			client.FieldOwner(billingAccountFieldOwner),
			client.ForceOwnership,
		); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to add finalizer: %w", err)
		}
		return ctrl.Result{}, nil
	}

	// Make the account's only Active card its default. This patches spec
	// and refreshes account from the response, so it runs before any
	// status is computed.
	if err := r.reconcileDefaultPaymentMethod(ctx, &account); err != nil {
		return ctrl.Result{}, fmt.Errorf("defaulting payment method: %w", err)
	}

	// Determine the target phase based on current state
	targetPhase := r.determinePhase(&account)

	// Count linked projects
	linkedCount, err := r.countActiveBindings(ctx, r.client, &account)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to count active bindings: %w", err)
	}

	// Update status
	account.Status.Phase = targetPhase
	account.Status.LinkedProjectsCount = linkedCount
	account.Status.ObservedGeneration = account.Generation

	// Set Ready condition
	if targetPhase == billingv1alpha1.BillingAccountPhaseReady {
		apimeta.SetStatusCondition(&account.Status.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: account.Generation,
			Reason:             "BillingAccountReady",
			Message:            "Billing account is active and ready for project binding.",
		})
	} else {
		apimeta.SetStatusCondition(&account.Status.Conditions, metav1.Condition{
			Type:               ConditionTypeReady,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: account.Generation,
			Reason:             "BillingAccountNotReady",
			Message:            fmt.Sprintf("Billing account is in %s phase.", targetPhase),
		})
	}

	// Resolve and project the default-payment-method health onto status.
	r.reconcileDefaultPaymentMethodCondition(ctx, &account)

	// Resolve and project invoicing health onto status.
	invoicingBefore := invoicingCondition(&account)
	pastDueInvoice, err := r.reconcileInvoicingCondition(ctx, &account)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconciling invoicing condition: %w", err)
	}

	// Combine the payment method and any staff-granted arrangement into
	// the single PaymentReady signal. Must run after the default payment
	// method condition is projected.
	now := nowFrom(r.now)
	nextBoundary, err := r.reconcilePaymentReadyCondition(ctx, &account, now)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconciling payment ready condition: %w", err)
	}

	// Publish the Offer's discounts and the contract so customers can see
	// them without reading the entitlement or the Offer.
	termBefore, renewalBefore := contractTermStatus(&account)
	termBoundary, err := r.reconcileEntitlementSummary(ctx, &account, now)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconciling discounts and contract: %w", err)
	}
	if !termBoundary.IsZero() && (nextBoundary.IsZero() || termBoundary.Before(nextBoundary)) {
		nextBoundary = termBoundary
	}

	if err := r.client.Status().Update(ctx, &account); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update status: %w", err)
	}
	recordInvoicingTransition(r.recorder, &account, invoicingBefore, pastDueInvoice)
	termAfter, renewalAfter := contractTermStatus(&account)
	recordContractTermTransition(r.recorder, &account, termBefore, termAfter, renewalBefore, renewalAfter)

	logger.Info("reconciled billing account",
		"phase", targetPhase,
		"linkedProjects", linkedCount,
	)

	// Requeue when an arrangement starts or ends, or the contract's term
	// reaches a renewal date, an end or a stop, so PaymentReady and
	// ContractRenewalDue flip on time rather than on the next unrelated
	// event.
	return requeueAt(nextBoundary, now), nil
}

// determinePhase computes the target phase based on the account's current
// state. Suspended and Archived are managed externally (by admin or payment
// system); all other phases converge to Ready.
func (r *BillingAccountReconciler) determinePhase(account *billingv1alpha1.BillingAccount) billingv1alpha1.BillingAccountPhase {
	switch account.Status.Phase {
	case billingv1alpha1.BillingAccountPhaseSuspended,
		billingv1alpha1.BillingAccountPhaseArchived:
		return account.Status.Phase
	}
	return billingv1alpha1.BillingAccountPhaseReady
}

// countActiveBindings counts the number of active BillingAccountBindings
// that reference this account.
func (r *BillingAccountReconciler) countActiveBindings(
	ctx context.Context,
	cl client.Client,
	account *billingv1alpha1.BillingAccount,
) (int32, error) {
	var bindingList billingv1alpha1.BillingAccountBindingList
	if err := cl.List(ctx, &bindingList,
		client.InNamespace(account.Namespace),
		client.MatchingFields{BindingBillingAccountRefField: account.Name},
	); err != nil {
		return 0, err
	}

	var count int32
	for i := range bindingList.Items {
		if bindingList.Items[i].Status.Phase == billingv1alpha1.BillingAccountBindingPhaseActive {
			count++
		}
	}

	return count, nil
}

// reconcileDelete handles the deletion of a BillingAccount.
func (r *BillingAccountReconciler) reconcileDelete(
	ctx context.Context,
	cl client.Client,
	account *billingv1alpha1.BillingAccount,
) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Check for active bindings
	activeCount, err := r.countActiveBindings(ctx, cl, account)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to check active bindings: %w", err)
	}

	if activeCount > 0 {
		logger.Info("billing account has active bindings, cannot finalize",
			"activeBindings", activeCount,
		)
		// Requeue to check again later
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Remove our finalizer via SSA: re-apply with no finalizers
	// list under our field owner. The apiserver drops our claim
	// on the entry while leaving other managers' finalizers (e.g.
	// amberflo-provider's customer-link finalizer) alone. See
	// the comment on the Add path above.
	if err := cl.Apply(ctx,
		billingv1alpha1ac.BillingAccount(account.Name, account.Namespace),
		client.FieldOwner(billingAccountFieldOwner),
	); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to remove finalizer: %w", err)
	}

	logger.Info("finalized billing account")
	return ctrl.Result{}, nil
}

// reconcileDefaultPaymentMethod sets spec.defaultPaymentMethodRef when the
// account has no default and exactly one Active payment method, so a
// customer's first card becomes the default without the client having to
// ask. An existing default is never replaced, and with several Active
// cards the choice is left to the customer.
//
// The patch carries the account's resourceVersion, so a default set by
// someone else since our read wins and this reconcile retries. On success
// account is updated in place with the server's copy.
func (r *BillingAccountReconciler) reconcileDefaultPaymentMethod(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
) error {
	if account.Spec.DefaultPaymentMethodRef != nil && account.Spec.DefaultPaymentMethodRef.Name != "" {
		return nil
	}

	var pmList billingv1alpha1.PaymentMethodList
	if err := r.client.List(ctx, &pmList,
		client.InNamespace(account.Namespace),
		client.MatchingFields{PaymentMethodBillingAccountRefField: account.Name},
	); err != nil {
		return fmt.Errorf("listing payment methods: %w", err)
	}

	var active *billingv1alpha1.PaymentMethod
	for i := range pmList.Items {
		pm := &pmList.Items[i]
		if pm.Status.Phase != billingv1alpha1.PaymentMethodPhaseActive || !pm.DeletionTimestamp.IsZero() {
			continue
		}
		if active != nil {
			return nil
		}
		active = pm
	}
	if active == nil {
		return nil
	}

	base := account.DeepCopy()
	account.Spec.DefaultPaymentMethodRef = &billingv1alpha1.DefaultPaymentMethodRef{Name: active.Name}
	if err := r.client.Patch(ctx, account,
		client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}),
	); err != nil {
		return fmt.Errorf("setting default payment method %q: %w", active.Name, err)
	}
	log.FromContext(ctx).Info("defaulted payment method", "paymentMethod", active.Name)
	detail := cardEventDetail(active)
	if detail == nil {
		detail = map[string]string{}
	}
	detail[billingv1alpha1.EventAnnotationPaymentMethod] = active.Name
	recordTimelineEvent(r.recorder, account, detail, corev1.EventTypeNormal,
		billingv1alpha1.EventReasonDefaultPaymentMethodChanged,
		fmt.Sprintf("Payment method %q is now the default.", active.Name))
	return nil
}

// reconcileDefaultPaymentMethodCondition keeps the
// DefaultPaymentMethodReady condition in lock-step with the configured
// defaultPaymentMethodRef and the phase of the referenced PaymentMethod.
// Failures to resolve the referenced resource are surfaced as a False
// condition; they never bubble up as errors because they're a
// configuration concern, not a reconcile failure.
func (r *BillingAccountReconciler) reconcileDefaultPaymentMethodCondition(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
) {
	cond := metav1.Condition{
		Type:               billingv1alpha1.BillingAccountConditionDefaultPaymentMethodReady,
		ObservedGeneration: account.Generation,
	}

	switch {
	case account.Spec.DefaultPaymentMethodRef == nil || account.Spec.DefaultPaymentMethodRef.Name == "":
		cond.Status = metav1.ConditionFalse
		cond.Reason = "NotConfigured"
		cond.Message = "No default payment method has been configured for this billing account."

	default:
		var pm billingv1alpha1.PaymentMethod
		key := types.NamespacedName{Namespace: account.Namespace, Name: account.Spec.DefaultPaymentMethodRef.Name}
		err := r.client.Get(ctx, key, &pm)
		switch {
		case apierrors.IsNotFound(err):
			cond.Status = metav1.ConditionFalse
			cond.Reason = "PaymentMethodNotFound"
			cond.Message = fmt.Sprintf("Default payment method %q does not exist in namespace %q.", key.Name, key.Namespace)
		case err != nil:
			cond.Status = metav1.ConditionUnknown
			cond.Reason = "Unknown"
			cond.Message = fmt.Sprintf("Failed to read default payment method %q: %v.", key.Name, err)
		case pm.Status.Phase != billingv1alpha1.PaymentMethodPhaseActive:
			cond.Status = metav1.ConditionFalse
			cond.Reason = "PaymentMethodDegraded"
			cond.Message = fmt.Sprintf("Default payment method %q is in %s phase. Update defaultPaymentMethodRef to an active payment method.", pm.Name, pm.Status.Phase)
		default:
			cond.Status = metav1.ConditionTrue
			cond.Reason = "Ready"
			cond.Message = "Default payment method is active."
		}
	}

	apimeta.SetStatusCondition(&account.Status.Conditions, cond)
}

// reconcileEntitlementSummary publishes the prices and discounts of the
// Offer the account is entitled to on status.prices and status.discounts,
// its entitlement's contract on status.contract, with the
// ContractRenewalDue condition, the services it has on status.services, and
// when it's invoiced on status.invoiceSchedule. An account without a BillingEntitlement, or
// whose Offer isn't published yet, has none of them. It returns the next
// time the contract's term state changes, or the zero time.
func (r *BillingAccountReconciler) reconcileEntitlementSummary(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
	now time.Time,
) (time.Time, error) {
	entitlement, offer, err := r.entitledOffer(ctx, account)
	if err != nil {
		return time.Time{}, err
	}
	invoiceDay := validation.AccountInvoiceDay(account)
	account.Status.Discounts = accountDiscounts(offer)
	account.Status.Contract = accountContract(entitlement, offer, invoiceDay, now)
	account.Status.Prices = accountPrices(offer)
	// Whatever has become of its Offer, the account is still invoiced.
	account.Status.InvoiceSchedule = nil
	if be, err := r.accountEntitlement(ctx, account); err != nil {
		return time.Time{}, err
	} else if be != nil {
		account.Status.InvoiceSchedule = be.Status.InvoiceSchedule.DeepCopy()
	}
	services, servicesChange, err := r.accountServices(ctx, entitlement, offer, now)
	if err != nil {
		return time.Time{}, err
	}
	account.Status.Services = services

	var contract *billingv1alpha1.BillingContract
	if account.Status.Contract != nil {
		contract = entitlement.Spec.Contract
	}
	state, ok := validation.ContractTermAt(contract, invoiceDay, now)
	setContractRenewalDueCondition(account, contract, state, ok, now)
	next := validation.NextContractTermBoundary(state, ok, now)

	blocked, err := r.contractStopBlocked(ctx, entitlement, state, now)
	if err != nil {
		return time.Time{}, err
	}
	if blocked != "" || stopCheckDue(entitlement, state, now) {
		// Look again within the hour: the Offer to move onto may be fixed,
		// or retired, without anything here being told.
		if recheck := now.Add(contractStopRecheck); next.IsZero() || recheck.Before(next) {
			next = recheck
		}
	}
	if !servicesChange.IsZero() && (next.IsZero() || servicesChange.Before(next)) {
		next = servicesChange
	}
	if blocked != "" {
		apimeta.SetStatusCondition(&account.Status.Conditions, metav1.Condition{
			Type:               billingv1alpha1.BillingAccountConditionContractRenewalDue,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: account.Generation,
			Reason:             billingv1alpha1.ContractRenewalDueReasonStopBlocked,
			Message:            blocked,
		})
	}
	return next, nil
}

// invoicingChanged passes an entitlement whose invoice schedule or services
// changed, which are on its status.
func invoicingChanged() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		before, ok1 := e.ObjectOld.(*billingv1alpha1.BillingEntitlement)
		after, ok2 := e.ObjectNew.(*billingv1alpha1.BillingEntitlement)
		return ok1 && ok2 && (!apiequality.Semantic.DeepEqual(before.Status.InvoiceSchedule, after.Status.InvoiceSchedule) ||
			!apiequality.Semantic.DeepEqual(before.Status.Services, after.Status.Services))
	}}
}

// contractStopRecheck is how often billing checks again that an account can
// move onto the Offer its contract stops to, from the renewal notice until
// it has.
const contractStopRecheck = time.Hour

// contractStopGrace is how long after a contract's stop billing waits for
// the BillingEntitlement controller to move the account before it reports
// the stop as blocked.
const contractStopGrace = 10 * time.Minute

// contractMoved reports whether billing has moved the account onto the
// Offer its contract stopped to.
func contractMoved(entitlement *billingv1alpha1.BillingEntitlement) bool {
	_, moved := entitlement.Annotations[billingv1alpha1.BillingEntitlementContractStoppedAtAnnotation]
	return moved
}

// stopCheckDue reports whether a contract set to stop is close enough to its
// stop, or past it without the account having moved, for billing to check
// the Offer it moves onto: from the renewal notice before the stop.
func stopCheckDue(entitlement *billingv1alpha1.BillingEntitlement, state validation.ContractTermState, now time.Time) bool {
	return !state.StopsAt.IsZero() && entitlement != nil && !contractMoved(entitlement) &&
		!now.Before(state.StopsAt.AddDate(0, 0, -validation.ContractRenewalNoticeDays))
}

// contractStopBlocked says why the account can't be moved onto the Offer its
// contract stops to, from the renewal notice before the stop until it has
// moved, or returns "". Staff can then pick another Offer before the stop,
// or after it, since the account stays on the contract's prices until
// billing moves it.
func (r *BillingAccountReconciler) contractStopBlocked(
	ctx context.Context,
	entitlement *billingv1alpha1.BillingEntitlement,
	state validation.ContractTermState,
	now time.Time,
) (string, error) {
	if !stopCheckDue(entitlement, state, now) {
		return "", nil
	}
	name := entitlement.Spec.Contract.Term.OfferAfterRef.Name
	stopped := state.Phase == billingv1alpha1.ContractTermPhaseStopped
	problem, err := validation.OfferAfterRefProblem(ctx, r.client, name)
	if err != nil {
		return "", err
	}
	if problem == "" && stopped && !now.Before(state.StopsAt.Add(contractStopGrace)) {
		problem = "billing hasn't moved it there yet"
	}
	if problem == "" {
		return "", nil
	}
	const fix = " Point spec.contract.term.offerAfterRef at another Offer."
	if stopped {
		return fmt.Sprintf("The contract was due to stop on %s, but the account is still billed at the contract's prices: it can't move onto offer %q: %s.%s",
			formatEventDate(state.StopsAt), name, problem, fix), nil
	}
	return fmt.Sprintf("The contract stops on %s, but the account can't move onto offer %q then: %s.%s",
		formatEventDate(state.StopsAt), name, problem, fix), nil
}

// entitledOffer returns the account's BillingEntitlement and the published
// Offer it references, or nils when there is no entitlement or the Offer
// isn't assignable.
func (r *BillingAccountReconciler) entitledOffer(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
) (*billingv1alpha1.BillingEntitlement, *billingv1alpha1.Offer, error) {
	be, err := r.accountEntitlement(ctx, account)
	if be == nil || err != nil {
		return nil, nil, err
	}
	var offer billingv1alpha1.Offer
	if err := r.client.Get(ctx, types.NamespacedName{Name: be.Spec.OfferRef.Name}, &offer); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("getting offer %q: %w", be.Spec.OfferRef.Name, err)
	}
	if !validation.OfferIsAssignable(&offer) {
		return nil, nil, nil
	}
	return be, &offer, nil
}

// accountEntitlement returns the account's BillingEntitlement, or nil when
// it has none.
func (r *BillingAccountReconciler) accountEntitlement(ctx context.Context, account *billingv1alpha1.BillingAccount) (*billingv1alpha1.BillingEntitlement, error) {
	var entitlements billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &entitlements,
		client.InNamespace(account.Namespace),
		client.MatchingFields{BillingEntitlementBillingAccountRefField: account.Name},
	); err != nil {
		return nil, fmt.Errorf("listing billing entitlements: %w", err)
	}
	for i := range entitlements.Items {
		if be := &entitlements.Items[i]; be.DeletionTimestamp.IsZero() && be.Spec.OfferRef.Name != "" {
			return be, nil
		}
	}
	return nil, nil
}

// accountDiscounts lists every pricing in the Offer's snapshot with its
// resolved discount, or nil when none has a discount above 0%. Only the
// snapshot is read: it is what the provider bills, and it doesn't say
// whether a discount was set for the whole Offer or for one pricing.
func accountDiscounts(offer *billingv1alpha1.Offer) []billingv1alpha1.BillingAccountDiscount {
	if offer == nil {
		return nil
	}

	discounts := make([]billingv1alpha1.BillingAccountDiscount, 0, len(offer.Spec.ServicePricings))
	discounted := false
	for _, sp := range offer.Spec.ServicePricings {
		var percentage int32
		if sp.Discount != nil {
			percentage = sp.Discount.Percentage
		}
		discounted = discounted || percentage > 0
		discounts = append(discounts, billingv1alpha1.BillingAccountDiscount{
			Name:        sp.Name,
			Key:         lineKey(sp),
			Location:    sp.Location,
			ServiceRef:  sp.Spec.ServiceRef,
			DisplayName: sp.Spec.DisplayName,
			Percentage:  percentage,
		})
	}
	if !discounted {
		return nil
	}
	return discounts
}

// lineKey is an Offer line's key when it says more than its pricing's name.
func lineKey(sp billingv1alpha1.ServicePricingSnapshot) string {
	if key := validation.SnapshotServiceKey(sp); key != sp.Name {
		return key
	}
	return ""
}

// accountPrices lists every pricing in the Offer's snapshot, in order, with
// what it bills before its discount and the discount itself: a Usage
// pricing's meter and rates, or a fee's amount, quantity and interval. It is
// nil when there is no published Offer. As with accountDiscounts, only the
// snapshot is read.
func accountPrices(offer *billingv1alpha1.Offer) []billingv1alpha1.BillingAccountPrice {
	if offer == nil || len(offer.Spec.ServicePricings) == 0 {
		return nil
	}

	prices := make([]billingv1alpha1.BillingAccountPrice, 0, len(offer.Spec.ServicePricings))
	for _, sp := range offer.Spec.ServicePricings {
		price := billingv1alpha1.BillingAccountPrice{
			Name:        sp.Name,
			Key:         lineKey(sp),
			Location:    sp.Location,
			ServiceRef:  sp.Spec.ServiceRef,
			DisplayName: sp.Spec.DisplayName,
			SKU:         sp.Spec.SKU,
			ChargeType:  sp.Spec.ChargeType,
			Currency:    sp.Spec.Currency,
			PricingUnit: sp.Spec.PricingUnit,
		}
		if sp.Discount != nil {
			price.DiscountPercentage = sp.Discount.Percentage
		}
		switch sp.Spec.ChargeType {
		case billingv1alpha1.ChargeTypeUsage:
			price.Metric = sp.Spec.Metric
			for i := range sp.Spec.Rates {
				price.Rates = append(price.Rates, *sp.Spec.Rates[i].DeepCopy())
			}
		case billingv1alpha1.ChargeTypeOneTime, billingv1alpha1.ChargeTypeRecurring:
			price.Amount = sp.Spec.Amount
			price.Quantity = validation.SnapshotQuantity(sp)
			if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring {
				price.Interval = sp.Spec.Interval
			}
		}
		prices = append(prices, price)
	}
	return prices
}

// accountServices lists what the account has, in its Offer's order, with the
// dates billing has for each, then any taken off the Offer whose last billed
// period hasn't ended. It returns the next time one of those ends, or the
// zero time.
func (r *BillingAccountReconciler) accountServices(
	ctx context.Context,
	entitlement *billingv1alpha1.BillingEntitlement,
	offer *billingv1alpha1.Offer,
	now time.Time,
) ([]billingv1alpha1.BillingAccountService, time.Time, error) {
	if entitlement == nil || offer == nil {
		return nil, time.Time{}, nil
	}
	dates := map[string]billingv1alpha1.ServiceBillingStatus{}
	for _, s := range entitlement.Status.Services {
		dates[s.Key] = s
	}
	places := map[string]string{}
	var out []billingv1alpha1.BillingAccountService
	add := func(sp billingv1alpha1.ServicePricingSnapshot) error {
		svc := accountService(sp)
		if d, ok := dates[svc.Key]; ok && svc.ChargeType == billingv1alpha1.ChargeTypeRecurring {
			svc.StartsAt, svc.NextRenewalAt = d.StartsAt.DeepCopy(), d.NextRenewalAt.DeepCopy()
			svc.EndsAt, svc.LastBilledPeriod = d.EndsAt.DeepCopy(), d.LastBilledPeriod.DeepCopy()
		}
		if sp.Location != "" {
			if _, ok := places[sp.Location]; !ok {
				place, err := validation.LocationDisplayName(ctx, r.locationReader(), sp.Location)
				if err != nil {
					return err
				}
				places[sp.Location] = place
			}
			svc.Location = &billingv1alpha1.ServiceLocation{Name: sp.Location, DisplayName: places[sp.Location]}
		}
		out = append(out, svc)
		delete(dates, svc.Key)
		return nil
	}

	for _, sp := range offer.Spec.ServicePricings {
		if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage {
			continue
		}
		if err := add(sp); err != nil {
			return nil, time.Time{}, err
		}
	}

	// What's left was on an earlier Offer. Those still running are read from
	// the latest that had them.
	var next time.Time
	for key, d := range dates {
		if d.EndsAt == nil || !d.EndsAt.After(now) || (d.StartsAt != nil && !d.EndsAt.After(d.StartsAt.Time)) {
			delete(dates, key)
			continue
		}
		if next.IsZero() || d.EndsAt.Time.Before(next) {
			next = d.EndsAt.Time
		}
	}
	for i := len(entitlement.Status.Offers) - 1; i >= 0 && len(dates) > 0; i-- {
		var earlier billingv1alpha1.Offer
		if err := r.client.Get(ctx, types.NamespacedName{Name: entitlement.Status.Offers[i].Name}, &earlier); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, time.Time{}, fmt.Errorf("getting offer %q: %w", entitlement.Status.Offers[i].Name, err)
		}
		for _, sp := range earlier.Spec.ServicePricings {
			if _, ok := dates[validation.SnapshotServiceKey(sp)]; !ok || sp.Spec.ChargeType != billingv1alpha1.ChargeTypeRecurring {
				continue
			}
			if err := add(sp); err != nil {
				return nil, time.Time{}, err
			}
		}
	}
	return out, next, nil
}

// locationReader reads Locations from the API server, or from the client
// when there's no separate one, as in tests.
func (r *BillingAccountReconciler) locationReader() client.Reader {
	if r.live != nil {
		return r.live
	}
	return r.client
}

// accountService is an Offer line's fee as a service, without its place and
// dates.
func accountService(sp billingv1alpha1.ServicePricingSnapshot) billingv1alpha1.BillingAccountService {
	svc := billingv1alpha1.BillingAccountService{
		Key:           validation.SnapshotServiceKey(sp),
		DisplayName:   sp.Spec.DisplayName,
		Description:   sp.Spec.Description,
		ServiceRef:    sp.Spec.ServiceRef,
		ChargeType:    sp.Spec.ChargeType,
		Quantity:      validation.SnapshotQuantity(sp),
		PricingUnit:   sp.Spec.PricingUnit,
		Currency:      sp.Spec.Currency,
		Amount:        sp.Spec.Amount,
		BillingTiming: validation.SnapshotBillingTiming(sp),
	}
	if sp.Discount != nil {
		svc.DiscountPercentage = sp.Discount.Percentage
	}
	if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring {
		svc.Interval = sp.Spec.Interval
	} else {
		svc.ServicePeriod = sp.ServicePeriod.DeepCopy()
	}
	return svc
}

// accountContract summarises the entitlement's contract with the fixed fees
// in its Offer's snapshot, or nil when the entitlement has no contract or
// the Offer isn't published. The Offer is the contract's from when the
// contract is added, so its fees show before it starts. invoiceDay is the
// account's, which a contract billed on the invoice day bills on.
//
// A contract that has stopped keeps its start, billing day and term, and,
// once billing has moved the account onto the Offer it stops to, has no
// fees: the account's Offer is no longer the contract's.
func accountContract(entitlement *billingv1alpha1.BillingEntitlement, offer *billingv1alpha1.Offer,
	invoiceDay int32, now time.Time) *billingv1alpha1.BillingAccountContract {
	if entitlement == nil || entitlement.Spec.Contract == nil || offer == nil {
		return nil
	}

	terms := entitlement.Spec.Contract
	startsAt := terms.StartsAt
	contract := &billingv1alpha1.BillingAccountContract{
		StartsAt:          startsAt,
		BillingDayOfMonth: int32(startsAt.UTC().Day()),
		BillingDay:        billingv1alpha1.ContractBillingDayStartDate,
	}
	if day, ok := validation.ContractSetBillingDay(terms, invoiceDay); ok {
		contract.BillingDayOfMonth = day
		contract.BillingDay = terms.BillingDay
	}
	if state, ok := validation.ContractTermAt(terms, invoiceDay, now); ok {
		contract.Term = accountContractTerm(terms.Term, state)
		// Until billing has moved the account onto the Offer it stops to,
		// it's still billed the contract's fees.
		if state.Phase == billingv1alpha1.ContractTermPhaseStopped && contractMoved(entitlement) {
			return contract
		}
	}
	for _, sp := range offer.Spec.ServicePricings {
		switch sp.Spec.ChargeType {
		case billingv1alpha1.ChargeTypeUsage:
			contract.UsageBilled = true
		case billingv1alpha1.ChargeTypeOneTime, billingv1alpha1.ChargeTypeRecurring:
			fee := billingv1alpha1.BillingAccountContractFee{
				Name:          sp.Name,
				Key:           lineKey(sp),
				Location:      sp.Location,
				DisplayName:   sp.Spec.DisplayName,
				SKU:           sp.Spec.SKU,
				ServiceRef:    sp.Spec.ServiceRef,
				ChargeType:    sp.Spec.ChargeType,
				Amount:        sp.Spec.Amount,
				Quantity:      validation.SnapshotQuantity(sp),
				PricingUnit:   sp.Spec.PricingUnit,
				Currency:      sp.Spec.Currency,
				Interval:      sp.Spec.Interval,
				BillingTiming: validation.SnapshotBillingTiming(sp),
			}
			if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeRecurring && sp.Periods > 0 {
				fee.Periods = sp.Periods
				endsAt := metav1.NewTime(validation.ContractFeeEndsAt(terms, invoiceDay, sp.Spec.Interval, sp.Periods))
				fee.EndsAt = &endsAt
			}
			fee.Description = sp.Spec.Description
			fee.Tax = sp.Spec.Tax.DeepCopy()
			if sp.Spec.ChargeType == billingv1alpha1.ChargeTypeOneTime && sp.ServicePeriod != nil {
				fee.ServicePeriod = sp.ServicePeriod.DeepCopy()
			}
			contract.Fees = append(contract.Fees, fee)
		}
	}
	return contract
}

// accountContractTerm publishes a contract's term and where it is now.
func accountContractTerm(term *billingv1alpha1.ContractTerm, state validation.ContractTermState) *billingv1alpha1.BillingAccountContractTerm {
	atEnd := validation.ContractTermAtEnd(term)
	status := &billingv1alpha1.BillingAccountContractTerm{
		Months:              term.Months,
		AtEnd:               atEnd,
		Phase:               state.Phase,
		CurrentTermStartsAt: metav1.NewTime(state.CurrentTermStartsAt),
		EndsAt:              metav1.NewTime(state.EndsAt),
	}
	if atEnd == billingv1alpha1.ContractTermAtEndRenew {
		status.RenewMonths = validation.ContractRenewMonths(term)
		status.Renewals = state.Renewals
	}
	if !state.RenewalDueAt.IsZero() {
		due := metav1.NewTime(state.RenewalDueAt)
		status.RenewalDueAt = &due
	}
	if !state.StopsAt.IsZero() {
		stopsAt := metav1.NewTime(state.StopsAt)
		status.StopsAt = &stopsAt
	}
	return status
}

// setContractRenewalDueCondition sets ContractRenewalDue from where the
// account's contract is in its term. contract is nil when the account has
// no published contract. An account without a contract with a term has no
// condition.
func setContractRenewalDueCondition(account *billingv1alpha1.BillingAccount, contract *billingv1alpha1.BillingContract,
	state validation.ContractTermState, ok bool, now time.Time) {
	reason, due := validation.ContractRenewalDue(state, ok, now)
	if reason == "" {
		apimeta.RemoveStatusCondition(&account.Status.Conditions, billingv1alpha1.BillingAccountConditionContractRenewalDue)
		return
	}
	cond := metav1.Condition{
		Type:               billingv1alpha1.BillingAccountConditionContractRenewalDue,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: account.Generation,
		Reason:             reason,
	}
	if due {
		cond.Status = metav1.ConditionTrue
	}
	switch reason {
	case billingv1alpha1.ContractRenewalDueReasonStopped:
		cond.Message = fmt.Sprintf("The contract stopped on %s.", formatEventDate(state.EndsAt))
	case billingv1alpha1.ContractRenewalDueReasonMonthToMonth:
		cond.Message = fmt.Sprintf("The contract's term ended on %s, and it carries on month to month", formatEventDate(state.EndsAt))
		if !state.StopsAt.IsZero() {
			cond.Message += fmt.Sprintf(" until it stops on %s", formatEventDate(state.StopsAt))
		}
		cond.Message += "."
	default:
		cond.Message = fmt.Sprintf("The contract's term ends on %s, and %s.",
			formatEventDate(state.EndsAt), contractAtEndPhrase(contract.Term))
	}
	apimeta.SetStatusCondition(&account.Status.Conditions, cond)
}

// contractAtEndPhrase says what happens when term ends, as "it will …".
func contractAtEndPhrase(term *billingv1alpha1.ContractTerm) string {
	switch validation.ContractTermAtEnd(term) {
	case billingv1alpha1.ContractTermAtEndRenew:
		return fmt.Sprintf("it will renew for %d months", validation.ContractRenewMonths(term))
	case billingv1alpha1.ContractTermAtEndStop:
		return "it will stop"
	default:
		return "it will carry on month to month"
	}
}

// reconcilePaymentReadyCondition publishes the active BillingArrangement
// on status.paymentArrangement and sets PaymentReady from it and the
// DefaultPaymentMethodReady condition. It returns the next time any of
// the account's arrangements changes phase, or the zero time.
//
// Active terms take precedence over a card in the reason, since they
// decide how the account is billed.
func (r *BillingAccountReconciler) reconcilePaymentReadyCondition(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
	now time.Time,
) (time.Time, error) {
	var arrList billingv1alpha1.BillingArrangementList
	if err := r.client.List(ctx, &arrList,
		client.InNamespace(account.Namespace),
		client.MatchingFields{ArrangementBillingAccountRefField: account.Name},
	); err != nil {
		return time.Time{}, fmt.Errorf("listing billing arrangements: %w", err)
	}

	contractStop, err := validation.AccountContractStop(ctx, r.client, account.Namespace, account.Name, account)
	if err != nil {
		return time.Time{}, err
	}

	var next time.Time
	for i := range arrList.Items {
		b := nextArrangementBoundary(&arrList.Items[i], contractStop, now)
		if !b.IsZero() && (next.IsZero() || b.Before(next)) {
			next = b
		}
	}

	pending, err := r.pendingApplication(ctx, account)
	if err != nil {
		return time.Time{}, err
	}

	picked := pickArrangements(arrList.Items, account.UID, contractStop, now)
	active := picked.active
	account.Status.PaymentArrangement = nil
	if active != nil {
		start := metav1.NewTime(arrangementStart(active))
		account.Status.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{
			Name:             active.Name,
			Type:             active.Spec.Type,
			StartsAt:         &start,
			EndsAt:           validation.ArrangementEnd(active, contractStop).DeepCopy(),
			EndsWithContract: active.Spec.EndsWithContract,
			Invoice:          active.Spec.Invoice.DeepCopy(),
		}
	}

	cond := metav1.Condition{
		Type:               billingv1alpha1.BillingAccountConditionPaymentReady,
		ObservedGeneration: account.Generation,
	}
	pm := apimeta.FindStatusCondition(account.Status.Conditions, billingv1alpha1.BillingAccountConditionDefaultPaymentMethodReady)

	switch {
	case active != nil:
		cond.Status = metav1.ConditionTrue
		cond.Reason = "InvoiceTerms"
		cond.Message = fmt.Sprintf("Billed by invoice under arrangement %q.", active.Name)
	case pm != nil && pm.Status == metav1.ConditionTrue:
		cond.Status = metav1.ConditionTrue
		cond.Reason = "PaymentMethodReady"
		cond.Message = "Default payment method is active."
	case pm != nil && pm.Status == metav1.ConditionUnknown:
		cond.Status = metav1.ConditionUnknown
		cond.Reason = "Unknown"
		cond.Message = pm.Message
	case picked.nextScheduled != nil:
		cond.Status = metav1.ConditionFalse
		cond.Reason = "ArrangementScheduled"
		cond.Message = fmt.Sprintf("Payment terms under arrangement %q start at %s.",
			picked.nextScheduled.Name, arrangementStart(picked.nextScheduled).UTC().Format(time.RFC3339))
	case pending != nil:
		// Ahead of a failed card or ended terms: the customer has already
		// acted, and the portal shows the review holding page.
		cond.Status = metav1.ConditionFalse
		cond.Reason = "ApplicationPending"
		cond.Message = fmt.Sprintf("Application %q for payment terms is awaiting review.", pending.Name)
	case pm != nil && pm.Reason != "NotConfigured":
		// A default payment method is configured but isn't usable (for
		// example a declined card). Pass its reason through so the
		// customer is told their card failed, not that nothing is set up.
		cond.Status = metav1.ConditionFalse
		cond.Reason = pm.Reason
		cond.Message = pm.Message
	case picked.lastEnded != nil:
		cond.Status = metav1.ConditionFalse
		cond.Reason = "ArrangementEnded"
		cond.Message = fmt.Sprintf("Payment terms under arrangement %q ended at %s. Add a payment method to continue.",
			picked.lastEnded.Name, validation.ArrangementEnd(picked.lastEnded, contractStop).UTC().Format(time.RFC3339))
	default:
		cond.Status = metav1.ConditionFalse
		cond.Reason = "NotConfigured"
		cond.Message = "No active payment method or payment terms."
	}

	apimeta.SetStatusCondition(&account.Status.Conditions, cond)
	return next, nil
}

// pendingApplication returns the account's payment terms application
// that is awaiting review, if any. It reads the phase the application
// controller projects; an application it hasn't reconciled yet counts
// as pending unless it's withdrawn.
func (r *BillingAccountReconciler) pendingApplication(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
) (*billingv1alpha1.BillingArrangementApplication, error) {
	var appList billingv1alpha1.BillingArrangementApplicationList
	if err := r.client.List(ctx, &appList,
		client.InNamespace(account.Namespace),
		client.MatchingFields{ApplicationBillingAccountRefField: account.Name},
	); err != nil {
		return nil, fmt.Errorf("listing billing arrangement applications: %w", err)
	}
	for i := range appList.Items {
		app := &appList.Items[i]
		if !app.DeletionTimestamp.IsZero() || app.Spec.Withdrawn ||
			validation.OwnedByOtherBillingAccount(app, account.UID) {
			continue
		}
		if app.Status.Phase == "" || app.Status.Phase == billingv1alpha1.BillingArrangementApplicationPhasePending {
			return app, nil
		}
	}
	return nil, nil
}

// reconcileInvoicingCondition keeps latestInvoiceRef and the InvoicingReady
// condition in lock-step with the account's Invoice resources. List failures
// bubble up as reconcile errors; an empty invoice set is a healthy
// NoInvoicesYet state, not an error. It returns the name of the invoice that
// makes the account PastDue, if any.
//
// latestInvoiceRef always tracks the most recently created Invoice.
// InvoicingReady ignores Void and empty-phase invoices when choosing which
// invoice drives the condition, so a newer Void cannot hide an older
// PastDue and an invoice without a projected phase does not look Current.
func (r *BillingAccountReconciler) reconcileInvoicingCondition(
	ctx context.Context,
	account *billingv1alpha1.BillingAccount,
) (string, error) {
	var invoiceList billingv1alpha1.InvoiceList
	if err := r.client.List(ctx, &invoiceList,
		client.InNamespace(account.Namespace),
		client.MatchingFields{InvoiceBillingAccountRefField: account.Name},
	); err != nil {
		return "", fmt.Errorf("listing invoices: %w", err)
	}

	cond := metav1.Condition{
		Type:               billingv1alpha1.BillingAccountConditionInvoicingReady,
		ObservedGeneration: account.Generation,
	}

	if len(invoiceList.Items) == 0 {
		account.Status.LatestInvoiceRef = nil
		cond.Status = metav1.ConditionTrue
		cond.Reason = "NoInvoicesYet"
		cond.Message = "No invoices have been created for this billing account."
		apimeta.SetStatusCondition(&account.Status.Conditions, cond)
		return "", nil
	}

	latest := pickLatestInvoice(invoiceList.Items)
	account.Status.LatestInvoiceRef = &billingv1alpha1.LatestInvoiceRef{Name: latest.Name}

	if readiness := pickReadinessInvoice(invoiceList.Items); readiness != nil {
		pastDue := ""
		switch readiness.Status.Phase {
		case billingv1alpha1.InvoicePhasePastDue:
			cond.Status = metav1.ConditionFalse
			cond.Reason = "PastDue"
			cond.Message = fmt.Sprintf("Invoice %q is past due.", readiness.Name)
			pastDue = readiness.Name
		default:
			// Open or Paid.
			cond.Status = metav1.ConditionTrue
			cond.Reason = "Current"
			cond.Message = fmt.Sprintf("Invoice %q is %s.", readiness.Name, readiness.Status.Phase)
		}
		apimeta.SetStatusCondition(&account.Status.Conditions, cond)
		return pastDue, nil
	}

	// No Open/Paid/PastDue invoice: classify remaining resources.
	hasEmptyPhase := false
	hasVoid := false
	for i := range invoiceList.Items {
		switch invoiceList.Items[i].Status.Phase {
		case "":
			hasEmptyPhase = true
		case billingv1alpha1.InvoicePhaseVoid:
			hasVoid = true
		}
	}
	switch {
	case hasEmptyPhase:
		cond.Status = metav1.ConditionUnknown
		cond.Reason = "PhasePending"
		cond.Message = fmt.Sprintf("Invoice %q has not yet reported a payment phase.", latest.Name)
	case hasVoid:
		cond.Status = metav1.ConditionTrue
		cond.Reason = "Current"
		cond.Message = "All invoices for this billing account have been voided."
	default:
		cond.Status = metav1.ConditionUnknown
		cond.Reason = "PhasePending"
		cond.Message = fmt.Sprintf("Invoice %q has not yet reported a payment phase.", latest.Name)
	}

	apimeta.SetStatusCondition(&account.Status.Conditions, cond)
	return "", nil
}

// pickLatestInvoice returns the Invoice with the most recent
// creationTimestamp. Equal timestamps break ties by lexicographically
// greater name so selection is deterministic.
func pickLatestInvoice(invoices []billingv1alpha1.Invoice) *billingv1alpha1.Invoice {
	latest := &invoices[0]
	for i := 1; i < len(invoices); i++ {
		cand := &invoices[i]
		if cand.CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = cand
			continue
		}
		if cand.CreationTimestamp.Equal(&latest.CreationTimestamp) && cand.Name > latest.Name {
			latest = cand
		}
	}
	return latest
}

// pickReadinessInvoice returns the newest Invoice whose phase is Open,
// Paid, or PastDue. Void and empty-phase invoices are skipped.
func pickReadinessInvoice(invoices []billingv1alpha1.Invoice) *billingv1alpha1.Invoice {
	candidates := make([]billingv1alpha1.Invoice, 0, len(invoices))
	for i := range invoices {
		switch invoices[i].Status.Phase {
		case billingv1alpha1.InvoicePhaseOpen,
			billingv1alpha1.InvoicePhasePaid,
			billingv1alpha1.InvoicePhasePastDue:
			candidates = append(candidates, invoices[i])
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return pickLatestInvoice(candidates)
}

// SetupWithManager sets up the controller with the Manager.
func (r *BillingAccountReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.client = mgr.GetClient()
	r.live = mgr.GetAPIReader()
	r.recorder = mgr.GetEventRecorderFor(eventRecorderName) //nolint:staticcheck // SA1019: the events/v1 recorder can't set annotations, which timeline events need.

	return ctrl.NewControllerManagedBy(mgr).
		Named("billingaccount").
		For(&billingv1alpha1.BillingAccount{}).
		Watches(&billingv1alpha1.BillingAccountBinding{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					binding, ok := obj.(*billingv1alpha1.BillingAccountBinding)
					if !ok {
						return nil
					}
					return []reconcile.Request{
						{
							NamespacedName: client.ObjectKey{
								Name:      binding.Spec.BillingAccountRef.Name,
								Namespace: binding.Namespace,
							},
						},
					}
				},
			),
		).
		Watches(&billingv1alpha1.PaymentMethod{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					pm, ok := obj.(*billingv1alpha1.PaymentMethod)
					if !ok {
						return nil
					}
					return []reconcile.Request{{
						NamespacedName: client.ObjectKey{
							Name:      pm.Spec.BillingAccountRef.Name,
							Namespace: pm.Namespace,
						},
					}}
				},
			),
		).
		// Arrangement phase is derived from spec and the clock, and this
		// reconciler requeues itself at each boundary, so the arrangement
		// controller's status writes don't need to trigger it.
		Watches(&billingv1alpha1.BillingArrangement{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					arr, ok := obj.(*billingv1alpha1.BillingArrangement)
					if !ok {
						return nil
					}
					return []reconcile.Request{{
						NamespacedName: client.ObjectKey{
							Name:      arr.Spec.BillingAccountRef.Name,
							Namespace: arr.Namespace,
						},
					}}
				},
			),
			builder.WithPredicates(predicate.GenerationChangedPredicate{}),
		).
		// Status writes matter here: the application controller's phase
		// is what clears ApplicationPending once staff decide.
		Watches(&billingv1alpha1.BillingArrangementApplication{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					app, ok := obj.(*billingv1alpha1.BillingArrangementApplication)
					if !ok {
						return nil
					}
					return []reconcile.Request{{
						NamespacedName: client.ObjectKey{
							Name:      app.Spec.BillingAccountRef.Name,
							Namespace: app.Namespace,
						},
					}}
				},
			),
		).
		// An account's discounts come from the Offer its entitlement
		// references, so a new or repointed entitlement changes them.
		Watches(&billingv1alpha1.BillingEntitlement{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					be, ok := obj.(*billingv1alpha1.BillingEntitlement)
					if !ok {
						return nil
					}
					return []reconcile.Request{{
						NamespacedName: client.ObjectKey{
							Name:      be.Spec.BillingAccountRef.Name,
							Namespace: be.Namespace,
						},
					}}
				},
			),
			builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, invoicingChanged())),
		).
		// Publishing an Offer writes its snapshot, discounts included.
		Watches(&billingv1alpha1.Offer{},
			handler.EnqueueRequestsFromMapFunc(r.mapOfferToBillingAccounts),
			builder.WithPredicates(predicate.GenerationChangedPredicate{}),
		).
		Watches(&billingv1alpha1.Invoice{},
			handler.EnqueueRequestsFromMapFunc(
				func(ctx context.Context, obj client.Object) []reconcile.Request {
					invoice, ok := obj.(*billingv1alpha1.Invoice)
					if !ok {
						return nil
					}
					return []reconcile.Request{{
						NamespacedName: client.ObjectKey{
							Name:      invoice.Spec.BillingAccountRef.Name,
							Namespace: invoice.Namespace,
						},
					}}
				},
			),
		).
		Complete(r)
}

// mapOfferToBillingAccounts enqueues every billing account entitled to the
// Offer.
func (r *BillingAccountReconciler) mapOfferToBillingAccounts(ctx context.Context, obj client.Object) []reconcile.Request {
	offer, ok := obj.(*billingv1alpha1.Offer)
	if !ok {
		return nil
	}
	var list billingv1alpha1.BillingEntitlementList
	if err := r.client.List(ctx, &list,
		client.MatchingFields{BillingEntitlementOfferRefField: offer.Name},
	); err != nil {
		log.FromContext(ctx).Error(err, "listing BillingEntitlements for Offer", "offer", offer.Name)
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: list.Items[i].Namespace,
				Name:      list.Items[i].Spec.BillingAccountRef.Name,
			},
		})
	}
	return reqs
}
