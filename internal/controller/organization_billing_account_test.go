// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
)

func creatorOrg(mutate ...func(*resourcemanagerv1alpha1.Organization)) *resourcemanagerv1alpha1.Organization {
	o := &resourcemanagerv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{
			Name:        binderOrg,
			Annotations: map[string]string{displayNameAnnotation: "Acme Corp"},
		},
		Spec: resourcemanagerv1alpha1.OrganizationSpec{
			ContactInfo: &resourcemanagerv1alpha1.OrganizationContactInfo{
				Email:        "billing@example.com",
				Name:         "Pat Example",
				BusinessName: "Acme Ltd",
				Address: &resourcemanagerv1alpha1.OrganizationAddress{
					Country:    "GB",
					Line1:      "1 High Street",
					Line2:      "Floor 2",
					City:       "London",
					Region:     "Greater London",
					PostalCode: "N1 1AA",
				},
			},
		},
	}
	for _, m := range mutate {
		m(o)
	}
	return o
}

func newCreator(t *testing.T, dryRun bool, funcs *interceptor.Funcs, objs ...client.Object) (*OrganizationBillingAccountReconciler, client.Client) {
	t.Helper()
	b := fake.NewClientBuilder().
		WithScheme(binderScheme(t)).
		WithObjects(objs...)
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	c := b.Build()
	return &OrganizationBillingAccountReconciler{DryRun: dryRun, client: c, reader: c}, c
}

func reconcileOrg(r *OrganizationBillingAccountReconciler) error {
	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: client.ObjectKey{Name: binderOrg}})
	return err
}

func orgAccounts(t *testing.T, c client.Client) []billingv1alpha1.BillingAccount {
	t.Helper()
	var list billingv1alpha1.BillingAccountList
	must(t, c.List(context.Background(), &list, client.InNamespace(binderNamespace)))
	return list.Items
}

func TestOrganizationBillingAccountReconciler(t *testing.T) {
	t.Run("creates the account from the organization's contact details", func(t *testing.T) {
		r, c := newCreator(t, false, nil, creatorOrg())
		must(t, reconcileOrg(r))

		got := orgAccounts(t, c)
		if len(got) != 1 {
			t.Fatalf("accounts = %d, want 1", len(got))
		}
		a := got[0]
		if a.Name != binderOrg || a.Namespace != binderNamespace {
			t.Errorf("account %s/%s, want %s/%s", a.Namespace, a.Name, binderNamespace, binderOrg)
		}
		wantAnnotations := map[string]string{AutoCreatedAnnotation: "true", displayNameAnnotation: "Acme Corp"}
		if diff := cmp.Diff(wantAnnotations, a.Annotations); diff != "" {
			t.Errorf("annotations (-want +got):\n%s", diff)
		}
		want := billingv1alpha1.BillingAccountSpec{
			CurrencyCode:          "USD",
			DefaultForNewProjects: true,
			ContactInfo: &billingv1alpha1.BillingContactInfo{
				Email:         "billing@example.com",
				Name:          "Pat Example",
				BusinessName:  "Acme Ltd",
				InvoiceEmails: []string{"billing@example.com"},
				Address: &billingv1alpha1.BillingAddress{
					Country:    "GB",
					Line1:      "1 High Street",
					Line2:      "Floor 2",
					City:       "London",
					Region:     "Greater London",
					PostalCode: "N1 1AA",
				},
			},
		}
		if diff := cmp.Diff(want, a.Spec); diff != "" {
			t.Errorf("spec (-want +got):\n%s", diff)
		}

		// Reconciling again changes nothing.
		must(t, reconcileOrg(r))
		if n := len(orgAccounts(t, c)); n != 1 {
			t.Errorf("accounts after a second reconcile = %d, want 1", n)
		}
	})

	t.Run("leaves out what the organization doesn't have", func(t *testing.T) {
		r, c := newCreator(t, false, nil, creatorOrg(func(o *resourcemanagerv1alpha1.Organization) {
			o.Annotations = nil
			o.Spec.ContactInfo.BusinessName = ""
			o.Spec.ContactInfo.Address = nil
		}))
		must(t, reconcileOrg(r))
		got := orgAccounts(t, c)
		if len(got) != 1 {
			t.Fatalf("accounts = %d, want 1", len(got))
		}
		if _, ok := got[0].Annotations[displayNameAnnotation]; ok {
			t.Errorf("annotations = %v, want no display name", got[0].Annotations)
		}
		if info := got[0].Spec.ContactInfo; info.Address != nil || info.BusinessName != "" {
			t.Errorf("contact info = %+v, want no address or business name", info)
		}
	})

	t.Run("doesn't change an account it created earlier", func(t *testing.T) {
		org := creatorOrg()
		r, c := newCreator(t, false, nil, org)
		must(t, reconcileOrg(r))

		org.Spec.ContactInfo.Email = "new@example.com"
		must(t, c.Update(context.Background(), org))
		must(t, reconcileOrg(r))
		if got := orgAccounts(t, c); len(got) != 1 || got[0].Spec.ContactInfo.Email != "billing@example.com" {
			t.Errorf("accounts = %+v, want the original one unchanged", got)
		}
	})

	t.Run("skips an organization that opts out", func(t *testing.T) {
		r, c := newCreator(t, false, nil, creatorOrg(func(o *resourcemanagerv1alpha1.Organization) {
			o.Annotations[OrganizationAutoCreateAnnotation] = "false"
		}))
		must(t, reconcileOrg(r))
		if n := len(orgAccounts(t, c)); n != 0 {
			t.Errorf("accounts = %d, want none", n)
		}
	})

	t.Run("skips an organization that has an account under another name", func(t *testing.T) {
		existing := binderAccount("ba-acme-x7k2p", billingv1alpha1.BillingAccountPhaseProvisioning, false)
		r, c := newCreator(t, false, nil, creatorOrg(), existing)
		must(t, reconcileOrg(r))
		if got := orgAccounts(t, c); len(got) != 1 || got[0].Name != existing.Name {
			t.Errorf("accounts = %+v, want only %s", got, existing.Name)
		}
	})

	t.Run("waits for complete contact details", func(t *testing.T) {
		for name, mutate := range map[string]func(*resourcemanagerv1alpha1.Organization){
			"none":     func(o *resourcemanagerv1alpha1.Organization) { o.Spec.ContactInfo = nil },
			"no email": func(o *resourcemanagerv1alpha1.Organization) { o.Spec.ContactInfo.Email = "" },
			"no name":  func(o *resourcemanagerv1alpha1.Organization) { o.Spec.ContactInfo.Name = "" },
		} {
			t.Run(name, func(t *testing.T) {
				r, c := newCreator(t, false, nil, creatorOrg(mutate))
				must(t, reconcileOrg(r))
				if n := len(orgAccounts(t, c)); n != 0 {
					t.Errorf("accounts = %d, want none", n)
				}
			})
		}
	})

	t.Run("skips a deleted or deleting organization", func(t *testing.T) {
		r, _ := newCreator(t, false, nil)
		must(t, reconcileOrg(r))

		now := metav1.Now()
		r, c := newCreator(t, false, nil, creatorOrg(func(o *resourcemanagerv1alpha1.Organization) {
			o.DeletionTimestamp = &now
			o.Finalizers = []string{"test"}
		}))
		must(t, reconcileOrg(r))
		if n := len(orgAccounts(t, c)); n != 0 {
			t.Errorf("accounts = %d, want none", n)
		}
	})

	t.Run("treats an account a client just created under its name as success", func(t *testing.T) {
		funcs := &interceptor.Funcs{
			Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return apierrors.NewAlreadyExists(schema.GroupResource{Group: billingv1alpha1.GroupVersion.Group, Resource: "billingaccounts"}, binderOrg)
			},
		}
		r, _ := newCreator(t, false, funcs, creatorOrg())
		if err := reconcileOrg(r); err != nil {
			t.Errorf("Reconcile = %v, want success", err)
		}
	})

	t.Run("returns a failed create so it's retried", func(t *testing.T) {
		funcs := &interceptor.Funcs{
			Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return apierrors.NewServiceUnavailable("webhook unavailable")
			},
		}
		r, _ := newCreator(t, false, funcs, creatorOrg())
		if err := reconcileOrg(r); err == nil {
			t.Error("Reconcile succeeded, want the create's error")
		}
	})

	t.Run("returns a failed account list so it's retried", func(t *testing.T) {
		funcs := &interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errors.New("api server unavailable")
			},
		}
		r, _ := newCreator(t, false, funcs, creatorOrg())
		if err := reconcileOrg(r); err == nil {
			t.Error("Reconcile succeeded, want the list's error")
		}
	})

	t.Run("doesn't retry contact details billing refuses", func(t *testing.T) {
		funcs := &interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				return apierrors.NewInvalid(billingv1alpha1.GroupVersion.WithKind("BillingAccount").GroupKind(), obj.GetName(),
					field.ErrorList{field.Invalid(field.NewPath("spec", "contactInfo", "email"), "x", "must be a valid email address")})
			},
		}
		r, _ := newCreator(t, false, funcs, creatorOrg())
		if err := reconcileOrg(r); err != nil {
			t.Errorf("Reconcile = %v, want no retry", err)
		}
	})

	t.Run("dry run creates nothing", func(t *testing.T) {
		r, c := newCreator(t, true, nil, creatorOrg())
		must(t, reconcileOrg(r))
		if n := len(orgAccounts(t, c)); n != 0 {
			t.Errorf("accounts = %d, want none", n)
		}
	})
}
