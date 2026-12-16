// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

var deleteNow = time.Date(2026, 11, 22, 15, 0, 0, 0, time.UTC)

func deleteTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func deleteTestNamespace(terminating bool) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "org-acme"}}
	if terminating {
		ns.DeletionTimestamp = &metav1.Time{Time: deleteNow}
		ns.Finalizers = []string{"kubernetes"}
	}
	return ns
}

func deletingAccount() *billingv1alpha1.BillingAccount {
	a := staffLineAccount()
	a.DeletionTimestamp = &metav1.Time{Time: deleteNow}
	a.Finalizers = []string{"test"}
	return a
}

func accountOwner(uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: billingv1alpha1.GroupVersion.String(), Kind: "BillingAccount", Name: "acme", UID: types.UID(uid),
	}}
}

func deleteTestEntitlement(startsAt time.Time, term *billingv1alpha1.ContractTerm) *billingv1alpha1.BillingEntitlement {
	return &billingv1alpha1.BillingEntitlement{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-contract", Namespace: "org-acme"},
		Spec: billingv1alpha1.BillingEntitlementSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			OfferRef:          billingv1alpha1.OfferReference{Name: "acme-contract-v1"},
			Contract:          &billingv1alpha1.BillingContract{StartsAt: metav1.NewTime(startsAt), Term: term},
		},
	}
}

func stopTerm(months int32) *billingv1alpha1.ContractTerm {
	return &billingv1alpha1.ContractTerm{
		Months: months, AtEnd: billingv1alpha1.ContractTermAtEndStop,
		OfferAfterRef: &billingv1alpha1.OfferReference{Name: "standard"},
	}
}

func TestValidateBillingEntitlementDelete(t *testing.T) {
	june := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	plain := func() *billingv1alpha1.BillingEntitlement {
		be := deleteTestEntitlement(june, nil)
		be.Spec.Contract = nil
		return be
	}
	running := func() *billingv1alpha1.BillingEntitlement { return deleteTestEntitlement(june, nil) }
	ns, account := deleteTestNamespace(false), staffLineAccount()

	tests := []struct {
		name        string
		entitlement *billingv1alpha1.BillingEntitlement
		objs        []client.Object
		allowed     bool
	}{
		{name: "an entitlement without a contract", entitlement: plain(), objs: []client.Object{ns, account}, allowed: true},
		{name: "a contract that hasn't started", entitlement: deleteTestEntitlement(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil),
			objs: []client.Object{ns, account}, allowed: true},
		{name: "a contract in force", entitlement: running(), objs: []client.Object{ns, account}},
		{name: "a contract in force starting today", entitlement: deleteTestEntitlement(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC), nil),
			objs: []client.Object{ns, account}},
		{name: "a contract month to month after its term",
			entitlement: deleteTestEntitlement(time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), &billingv1alpha1.ContractTerm{Months: 12}),
			objs:        []client.Object{ns, account}},
		{name: "a contract set to stop that hasn't yet", entitlement: deleteTestEntitlement(june, stopTerm(12)), objs: []client.Object{ns, account}},
		{name: "a contract that has stopped", entitlement: deleteTestEntitlement(time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), stopTerm(12)),
			objs: []client.Object{ns, account}, allowed: true},
		{name: "a contract in force whose account is deleting", entitlement: running(), objs: []client.Object{ns, deletingAccount()}, allowed: true},
		{name: "a contract in force whose account is gone", entitlement: running(), objs: []client.Object{ns}, allowed: true},
		{name: "a contract in force in a terminating namespace", entitlement: running(),
			objs: []client.Object{deleteTestNamespace(true), account}, allowed: true},
		{name: "a contract in force already being deleted", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.DeletionTimestamp = &metav1.Time{Time: deleteNow}
			return be
		}(), objs: []client.Object{ns, account}, allowed: true},
		{name: "a contract in force owned by an account that's gone", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.OwnerReferences = accountOwner("old-acme-uid")
			return be
		}(), objs: []client.Object{ns, account}, allowed: true},
		{name: "a contract in force owned by its account", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.OwnerReferences = accountOwner("acme-uid")
			return be
		}(), objs: []client.Object{ns, account}},
		{name: "a contract in force with a second owner gone and its account live", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.OwnerReferences = append(accountOwner("acme-uid"), metav1.OwnerReference{APIVersion: "v1", Kind: "Namespace", Name: "org-gone", UID: "org-gone-uid"})
			return be
		}(), objs: []client.Object{ns, account}},
		{name: "a contract in force owned by a same-named account from another group", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: "other.example.com/v1", Kind: "BillingAccount", Name: "acme", UID: "foreign-uid",
			}}
			return be
		}(), objs: []client.Object{ns, account}},
		{name: "a contract in force owned by another account that's gone", entitlement: func() *billingv1alpha1.BillingEntitlement {
			be := running()
			be.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: billingv1alpha1.GroupVersion.String(), Kind: "BillingAccount", Name: "other", UID: "other-uid",
			}}
			return be
		}(), objs: []client.Object{ns, account}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateBillingEntitlementDelete(context.Background(), deleteTestClient(t, tt.objs...), tt.entitlement, deleteNow)
			if tt.allowed != (len(errs) == 0) {
				t.Fatalf("allowed = %v, want %v (%v)", len(errs) == 0, tt.allowed, errs)
			}
			if !tt.allowed && errs[0].Type != field.ErrorTypeForbidden {
				t.Fatalf("refused with %v, want Forbidden", errs)
			}
		})
	}
}

func TestValidateOfferDelete(t *testing.T) {
	offer := func(stage billingv1alpha1.OfferLaunchStage) *billingv1alpha1.Offer {
		return &billingv1alpha1.Offer{
			ObjectMeta: metav1.ObjectMeta{Name: "acme-contract-v1"},
			Spec:       billingv1alpha1.OfferSpec{LaunchStage: stage},
		}
	}
	published := func() *billingv1alpha1.Offer { return offer(billingv1alpha1.OfferLaunchStageGA) }
	ownedBy := func(owner string) *billingv1alpha1.Offer {
		o := published()
		o.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Namespace", Name: owner, UID: "org-acme-uid"}}
		return o
	}
	user := deleteTestEntitlement(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), nil)
	afterUser := deleteTestEntitlement(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), stopTerm(12))
	afterUser.Spec.OfferRef.Name = "acme-contract-v0"
	afterUser.Spec.Contract.Term.OfferAfterRef.Name = "acme-contract-v1"
	deletingUser := user.DeepCopy()
	deletingUser.DeletionTimestamp = &metav1.Time{Time: deleteNow}
	deletingUser.Finalizers = []string{"test"}
	otherUser := user.DeepCopy()
	otherUser.Spec.OfferRef.Name = "standard"
	pastUser := otherUser.DeepCopy()
	pastUser.Status.Offers = []billingv1alpha1.OfferPeriod{{Name: "acme-contract-v1"}, {Name: "standard"}}
	deletingPastUser := deletingUser.DeepCopy()
	deletingPastUser.Spec.OfferRef.Name = "standard"
	deletingPastUser.Status.Offers = pastUser.Status.Offers
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "org-acme", UID: "org-acme-uid"}}

	tests := []struct {
		name    string
		offer   *billingv1alpha1.Offer
		objs    []client.Object
		allowed bool
	}{
		{name: "a draft offer", offer: offer(billingv1alpha1.OfferLaunchStageDraft), objs: []client.Object{user}, allowed: true},
		{name: "a published offer nothing uses", offer: published(), objs: []client.Object{otherUser}, allowed: true},
		{name: "a published offer an entitlement bills on", offer: published(), objs: []client.Object{user}},
		{name: "a published offer a contract moves onto when it stops", offer: published(), objs: []client.Object{afterUser}},
		{name: "a published offer an entitlement was billed on before", offer: published(), objs: []client.Object{pastUser}},
		{name: "a published offer only a deleting entitlement was billed on", offer: published(), objs: []client.Object{deletingPastUser}, allowed: true},
		{name: "a published offer only a deleting entitlement uses", offer: published(), objs: []client.Object{deletingUser}, allowed: true},
		{name: "a published offer in use whose owner is gone", offer: ownedBy("org-gone"), objs: []client.Object{user}, allowed: true},
		{name: "a published offer in use whose owner is still there", offer: ownedBy("org-acme"), objs: []client.Object{user, ns}},
		{name: "a published offer in use with one owner gone and one still there", offer: func() *billingv1alpha1.Offer {
			o := ownedBy("org-acme")
			o.OwnerReferences = append(o.OwnerReferences, metav1.OwnerReference{APIVersion: "v1", Kind: "Namespace", Name: "org-gone", UID: "org-gone-uid"})
			return o
		}(), objs: []client.Object{user, ns}},
		{name: "a published offer in use with no owners", offer: published(), objs: []client.Object{user, ns}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateOfferDelete(context.Background(), deleteTestClient(t, tt.objs...), tt.offer)
			if tt.allowed != (len(errs) == 0) {
				t.Fatalf("allowed = %v, want %v (%v)", len(errs) == 0, tt.allowed, errs)
			}
			if !tt.allowed && errs[0].Type != field.ErrorTypeForbidden {
				t.Fatalf("refused with %v, want Forbidden", errs)
			}
		})
	}
}

func TestValidateBillingArrangementDelete(t *testing.T) {
	at := func(month time.Month, day int) *metav1.Time {
		t := metav1.NewTime(time.Date(2026, month, day, 0, 0, 0, 0, time.UTC))
		return &t
	}
	active := func() *billingv1alpha1.BillingArrangement {
		arr := invoiceArrangement("acme-terms", at(10, 1), nil)
		arr.OwnerReferences = accountOwner("acme-uid")
		return arr
	}
	withContract := func() *billingv1alpha1.BillingArrangement {
		arr := active()
		arr.Spec.EndsWithContract = true
		return arr
	}
	ns, account := deleteTestNamespace(false), staffLineAccount()
	stopped := deleteTestEntitlement(time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), stopTerm(12))
	stopping := deleteTestEntitlement(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), stopTerm(12))

	tests := []struct {
		name        string
		arrangement *billingv1alpha1.BillingArrangement
		objs        []client.Object
		allowed     bool
	}{
		{name: "terms that haven't started", arrangement: invoiceArrangement("acme-terms", at(12, 1), nil),
			objs: []client.Object{ns, account}, allowed: true},
		{name: "terms in force", arrangement: active(), objs: []client.Object{ns, account}},
		{name: "terms in force with an end date", arrangement: invoiceArrangement("acme-terms", at(10, 1), at(12, 1)),
			objs: []client.Object{ns, account}},
		{name: "terms that have ended", arrangement: invoiceArrangement("acme-terms", at(10, 1), at(11, 1)),
			objs: []client.Object{ns, account}, allowed: true},
		{name: "terms withdrawn before they started", arrangement: invoiceArrangement("acme-terms", at(11, 1), at(10, 1)),
			objs: []client.Object{ns, account}, allowed: true},
		{name: "terms tied to a contract that has stopped", arrangement: withContract(),
			objs: []client.Object{ns, account, stopped}, allowed: true},
		{name: "terms tied to a contract still running", arrangement: withContract(), objs: []client.Object{ns, account, stopping}},
		{name: "terms in force whose account is deleting", arrangement: active(), objs: []client.Object{ns, deletingAccount()}, allowed: true},
		{name: "terms in force whose account is gone", arrangement: active(), objs: []client.Object{ns}, allowed: true},
		{name: "terms in force whose account was replaced", arrangement: func() *billingv1alpha1.BillingArrangement {
			arr := active()
			arr.OwnerReferences = accountOwner("old-acme-uid")
			return arr
		}(), objs: []client.Object{ns, account}, allowed: true},
		{name: "terms in force in a terminating namespace", arrangement: active(),
			objs: []client.Object{deleteTestNamespace(true), account}, allowed: true},
		{name: "terms in force owned by a same-named account from another group", arrangement: func() *billingv1alpha1.BillingArrangement {
			arr := active()
			arr.OwnerReferences = append(arr.OwnerReferences, metav1.OwnerReference{APIVersion: "other.example.com/v1", Kind: "BillingAccount", Name: "acme", UID: "foreign-uid"})
			return arr
		}(), objs: []client.Object{ns, account}},
		{name: "terms in force with a second owner gone and their account live", arrangement: func() *billingv1alpha1.BillingArrangement {
			arr := active()
			arr.OwnerReferences = append(arr.OwnerReferences, metav1.OwnerReference{APIVersion: "v1", Kind: "Namespace", Name: "org-gone", UID: "org-gone-uid"})
			return arr
		}(), objs: []client.Object{ns, account}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateBillingArrangementDelete(context.Background(), deleteTestClient(t, tt.objs...), tt.arrangement, deleteNow)
			if tt.allowed != (len(errs) == 0) {
				t.Fatalf("allowed = %v, want %v (%v)", len(errs) == 0, tt.allowed, errs)
			}
			if !tt.allowed && errs[0].Type != field.ErrorTypeForbidden {
				t.Fatalf("refused with %v, want Forbidden", errs)
			}
		})
	}
}

func TestValidateInvoiceDraftDeleteWithAccount(t *testing.T) {
	sent := func(owners ...metav1.OwnerReference) *billingv1alpha1.InvoiceDraft {
		d := invoiceDraft(billingv1alpha1.InvoiceDraftPhaseSent)
		d.Namespace, d.Spec.BillingAccountRef.Name = "org-acme", "acme"
		d.OwnerReferences = owners
		return d
	}
	current := accountOwner("acme-uid")[0]
	foreign := metav1.OwnerReference{APIVersion: "other.example.com/v1", Kind: "BillingAccount", Name: "acme", UID: "foreign-uid"}
	missing := metav1.OwnerReference{APIVersion: "v1", Kind: "Namespace", Name: "org-gone", UID: "org-gone-uid"}
	otherAccount := accountOwner("other-uid")[0]
	otherAccount.Name = "other"
	ns, account := deleteTestNamespace(false), staffLineAccount()

	tests := []struct {
		name    string
		draft   *billingv1alpha1.InvoiceDraft
		objs    []client.Object
		allowed bool
	}{
		{name: "its account is live", draft: sent(current), objs: []client.Object{ns, account}},
		{name: "its account is deleting", draft: sent(current), objs: []client.Object{ns, deletingAccount()}, allowed: true},
		{name: "its account is gone", draft: sent(current), objs: []client.Object{ns}, allowed: true},
		{name: "its account was replaced", draft: sent(accountOwner("old-acme-uid")...), objs: []client.Object{ns, account}, allowed: true},
		{name: "its namespace is terminating", draft: sent(current), objs: []client.Object{deleteTestNamespace(true), account}, allowed: true},
		{name: "a same-named account from another group owns it too", draft: sent(current, foreign), objs: []client.Object{ns, account}},
		{name: "another account that's gone owns it too", draft: sent(current, otherAccount), objs: []client.Object{ns, account}},
		{name: "a second owner is gone", draft: sent(current, missing), objs: []client.Object{ns, account}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateInvoiceDraftDelete(context.Background(), deleteTestClient(t, tt.objs...), tt.draft)
			if tt.allowed != (len(errs) == 0) {
				t.Fatalf("allowed = %v, want %v (%v)", len(errs) == 0, tt.allowed, errs)
			}
			if !tt.allowed && errs[0].Type != field.ErrorTypeForbidden {
				t.Fatalf("refused with %v, want Forbidden", errs)
			}
		})
	}
}
