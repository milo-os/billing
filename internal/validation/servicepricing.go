// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// serviceListGVK is the services.miloapis.com Service list. Billing reads it
// unstructured because service-catalog, which owns the type, imports billing.
var serviceListGVK = schema.GroupVersionKind{
	Group:   "services.miloapis.com",
	Version: "v1alpha1",
	Kind:    "ServiceList",
}

// ValidateServicePricingCreate validates a ServicePricing on creation. A
// Usage pricing is checked against the MeterDefinition it selects; a
// OneTime or Recurring pricing against the Service it names, if it names
// one, and the Locations it's sold at, whose class must be one of
// locationClasses. Either is checked against its list pricing when it has
// basedOn.
func ValidateServicePricingCreate(
	ctx context.Context,
	c client.Client,
	sp *billingv1alpha1.ServicePricing,
	locationClasses []string,
) field.ErrorList {
	fldPath := field.NewPath("spec")
	if allErrs := validateServicePricingSpec(&sp.Spec, fldPath); len(allErrs) > 0 {
		return allErrs
	}

	var allErrs field.ErrorList
	switch {
	case sp.Spec.ChargeType == billingv1alpha1.ChargeTypeUsage:
		allErrs = validateServicePricingMeter(ctx, c, &sp.Spec, fldPath)
	case sp.Spec.ServiceRef != "":
		allErrs = validateServicePricingService(ctx, c, &sp.Spec, fldPath)
	}
	for i, loc := range sp.Spec.Locations {
		allErrs = append(allErrs, validateSellLocation(ctx, c, locationClasses, loc.Name, fldPath.Child("locations").Index(i).Child("name"))...)
	}
	if sp.Spec.BasedOn != "" {
		allErrs = append(allErrs, validateServicePricingBasedOn(ctx, c, sp, fldPath)...)
	}
	return allErrs
}

// validateServicePricingBasedOn checks a customer's pricing against the
// list pricing its basedOn names: a pricing of the same chargeType in the
// same namespace, not itself based on another, that this one matches in
// everything but its price.
func validateServicePricingBasedOn(
	ctx context.Context,
	c client.Client,
	sp *billingv1alpha1.ServicePricing,
	fldPath *field.Path,
) field.ErrorList {
	basedOnPath := fldPath.Child("basedOn")

	var list billingv1alpha1.ServicePricing
	key := client.ObjectKey{Namespace: sp.Namespace, Name: sp.Spec.BasedOn}
	if err := c.Get(ctx, key, &list); err != nil {
		if apierrors.IsNotFound(err) {
			return field.ErrorList{field.Invalid(basedOnPath, sp.Spec.BasedOn,
				fmt.Sprintf("no ServicePricing %q in namespace %q", sp.Spec.BasedOn, sp.Namespace))}
		}
		return field.ErrorList{field.InternalError(basedOnPath, fmt.Errorf("reading ServicePricing: %w", err))}
	}
	return validateBasedOnSpec(&sp.Spec, &list.Spec, fldPath)
}

// validateBasedOnSpec checks that spec differs from its list pricing only
// in its price: rate amounts for Usage, the amount (and displayName) for a
// OneTime or Recurring fee.
func validateBasedOnSpec(spec, list *billingv1alpha1.ServicePricingSpec, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	basedOnPath := fldPath.Child("basedOn")

	if list.ChargeType != spec.ChargeType {
		return append(allErrs, field.Invalid(basedOnPath, spec.BasedOn,
			fmt.Sprintf("must name a %s pricing, not a %s one", spec.ChargeType, list.ChargeType)))
	}
	if list.BasedOn != "" {
		return append(allErrs, field.Invalid(basedOnPath, spec.BasedOn,
			fmt.Sprintf("must name a list pricing; it is itself based on %q", list.BasedOn)))
	}

	same := func(name, got, want string) {
		if got != want {
			allErrs = append(allErrs, field.Invalid(fldPath.Child(name), got,
				fmt.Sprintf("must match %s of the pricing it's based on (%q)", name, want)))
		}
	}
	same("serviceRef", spec.ServiceRef, list.ServiceRef)
	same("pricingUnit", spec.PricingUnit, list.PricingUnit)
	same("currency", spec.Currency, list.Currency)
	same("sku", spec.SKU, list.SKU)
	if taxCode(spec.Tax) != taxCode(list.Tax) || spec.Tax.IsTaxable() != list.Tax.IsTaxable() || spec.Tax.AtFacility() != list.Tax.AtFacility() {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("tax"), spec.Tax,
			"must match tax of the pricing it's based on"))
	}
	if spec.ChargeType != billingv1alpha1.ChargeTypeUsage {
		same("trigger", string(spec.Trigger), string(list.Trigger))
		same("interval", string(spec.Interval), string(list.Interval))
		same("locations", locationNames(spec.Locations), locationNames(list.Locations))
		return allErrs
	}
	same("metric", spec.Metric, list.Metric)
	if !apiequality.Semantic.DeepEqual(spec.UnitConversion, list.UnitConversion) {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("unitConversion"), spec.UnitConversion,
			"must match unitConversion of the pricing it's based on"))
	}

	ratesPath := fldPath.Child("rates")
	if len(spec.Rates) != len(list.Rates) {
		return append(allErrs, field.Invalid(ratesPath, len(spec.Rates),
			fmt.Sprintf("must have the same %d rates as the pricing it's based on", len(list.Rates))))
	}
	for i := range spec.Rates {
		got, want := spec.Rates[i], list.Rates[i]
		ratePath := ratesPath.Index(i)
		if !apiequality.Semantic.DeepEqual(got.Match, want.Match) {
			allErrs = append(allErrs, field.Invalid(ratePath.Child("match"), got.Match,
				"must match the same dimension value, in the same order, as the pricing it's based on"))
		}
		if (got.Flat != "") != (want.Flat != "") || len(got.Tiered) != len(want.Tiered) {
			allErrs = append(allErrs, field.Invalid(ratePath, got,
				"must be flat or tiered, with the same number of bands, as the pricing it's based on"))
			continue
		}
		for j := range got.Tiered {
			if got.Tiered[j].UpTo != want.Tiered[j].UpTo {
				allErrs = append(allErrs, field.Invalid(ratePath.Child("tiered").Index(j).Child("upTo"),
					got.Tiered[j].UpTo,
					fmt.Sprintf("must match the tier bound of the pricing it's based on (%q)", want.Tiered[j].UpTo)))
			}
		}
	}
	return allErrs
}

// locationNames lists the places a fee is sold at, in name order.
func locationNames(locations []billingv1alpha1.PricingLocation) string {
	names := make([]string, 0, len(locations))
	for _, l := range locations {
		names = append(names, l.Name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// ValidateServicePricingUpdate validates a ServicePricing on update. A new
// price is a new ServicePricing, so a pricing's name always means one price
// to the Offers that snapshot it. The one change a spec takes is more
// Locations for a fee that lists them: the new ones are checked as they are
// on create, and a customer's own price can only add its list pricing's.
func ValidateServicePricingUpdate(
	ctx context.Context,
	c client.Client,
	oldSP, newSP *billingv1alpha1.ServicePricing,
	locationClasses []string,
) field.ErrorList {
	if apiequality.Semantic.DeepEqual(oldSP.Spec, newSP.Spec) {
		return nil
	}
	fldPath := field.NewPath("spec")
	locationsPath := fldPath.Child("locations")

	samePlaces := newSP.Spec.DeepCopy()
	samePlaces.Locations = oldSP.Spec.Locations
	if !apiequality.Semantic.DeepEqual(oldSP.Spec, *samePlaces) {
		return field.ErrorList{field.Forbidden(fldPath,
			"only locations can be added to a ServicePricing; create a new one for a new price")}
	}
	if len(oldSP.Spec.Locations) == 0 {
		return field.ErrorList{field.Forbidden(locationsPath,
			"a ServicePricing created without locations can't be given any; create a new one")}
	}
	for _, l := range oldSP.Spec.Locations {
		if !slices.Contains(newSP.Spec.Locations, l) {
			return field.ErrorList{field.Forbidden(locationsPath,
				fmt.Sprintf("%s can't be removed or changed; locations can only be added", l.Name))}
		}
	}

	var list billingv1alpha1.ServicePricing
	if newSP.Spec.BasedOn != "" {
		key := client.ObjectKey{Namespace: newSP.Namespace, Name: newSP.Spec.BasedOn}
		if err := c.Get(ctx, key, &list); err != nil {
			return field.ErrorList{field.InternalError(fldPath.Child("basedOn"), fmt.Errorf("reading ServicePricing: %w", err))}
		}
	}
	var allErrs field.ErrorList
	for i, l := range newSP.Spec.Locations {
		if slices.Contains(oldSP.Spec.Locations, l) {
			continue
		}
		path := locationsPath.Index(i).Child("name")
		if newSP.Spec.BasedOn != "" && !slices.Contains(list.Spec.Locations, l) {
			allErrs = append(allErrs, field.Invalid(path, l.Name, fmt.Sprintf(
				"%s, which this pricing is based on, isn't sold there; it's sold at %s", list.Name, locationNames(list.Spec.Locations))))
			continue
		}
		allErrs = append(allErrs, validateSellLocation(ctx, c, locationClasses, l.Name, path)...)
	}
	return allErrs
}

// validateServicePricingMeter checks a Usage pricing against the
// MeterDefinition whose spec.meterName is its metric: the meter exists and
// isn't Retired, every rate matches a dimension the meter declares, and
// serviceRef names the service that owns the meter.
func validateServicePricingMeter(
	ctx context.Context,
	c client.Client,
	spec *billingv1alpha1.ServicePricingSpec,
	fldPath *field.Path,
) field.ErrorList {
	var allErrs field.ErrorList
	metricPath := fldPath.Child("metric")

	var meters billingv1alpha1.MeterDefinitionList
	if err := c.List(ctx, &meters); err != nil {
		return append(allErrs, field.InternalError(metricPath, fmt.Errorf("listing MeterDefinitions: %w", err)))
	}
	idx := slices.IndexFunc(meters.Items, func(md billingv1alpha1.MeterDefinition) bool {
		return md.Spec.MeterName == spec.Metric
	})
	if idx < 0 {
		return append(allErrs, field.Invalid(
			metricPath,
			spec.Metric,
			"no MeterDefinition has this meterName",
		))
	}
	meter := &meters.Items[idx]

	if meter.Spec.Phase == billingv1alpha1.PhaseRetired {
		allErrs = append(allErrs, field.Invalid(
			metricPath,
			spec.Metric,
			fmt.Sprintf("MeterDefinition %q is Retired and no longer accepts usage", meter.Name),
		))
	}

	declared := meter.Spec.Measurement.Dimensions
	for i, rate := range spec.Rates {
		if rate.Match == nil {
			continue
		}
		dim := rate.Match.Dimension
		if dim == billingv1alpha1.SystemDimensionProjectName || slices.Contains(declared, dim) {
			continue
		}
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("rates").Index(i).Child("match", "dimension"),
			dim,
			fmt.Sprintf("meter %q doesn't declare this dimension (declared: %v)", spec.Metric, declared),
		))
	}

	owner, ok := meter.Labels[billingv1alpha1.MeterServiceLabel]
	switch {
	case !ok:
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("serviceRef"),
			spec.ServiceRef,
			fmt.Sprintf("MeterDefinition %q has no %s label, so its service can't be confirmed",
				meter.Name, billingv1alpha1.MeterServiceLabel),
		))
	case owner != spec.ServiceRef:
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("serviceRef"),
			spec.ServiceRef,
			fmt.Sprintf("meter %q belongs to service %q", spec.Metric, owner),
		))
	}

	return allErrs
}

// validateServicePricingService checks that a fee's serviceRef names a
// Service by its spec.serviceName.
func validateServicePricingService(
	ctx context.Context,
	c client.Client,
	spec *billingv1alpha1.ServicePricingSpec,
	fldPath *field.Path,
) field.ErrorList {
	var allErrs field.ErrorList
	refPath := fldPath.Child("serviceRef")

	services := &unstructured.UnstructuredList{}
	services.SetGroupVersionKind(serviceListGVK)
	if err := c.List(ctx, services); err != nil {
		return append(allErrs, field.InternalError(refPath, fmt.Errorf("listing Services: %w", err)))
	}
	for _, svc := range services.Items {
		name, _, _ := unstructured.NestedString(svc.Object, "spec", "serviceName")
		if name == spec.ServiceRef {
			return allErrs
		}
	}
	return append(allErrs, field.Invalid(refPath, spec.ServiceRef, "no Service has this serviceName"))
}

func validateServicePricingSpec(spec *billingv1alpha1.ServicePricingSpec, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList

	if spec.Currency != "" && spec.Currency != "USD" {
		allErrs = append(allErrs, field.Invalid(
			fldPath.Child("currency"),
			spec.Currency,
			"currency must be USD",
		))
	}

	if spec.Tax.AtFacility() {
		path := fldPath.Child("tax", "location")
		switch {
		case spec.ChargeType == billingv1alpha1.ChargeTypeUsage:
			allErrs = append(allErrs, field.Invalid(path, spec.Tax.Location,
				"only a OneTime or Recurring fee can be taxed at its facility; usage doesn't say where it was"))
		case len(spec.Locations) == 0:
			allErrs = append(allErrs, field.Required(fldPath.Child("locations"),
				"a fee taxed at its facility has to list where it's sold"))
		}
	}
	switch spec.ChargeType {
	case billingv1alpha1.ChargeTypeUsage:
		if spec.ServiceRef == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("serviceRef"), "serviceRef is required when chargeType is Usage"))
		}
		if spec.Metric == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("metric"), "metric is required when chargeType is Usage"))
		}
		if spec.PricingUnit == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("pricingUnit"), "pricingUnit is required when chargeType is Usage"))
		}
		if len(spec.Rates) == 0 {
			allErrs = append(allErrs, field.Required(fldPath.Child("rates"), "rates is required when chargeType is Usage"))
		}
		allErrs = append(allErrs, validatePricingRates(spec.Rates, fldPath.Child("rates"))...)
		if len(spec.Locations) > 0 {
			allErrs = append(allErrs, field.Forbidden(fldPath.Child("locations"),
				"only a OneTime or Recurring fee lists where it's sold; usage is priced by its meter's dimensions"))
		}
	case billingv1alpha1.ChargeTypeOneTime:
		if spec.Amount == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("amount"), "amount is required when chargeType is OneTime"))
		}
		if spec.Trigger == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("trigger"), "trigger is required when chargeType is OneTime"))
		}
	case billingv1alpha1.ChargeTypeRecurring:
		if spec.Amount == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("amount"), "amount is required when chargeType is Recurring"))
		}
		if spec.Interval == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("interval"), "interval is required when chargeType is Recurring"))
		}
	case "":
		allErrs = append(allErrs, field.Required(fldPath.Child("chargeType"), "chargeType is required"))
	default:
		allErrs = append(allErrs, field.NotSupported(
			fldPath.Child("chargeType"),
			spec.ChargeType,
			[]string{
				string(billingv1alpha1.ChargeTypeUsage),
				string(billingv1alpha1.ChargeTypeOneTime),
				string(billingv1alpha1.ChargeTypeRecurring),
			},
		))
	}

	return allErrs
}

func validatePricingRates(rates []billingv1alpha1.PricingRate, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	for i := range rates {
		allErrs = append(allErrs, validatePricingRate(&rates[i], fldPath.Index(i))...)
	}
	allErrs = append(allErrs, validatePricingRateMatches(rates, fldPath)...)
	return allErrs
}

// validatePricingRateMatches requires that matched rates share one
// dimension and match distinct values, and that at most one rate is an
// unmatched catch-all, so every usage record resolves to exactly one rate.
func validatePricingRateMatches(rates []billingv1alpha1.PricingRate, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList

	dimension := ""
	values := make(map[string]int, len(rates))
	catchAll := -1
	for i, rate := range rates {
		ratePath := fldPath.Index(i)
		if rate.Match == nil {
			if catchAll >= 0 {
				allErrs = append(allErrs, field.Required(
					ratePath.Child("match"),
					fmt.Sprintf("only one rate may omit match; rates[%d] already does", catchAll),
				))
				continue
			}
			catchAll = i
			continue
		}

		matchPath := ratePath.Child("match")
		if dimension == "" {
			dimension = rate.Match.Dimension
		} else if rate.Match.Dimension != dimension {
			allErrs = append(allErrs, field.Invalid(
				matchPath.Child("dimension"),
				rate.Match.Dimension,
				fmt.Sprintf("all rates must match the same dimension (%q)", dimension),
			))
			continue
		}

		if prev, ok := values[rate.Match.Value]; ok {
			allErrs = append(allErrs, field.Invalid(
				matchPath.Child("value"),
				rate.Match.Value,
				fmt.Sprintf("value is already matched by rates[%d]", prev),
			))
			continue
		}
		values[rate.Match.Value] = i
	}

	return allErrs
}

// validatePricingRate enforces exactly one of flat or tiered, and tier band shape.
func validatePricingRate(rate *billingv1alpha1.PricingRate, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList

	hasFlat := rate.Flat != ""
	hasTiered := len(rate.Tiered) > 0

	switch {
	case hasFlat && hasTiered:
		allErrs = append(allErrs, field.Invalid(
			fldPath,
			rate,
			"exactly one of flat or tiered must be set",
		))
	case !hasFlat && !hasTiered:
		allErrs = append(allErrs, field.Required(
			fldPath,
			"exactly one of flat or tiered must be set",
		))
	case hasTiered:
		allErrs = append(allErrs, validatePricingTiers(rate.Tiered, fldPath.Child("tiered"))...)
	}

	return allErrs
}

// validatePricingTiers requires upTo on every band except the last, which may omit it.
func validatePricingTiers(tiers []billingv1alpha1.PricingTierBand, fldPath *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	if len(tiers) == 0 {
		allErrs = append(allErrs, field.Required(fldPath, "tiered must contain at least one band"))
		return allErrs
	}

	last := len(tiers) - 1
	for i, band := range tiers {
		bandPath := fldPath.Index(i)
		if band.Rate == "" {
			allErrs = append(allErrs, field.Required(bandPath.Child("rate"), "rate is required"))
		}
		if i != last && band.UpTo == "" {
			allErrs = append(allErrs, field.Required(
				bandPath.Child("upTo"),
				fmt.Sprintf("upTo is required on all but the last tiered band (index %d)", i),
			))
		}
	}

	return allErrs
}

// taxCode is a pricing tax's code, or "" when it has none.
func taxCode(t *billingv1alpha1.PricingTax) string {
	if t == nil {
		return ""
	}
	return t.Code
}
