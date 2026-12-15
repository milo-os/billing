// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"k8s.io/apimachinery/pkg/util/validation/field"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// ValidatePriceList checks what the CRD's markers can't: an item's name is
// unique across every section, not only its own, and a price isn't both
// shown by an item and hidden from the page.
func ValidatePriceList(pl *billingv1alpha1.PriceList) field.ErrorList {
	var errs field.ErrorList
	specPath := field.NewPath("spec")

	hidden := map[billingv1alpha1.PriceListPriceSelector]bool{}
	for _, sel := range pl.Spec.HiddenPrices {
		hidden[sel] = true
	}

	itemAt := map[string]*field.Path{}
	for i, section := range pl.Spec.Sections {
		sectionPath := specPath.Child("sections").Index(i)
		for j, item := range section.Items {
			itemPath := sectionPath.Child("items").Index(j)
			if first, ok := itemAt[item.Name]; ok {
				errs = append(errs, field.Duplicate(itemPath.Child("name"), item.Name+" (also at "+first.String()+")"))
			} else {
				itemAt[item.Name] = itemPath
			}
			if item.Price != nil && hidden[item.Price.PriceListPriceSelector] {
				errs = append(errs, field.Invalid(itemPath.Child("price"), item.Price.PriceListPriceSelector,
					"this price is in spec.hiddenPrices; an item can't show a price that's hidden from the page"))
			}
		}
	}
	return errs
}
