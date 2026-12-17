// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// locationGVK is Milo's Location: a place the platform runs or sells from.
// Billing reads it unstructured, since it only needs its class and not every
// control plane serves it.
var locationGVK = schema.GroupVersionKind{
	Group:   "locations.miloapis.com",
	Version: "v1alpha1",
	Kind:    "Location",
}

// locationCityKey is the topology key with a Location's city.
const locationCityKey = "topology.datum.net/city"

// LocationDisplayName is what customers call a Location: its city, as in
// "Colocation Rack · Dallas", or its name when it doesn't say. Never its
// facility. One that's gone since goes by its name.
func LocationDisplayName(ctx context.Context, c client.Reader, name string) (string, error) {
	loc := &unstructured.Unstructured{}
	loc.SetGroupVersionKind(locationGVK)
	if err := c.Get(ctx, client.ObjectKey{Name: name}, loc); err != nil {
		if apimeta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return name, nil
		}
		return "", fmt.Errorf("reading Location %s: %w", name, err)
	}
	topology, _, _ := unstructured.NestedStringMap(loc.Object, "spec", "topology")
	if city := topology[locationCityKey]; city != "" {
		return city, nil
	}
	return name, nil
}

// AtLocation is an invoice line's name for a product supplied at a place.
func AtLocation(product, place string) string {
	if place == "" {
		return product
	}
	return product + " · " + place
}

// validateSellLocation checks that billing sells from a Location: it's
// declared on the platform control plane, where c reads, and its class is
// one of classes. A customer's own Locations are declared in their project's
// control plane, which billing never reads. It needn't be Ready, which says
// whether it's serving workloads and not whether we sell there.
func validateSellLocation(ctx context.Context, c client.Reader, classes []string, name string, fldPath *field.Path) field.ErrorList {
	loc := &unstructured.Unstructured{}
	loc.SetGroupVersionKind(locationGVK)
	if err := c.Get(ctx, client.ObjectKey{Name: name}, loc); err != nil {
		switch {
		case apimeta.IsNoMatchError(err):
			return field.ErrorList{field.Invalid(fldPath, name, "this control plane has no Locations")}
		case apierrors.IsNotFound(err):
			return field.ErrorList{field.Invalid(fldPath, name, "no Location has this name")}
		}
		return field.ErrorList{field.InternalError(fldPath, fmt.Errorf("reading Location: %w", err))}
	}
	class, _, _ := unstructured.NestedString(loc.Object, "spec", "locationClassRef", "name")
	// A class in another project is capacity someone else operates.
	project, _, _ := unstructured.NestedString(loc.Object, "spec", "locationClassRef", "project")
	if project != "" || !slices.Contains(classes, class) {
		return field.ErrorList{field.Invalid(fldPath, name, fmt.Sprintf(
			"billing doesn't sell from Locations of class %q; it sells from %s", class, strings.Join(classes, ", ")))}
	}
	return nil
}
