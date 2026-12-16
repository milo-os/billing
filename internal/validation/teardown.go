// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func DeletedWithParent(ctx context.Context, c client.Reader, obj client.Object, accountName string) (bool, error) {
	if !obj.GetDeletionTimestamp().IsZero() {
		return true, nil
	}
	if c == nil {
		return false, nil
	}
	if obj.GetNamespace() != "" {
		var ns corev1.Namespace
		if err := c.Get(ctx, client.ObjectKey{Name: obj.GetNamespace()}, &ns); err == nil && !ns.DeletionTimestamp.IsZero() {
			return true, nil
		}
	}
	if accountName != "" {
		return accountGone(ctx, c, obj, accountName)
	}
	return noLiveOwner(ctx, c, obj)
}

func accountGone(ctx context.Context, c client.Reader, obj client.Object, accountName string) (bool, error) {
	var account billingv1alpha1.BillingAccount
	err := c.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: accountName}, &account)
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading billing account %q: %w", accountName, err)
	case !account.DeletionTimestamp.IsZero():
		return true, nil
	}
	for _, ref := range obj.GetOwnerReferences() {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil || gv.Group != billingv1alpha1.GroupVersion.Group {
			continue
		}
		if ref.Kind == "BillingAccount" && ref.Name == accountName && ref.UID != "" && ref.UID != account.UID {
			return true, nil
		}
	}
	return false, nil
}

func noLiveOwner(ctx context.Context, c client.Reader, obj client.Object) (bool, error) {
	refs := obj.GetOwnerReferences()
	if len(refs) == 0 {
		return false, nil
	}
	for _, ref := range refs {
		gone, err := ownerGone(ctx, c, obj.GetNamespace(), ref)
		if err != nil || !gone {
			return false, err
		}
	}
	return true, nil
}

func ownerGone(ctx context.Context, c client.Reader, namespace string, ref metav1.OwnerReference) (bool, error) {
	owner := &metav1.PartialObjectMetadata{}
	owner.SetGroupVersionKind(schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind))
	err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, owner)
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading owner %s %q: %w", ref.Kind, ref.Name, err)
	}
	return owner.UID != ref.UID || !owner.DeletionTimestamp.IsZero(), nil
}
