// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"strings"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func TestValidatePricingRateXOR(t *testing.T) {
	fldPath := field.NewPath("spec", "rates").Index(0)

	tests := []struct {
		name     string
		rate     billingv1alpha1.PricingRate
		wantErrs int
	}{
		{
			name: "flat only ok",
			rate: billingv1alpha1.PricingRate{
				Flat: "0.05",
			},
			wantErrs: 0,
		},
		{
			name: "tiered only ok",
			rate: billingv1alpha1.PricingRate{
				Tiered: []billingv1alpha1.PricingTierBand{
					{UpTo: "100", Rate: "0.10"},
					{Rate: "0.05"},
				},
			},
			wantErrs: 0,
		},
		{
			name:     "neither flat nor tiered errors",
			rate:     billingv1alpha1.PricingRate{},
			wantErrs: 1,
		},
		{
			name: "both flat and tiered errors",
			rate: billingv1alpha1.PricingRate{
				Flat: "0.05",
				Tiered: []billingv1alpha1.PricingTierBand{
					{Rate: "0.01"},
				},
			},
			wantErrs: 1,
		},
		{
			name: "non-last tier missing upTo errors",
			rate: billingv1alpha1.PricingRate{
				Tiered: []billingv1alpha1.PricingTierBand{
					{Rate: "0.10"},
					{Rate: "0.05"},
				},
			},
			wantErrs: 1,
		},
		{
			name: "last tier may include upTo",
			rate: billingv1alpha1.PricingRate{
				Tiered: []billingv1alpha1.PricingTierBand{
					{UpTo: "100", Rate: "0.10"},
					{UpTo: "200", Rate: "0.05"},
				},
			},
			wantErrs: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := validatePricingRate(&tc.rate, fldPath)
			if len(errs) != tc.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tc.wantErrs, errs)
			}
		})
	}
}

func TestValidateServicePricingCreate_ChargeTypeShape(t *testing.T) {
	tests := []struct {
		name     string
		spec     billingv1alpha1.ServicePricingSpec
		wantErrs int
	}{
		{
			name: "usage complete ok",
			spec: billingv1alpha1.ServicePricingSpec{
				ChargeType:  billingv1alpha1.ChargeTypeUsage,
				ServiceRef:  "compute.datumapis.com",
				Currency:    "USD",
				Metric:      "compute.datumapis.com/instance/cpu-allocated",
				PricingUnit: "vcpu",
				Rates: []billingv1alpha1.PricingRate{
					{Flat: "0.05"},
				},
			},
			wantErrs: 0,
		},
		{
			name: "usage missing rates",
			spec: billingv1alpha1.ServicePricingSpec{
				ChargeType:  billingv1alpha1.ChargeTypeUsage,
				ServiceRef:  "compute.datumapis.com",
				Currency:    "USD",
				Metric:      "compute.datumapis.com/instance/cpu-allocated",
				PricingUnit: "vcpu",
			},
			wantErrs: 1,
		},
		{
			name: "oneTime complete ok",
			spec: billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeOneTime,
				ServiceRef: "compute.datumapis.com",
				Currency:   "USD",
				Amount:     "10",
				Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
			},
			wantErrs: 0,
		},
		{
			name: "currency not USD",
			spec: billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeOneTime,
				ServiceRef: "compute.datumapis.com",
				Currency:   "EUR",
				Amount:     "10",
				Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
			},
			wantErrs: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sp := &billingv1alpha1.ServicePricing{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "milo-system"},
				Spec:       tc.spec,
			}
			errs := validateServicePricingSpec(&sp.Spec, field.NewPath("spec"))
			if len(errs) != tc.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tc.wantErrs, errs)
			}
		})
	}
}

func TestValidatePricingRateMatches(t *testing.T) {
	match := func(dim, value string) *billingv1alpha1.DimensionMatch {
		return &billingv1alpha1.DimensionMatch{Dimension: dim, Value: value}
	}

	tests := []struct {
		name     string
		rates    []billingv1alpha1.PricingRate
		wantErrs int
	}{
		{
			name: "matched values and one catch-all ok",
			rates: []billingv1alpha1.PricingRate{
				{Match: match("tier", "standard"), Flat: "0.025"},
				{Match: match("tier", "premium"), Flat: "0.04"},
				{Flat: "0.03"},
			},
		},
		{
			name: "two dimensions",
			rates: []billingv1alpha1.PricingRate{
				{Match: match("tier", "standard"), Flat: "0.025"},
				{Match: match("region", "us-central1"), Flat: "0.04"},
			},
			wantErrs: 1,
		},
		{
			name: "same value twice",
			rates: []billingv1alpha1.PricingRate{
				{Match: match("tier", "standard"), Flat: "0.025"},
				{Match: match("tier", "standard"), Flat: "0.04"},
			},
			wantErrs: 1,
		},
		{
			name: "two catch-alls",
			rates: []billingv1alpha1.PricingRate{
				{Flat: "0.025"},
				{Flat: "0.04"},
			},
			wantErrs: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := validatePricingRateMatches(tc.rates, field.NewPath("spec", "rates"))
			if len(errs) != tc.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tc.wantErrs, errs)
			}
		})
	}
}

const testMeterName = "compute.datumapis.com/instance/cpu-allocated"

func testMeter(phase billingv1alpha1.Phase, service string) *billingv1alpha1.MeterDefinition {
	md := &billingv1alpha1.MeterDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "compute-datumapis-com-instance-cpu-allocated"},
		Spec: billingv1alpha1.MeterDefinitionSpec{
			MeterName:   testMeterName,
			Phase:       phase,
			DisplayName: "Allocated vCPU",
			Measurement: billingv1alpha1.MeterMeasurement{
				Aggregation: billingv1alpha1.MeterAggregationAverage,
				Unit:        "{vcpu}",
				Dimensions:  []string{"tier", "region"},
			},
			MonitoredResourceTypes: []string{"compute.datumapis.com/Instance"},
		},
	}
	if service != "" {
		md.Labels = map[string]string{billingv1alpha1.MeterServiceLabel: service}
	}
	return md
}

func testService(serviceName string) *unstructured.Unstructured {
	svc := &unstructured.Unstructured{}
	svc.SetGroupVersionKind(serviceListGVK.GroupVersion().WithKind("Service"))
	svc.SetName(strings.ReplaceAll(serviceName, ".", "-"))
	_ = unstructured.SetNestedField(svc.Object, serviceName, "spec", "serviceName")
	return svc
}

// newPricingClient returns a fake client that also serves the
// services.miloapis.com Service kind, which billing reads unstructured.
func newPricingClient(objs ...client.Object) client.Client {
	scheme := newScheme()
	gv := serviceListGVK.GroupVersion()
	scheme.AddKnownTypeWithName(gv.WithKind("Service"), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(gv.WithKind("ServiceList"), &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(locationGVK, &unstructured.Unstructured{})
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func usagePricing(serviceRef string, rates ...billingv1alpha1.PricingRate) *billingv1alpha1.ServicePricing {
	return &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "compute-cpu-allocated-v1", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  billingv1alpha1.ChargeTypeUsage,
			ServiceRef:  serviceRef,
			Currency:    "USD",
			Metric:      testMeterName,
			PricingUnit: "vcpu",
			Rates:       rates,
		},
	}
}

func TestValidateServicePricingCreate_Meter(t *testing.T) {
	const compute = "compute.datumapis.com"
	tierRate := billingv1alpha1.PricingRate{
		Match: &billingv1alpha1.DimensionMatch{Dimension: "tier", Value: "standard"},
		Flat:  "0.025",
	}

	tests := []struct {
		name     string
		meter    *billingv1alpha1.MeterDefinition
		pricing  *billingv1alpha1.ServicePricing
		wantErrs int
	}{
		{
			name:    "published meter, declared dimension, owning service",
			meter:   testMeter(billingv1alpha1.PhasePublished, compute),
			pricing: usagePricing(compute, tierRate, billingv1alpha1.PricingRate{Flat: "0.03"}),
		},
		{
			name:  "project_name is always matchable",
			meter: testMeter(billingv1alpha1.PhasePublished, compute),
			pricing: usagePricing(compute, billingv1alpha1.PricingRate{
				Match: &billingv1alpha1.DimensionMatch{Dimension: billingv1alpha1.SystemDimensionProjectName, Value: "p"},
				Flat:  "0",
			}),
		},
		{
			name:     "meter doesn't exist",
			pricing:  usagePricing(compute, tierRate),
			wantErrs: 1,
		},
		{
			name:     "meter retired",
			meter:    testMeter(billingv1alpha1.PhaseRetired, compute),
			pricing:  usagePricing(compute, tierRate),
			wantErrs: 1,
		},
		{
			name:  "undeclared dimension",
			meter: testMeter(billingv1alpha1.PhasePublished, compute),
			pricing: usagePricing(compute, billingv1alpha1.PricingRate{
				Match: &billingv1alpha1.DimensionMatch{Dimension: "model", Value: "x"},
				Flat:  "0.01",
			}),
			wantErrs: 1,
		},
		{
			name:     "serviceRef isn't the meter's service",
			meter:    testMeter(billingv1alpha1.PhasePublished, compute),
			pricing:  usagePricing("networking.datumapis.com", tierRate),
			wantErrs: 1,
		},
		{
			name:     "meter has no service label",
			meter:    testMeter(billingv1alpha1.PhasePublished, ""),
			pricing:  usagePricing(compute, tierRate),
			wantErrs: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var objs []client.Object
			if tc.meter != nil {
				objs = append(objs, tc.meter)
			}
			errs := ValidateServicePricingCreate(context.Background(), newPricingClient(objs...), tc.pricing, sellFrom)
			if len(errs) != tc.wantErrs {
				t.Errorf("got %d errors, want %d: %v", len(errs), tc.wantErrs, errs)
			}
		})
	}
}

func TestValidateServicePricingCreate_Service(t *testing.T) {
	fee := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "assistant-access-fee-v1", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring,
			ServiceRef: "assistant.miloapis.com",
			Currency:   "USD",
			Amount:     "10.00",
			Interval:   billingv1alpha1.ChargeIntervalMonthly,
		},
	}

	t.Run("service exists", func(t *testing.T) {
		cl := newPricingClient(testService("assistant.miloapis.com"))
		if errs := ValidateServicePricingCreate(context.Background(), cl, fee, sellFrom); len(errs) != 0 {
			t.Errorf("unexpected errors: %v", errs)
		}
	})

	t.Run("service missing", func(t *testing.T) {
		cl := newPricingClient(testService("compute.datumapis.com"))
		if errs := ValidateServicePricingCreate(context.Background(), cl, fee, sellFrom); len(errs) != 1 {
			t.Errorf("got %d errors, want 1: %v", len(errs), errs)
		}
	})
}

func TestValidateServicePricingCreate_FeeWithoutService(t *testing.T) {
	fee := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "cross-connect-300", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  billingv1alpha1.ChargeTypeRecurring,
			Currency:    "USD",
			DisplayName: "Cross connect",
			Amount:      "300.00",
			Interval:    billingv1alpha1.ChargeIntervalMonthly,
			PricingUnit: "port",
		},
	}
	if errs := ValidateServicePricingCreate(context.Background(), newPricingClient(), fee, sellFrom); len(errs) != 0 {
		t.Errorf("unexpected errors: %v", errs)
	}

	for _, interval := range []billingv1alpha1.ChargeInterval{billingv1alpha1.ChargeIntervalQuarterly, billingv1alpha1.ChargeIntervalAnnual} {
		periodic := fee.DeepCopy()
		periodic.Name = "support-" + string(interval)
		periodic.Spec.Interval = interval
		if errs := ValidateServicePricingCreate(context.Background(), newPricingClient(), periodic, sellFrom); len(errs) != 0 {
			t.Errorf("%s fee: unexpected errors: %v", interval, errs)
		}
	}

	usage := usagePricing("", billingv1alpha1.PricingRate{Flat: "0.03"})
	cl := newPricingClient(testMeter(billingv1alpha1.PhasePublished, "compute.datumapis.com"))
	errs := ValidateServicePricingCreate(context.Background(), cl, usage, sellFrom)
	if len(errs) != 1 || errs[0].Field != "spec.serviceRef" || errs[0].Type != field.ErrorTypeRequired {
		t.Errorf("want serviceRef required for a Usage pricing, got %v", errs)
	}
}

func TestValidateServicePricingCreate_BasedOn(t *testing.T) {
	const compute = "compute.datumapis.com"
	tier := func(value, rate string) billingv1alpha1.PricingRate {
		return billingv1alpha1.PricingRate{
			Match: &billingv1alpha1.DimensionMatch{Dimension: "tier", Value: value},
			Flat:  rate,
		}
	}
	tiered := func(upTo, low, high string) billingv1alpha1.PricingRate {
		return billingv1alpha1.PricingRate{Tiered: []billingv1alpha1.PricingTierBand{
			{UpTo: upTo, Rate: low}, {Rate: high},
		}}
	}
	list := usagePricing(compute, tier("standard", "0.025"), tiered("100", "0.03", "0.02"))
	customer := func(mutate func(*billingv1alpha1.ServicePricingSpec)) *billingv1alpha1.ServicePricing {
		sp := usagePricing(compute, tier("standard", "0.020"), tiered("100", "0.025", "0.015"))
		sp.Name = "contract-acme-compute-cpu"
		sp.Spec.BasedOn = list.Name
		if mutate != nil {
			mutate(&sp.Spec)
		}
		return sp
	}
	fee := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "setup-fee", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime,
			Currency:   "USD",
			Amount:     "1500.00",
			Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
		},
	}
	basedOnCustomer := customer(nil)

	tests := []struct {
		name      string
		pricing   *billingv1alpha1.ServicePricing
		wantField string
	}{
		{name: "only rate amounts differ", pricing: customer(nil)},
		{
			name:      "list pricing missing",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.BasedOn = "nope" }),
			wantField: "spec.basedOn",
		},
		{
			name:      "based on a fee",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.BasedOn = fee.Name }),
			wantField: "spec.basedOn",
		},
		{
			name:      "based on a customer pricing",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.BasedOn = basedOnCustomer.Name }),
			wantField: "spec.basedOn",
		},
		{
			name:      "different pricing unit",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.PricingUnit = "vcpu-hour" }),
			wantField: "spec.pricingUnit",
		},
		{
			name: "different unit conversion",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.UnitConversion = &billingv1alpha1.UnitConversion{MeterUnitsPerPricingUnit: "1000", Description: "x"}
			}),
			wantField: "spec.unitConversion",
		},
		{
			name: "rates in a different order",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Rates[0].Match.Value = "premium"
			}),
			wantField: "spec.rates[0].match",
		},
		{
			name: "fewer rates",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Rates = s.Rates[:1]
			}),
			wantField: "spec.rates",
		},
		{
			name: "flat instead of tiered",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Rates[1] = billingv1alpha1.PricingRate{Flat: "0.01"}
			}),
			wantField: "spec.rates[1]",
		},
		{
			name: "different tier bound",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Rates[1].Tiered[0].UpTo = "200"
			}),
			wantField: "spec.rates[1].tiered[0].upTo",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// basedOnCustomer is stored as if created earlier, so a
			// pricing can name it.
			stored := basedOnCustomer.DeepCopy()
			stored.Name = "customer-earlier"
			if tc.pricing.Spec.BasedOn == basedOnCustomer.Name {
				tc.pricing.Spec.BasedOn = stored.Name
			}
			cl := newPricingClient(testMeter(billingv1alpha1.PhasePublished, compute), list, fee, stored)
			errs := ValidateServicePricingCreate(context.Background(), cl, tc.pricing, sellFrom)
			if tc.wantField == "" {
				if len(errs) != 0 {
					t.Errorf("unexpected errors: %v", errs)
				}
				return
			}
			if len(errs) != 1 || errs[0].Field != tc.wantField {
				t.Errorf("want one error on %s, got %v", tc.wantField, errs)
			}
		})
	}

	t.Run("fee based on a Usage pricing", func(t *testing.T) {
		withBasedOn := fee.DeepCopy()
		withBasedOn.Spec.BasedOn = list.Name
		errs := ValidateServicePricingCreate(context.Background(), newPricingClient(list), withBasedOn, sellFrom)
		if len(errs) != 1 || errs[0].Field != "spec.basedOn" {
			t.Errorf("want basedOn refused across charge types, got %v", errs)
		}
	})
}

func TestValidateServicePricingCreate_FeeBasedOn(t *testing.T) {
	const bareMetal = "bare-metal.datumapis.com"
	listFee := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "cross-connect-v1", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  billingv1alpha1.ChargeTypeRecurring,
			ServiceRef:  bareMetal,
			Currency:    "USD",
			DisplayName: "Cross connect",
			SKU:         "DC-XC-01",
			Tax:         &billingv1alpha1.PricingTax{Code: "txcd_10000000"},
			Amount:      "300.00",
			Interval:    billingv1alpha1.ChargeIntervalMonthly,
			PricingUnit: "port",
		},
	}
	setupFee := &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: "setup-v1", Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeOneTime,
			Currency:   "USD",
			Amount:     "1500.00",
			Trigger:    billingv1alpha1.ChargeTriggerBillingAccountActivation,
		},
	}
	customerFee := listFee.DeepCopy()
	customerFee.Name = "contract-acme-fee-1"
	customerFee.Spec.BasedOn = listFee.Name
	customerFee.Spec.Amount = "250.00"
	customerFee.Spec.DisplayName = "Cross connect (Acme)"
	storedCustomer := customerFee.DeepCopy()
	storedCustomer.Name = "contract-acme-earlier-fee-1"

	customer := func(mutate func(*billingv1alpha1.ServicePricingSpec)) *billingv1alpha1.ServicePricing {
		sp := customerFee.DeepCopy()
		if mutate != nil {
			mutate(&sp.Spec)
		}
		return sp
	}

	tests := []struct {
		name      string
		pricing   *billingv1alpha1.ServicePricing
		wantField string
	}{
		{name: "only the amount and name differ", pricing: customer(nil)},
		{
			name:      "based on a one-time fee",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.BasedOn = setupFee.Name }),
			wantField: "spec.basedOn",
		},
		{
			name:      "based on a customer pricing",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.BasedOn = storedCustomer.Name }),
			wantField: "spec.basedOn",
		},
		{
			name:      "different service",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.ServiceRef = "" }),
			wantField: "spec.serviceRef",
		},
		{
			name:      "different unit",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.PricingUnit = "cable" }),
			wantField: "spec.pricingUnit",
		},
		{
			// A SKU names the product, which a customer's price doesn't change.
			name:      "different SKU",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.SKU = "DC-XC-02" }),
			wantField: "spec.sku",
		},
		{
			name:      "missing the list pricing's SKU",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.SKU = "" }),
			wantField: "spec.sku",
		},
		{
			// Saying taxable outright is the same as leaving it out.
			name: "taxable outright",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Tax = &billingv1alpha1.PricingTax{Code: "txcd_10000000", Taxable: ptr.To(true)}
			}),
		},
		{
			// A customer's price doesn't change how the product is taxed.
			name:      "different tax code",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.Tax.Code = "txcd_20030000" }),
			wantField: "spec.tax",
		},
		{
			name:      "missing the list pricing's tax",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.Tax = nil }),
			wantField: "spec.tax",
		},
		{
			name: "not taxable",
			pricing: customer(func(s *billingv1alpha1.ServicePricingSpec) {
				s.Tax = &billingv1alpha1.PricingTax{Taxable: ptr.To(false)}
			}),
			wantField: "spec.tax",
		},
		{
			// An amount per year isn't a price for the same thing as one
			// per month, so a customer's own fee keeps the list interval.
			name:      "different interval",
			pricing:   customer(func(s *billingv1alpha1.ServicePricingSpec) { s.Interval = billingv1alpha1.ChargeIntervalAnnual }),
			wantField: "spec.interval",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := newPricingClient(testService(bareMetal), listFee, setupFee, storedCustomer)
			errs := ValidateServicePricingCreate(context.Background(), cl, tc.pricing, sellFrom)
			if tc.wantField == "" {
				if len(errs) != 0 {
					t.Errorf("unexpected errors: %v", errs)
				}
				return
			}
			if len(errs) != 1 || errs[0].Field != tc.wantField {
				t.Errorf("want one error on %s, got %v", tc.wantField, errs)
			}
		})
	}

	t.Run("different trigger", func(t *testing.T) {
		// Only one trigger exists today, so compare against a list fee with none.
		errs := validateBasedOnSpec(
			&billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeOneTime, Currency: "USD", Amount: "1000.00",
				Trigger: billingv1alpha1.ChargeTriggerBillingAccountActivation, BasedOn: setupFee.Name,
			},
			&billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeOneTime, Currency: "USD", Amount: "1500.00",
			},
			field.NewPath("spec"),
		)
		if len(errs) != 1 || errs[0].Field != "spec.trigger" {
			t.Errorf("want one error on spec.trigger, got %v", errs)
		}
	})
}

func TestValidateServicePricingUpdate(t *testing.T) {
	old := usagePricing("compute.datumapis.com", billingv1alpha1.PricingRate{Flat: "0.025"})

	t.Run("metadata change ok", func(t *testing.T) {
		updated := old.DeepCopy()
		updated.Finalizers = []string{"billing.miloapis.com/provider"}
		if errs := ValidateServicePricingUpdate(context.Background(), newPricingClient(), old, updated, sellFrom); len(errs) != 0 {
			t.Errorf("unexpected errors: %v", errs)
		}
	})

	t.Run("rate change rejected", func(t *testing.T) {
		updated := old.DeepCopy()
		updated.Spec.Rates[0].Flat = "0.030"
		if errs := ValidateServicePricingUpdate(context.Background(), newPricingClient(), old, updated, sellFrom); len(errs) != 1 {
			t.Errorf("got %d errors, want 1: %v", len(errs), errs)
		}
	})
}

// sellFrom is the LocationClasses tests sell from.
var sellFrom = []string{"datum-managed", "datum-colocation"}

func testLocation(name, class, project string) *unstructured.Unstructured {
	loc := &unstructured.Unstructured{}
	loc.SetGroupVersionKind(locationGVK)
	loc.SetName(name)
	_ = unstructured.SetNestedField(loc.Object, class, "spec", "locationClassRef", "name")
	if project != "" {
		_ = unstructured.SetNestedField(loc.Object, project, "spec", "locationClassRef", "project")
	}
	return loc
}

// taxedThere is a pricing taxed at the facility, not the customer's address.
func taxedThere(sp *billingv1alpha1.ServicePricing) *billingv1alpha1.ServicePricing {
	sp.Spec.Tax = &billingv1alpha1.PricingTax{Code: "txcd_20030000", Location: billingv1alpha1.TaxLocationFacility}
	return sp
}

func soldAt(names ...string) []billingv1alpha1.PricingLocation {
	var out []billingv1alpha1.PricingLocation
	for _, n := range names {
		out = append(out, billingv1alpha1.PricingLocation{Name: n})
	}
	return out
}

// A fee lists only places billing sells from.
func TestValidateServicePricingCreate_Locations(t *testing.T) {
	ctx := context.Background()
	c := newPricingClient(
		testLocation("us-central-1", "datum-managed", ""),
		testLocation("chi-1", "datum-colocation", ""),
		testLocation("customer-dc", "acme-own", ""),
		testLocation("elsewhere", "datum-managed", "another-project"),
	)
	rack := func(locations ...string) *billingv1alpha1.ServicePricing {
		return &billingv1alpha1.ServicePricing{
			ObjectMeta: metav1.ObjectMeta{Name: "colo-rack-v2", Namespace: "milo-system"},
			Spec: billingv1alpha1.ServicePricingSpec{
				ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
				Currency: "USD", Amount: "1000", Locations: soldAt(locations...),
			},
		}
	}
	for _, tc := range []struct {
		name    string
		pricing *billingv1alpha1.ServicePricing
		wantErr string
	}{
		{"nowhere in particular", rack(), ""},
		{"two places, one where nothing runs", rack("us-central-1", "chi-1"), ""},
		{"a place that doesn't exist", rack("us-central-1", "mars-1"), `spec.locations[1].name: Invalid value: "mars-1": no Location has this name`},
		{"a customer's own", rack("customer-dc"), `doesn't sell from Locations of class "acme-own"`},
		{"a class in another project", rack("elsewhere"), "doesn't sell from Locations of class"},
		{"usage", func() *billingv1alpha1.ServicePricing {
			p := usagePricing("compute.datumapis.com", billingv1alpha1.PricingRate{Flat: "1"})
			p.Spec.Locations = soldAt("us-central-1")
			return p
		}(), "only a OneTime or Recurring fee"},
		{"taxed at its facility", taxedThere(rack("chi-1")), ""},
		{"taxed at its facility, wherever that is", taxedThere(rack()), "spec.locations: Required value: a fee taxed at its facility"},
		{"usage taxed at its facility", taxedThere(usagePricing("compute.datumapis.com", billingv1alpha1.PricingRate{Flat: "1"})), "usage doesn't say where it was"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateServicePricingCreate(ctx, c, tc.pricing, sellFrom).ToAggregate()
			switch {
			case tc.wantErr == "" && got != nil:
				t.Errorf("unexpected error: %v", got)
			case tc.wantErr != "" && (got == nil || !strings.Contains(got.Error(), tc.wantErr)):
				t.Errorf("error = %v, want it to contain %q", got, tc.wantErr)
			}
		})
	}

	// A control plane without Milo's Locations refuses them, and nothing else.
	bare := interceptor.NewClient(newPricingClient().(client.WithWatch), interceptor.Funcs{
		Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			return &apimeta.NoKindMatchError{GroupKind: obj.GetObjectKind().GroupVersionKind().GroupKind()}
		},
	})
	if err := ValidateServicePricingCreate(ctx, bare, rack("us-central-1"), sellFrom).ToAggregate(); err == nil ||
		!strings.Contains(err.Error(), "this control plane has no Locations") {
		t.Errorf("error = %v, want it to say there are no Locations", err)
	}
	if err := ValidateServicePricingCreate(ctx, bare, rack(), sellFrom).ToAggregate(); err != nil {
		t.Errorf("a price without locations: %v", err)
	}
}

// A fee can be sold at more places without a new price, and nothing else
// about it can change.
func TestValidateServicePricingUpdate_Locations(t *testing.T) {
	list := recurringPrice("rack-v1", "us-central-1", "chi-1", "closed-1")
	c := newPricingClient(
		testLocation("us-central-1", "datum-managed", ""),
		testLocation("us-east-1", "datum-managed", ""),
		testLocation("chi-1", "datum-colocation", ""),
		testLocation("customer-dc", "acme-own", ""),
		list,
	)
	own := func(locations ...string) *billingv1alpha1.ServicePricing {
		sp := recurringPrice("contract-acme-rack-1", locations...)
		sp.Spec.BasedOn, sp.Spec.Amount = list.Name, "900"
		return sp
	}
	dearer := recurringPrice("rack-v1", "chi-1", "us-east-1")
	dearer.Spec.Amount = "1200"
	for _, tc := range []struct {
		name     string
		old, new *billingv1alpha1.ServicePricing
		wantErr  string
	}{
		{"another place", recurringPrice("rack-v1", "chi-1"), recurringPrice("rack-v1", "us-east-1", "chi-1"), ""},
		{"another place, when one it had is gone", list, recurringPrice("rack-v1", "us-central-1", "chi-1", "closed-1", "us-east-1"), ""},
		{"another order", recurringPrice("rack-v1", "chi-1", "us-east-1"), recurringPrice("rack-v1", "us-east-1", "chi-1"), ""},
		{"a place that doesn't exist", recurringPrice("rack-v1", "chi-1"), recurringPrice("rack-v1", "chi-1", "mars-1"), `spec.locations[1].name: Invalid value: "mars-1": no Location has this name`},
		{"a customer's own place", recurringPrice("rack-v1", "chi-1"), recurringPrice("rack-v1", "chi-1", "customer-dc"), "doesn't sell from Locations of class"},
		{"one place fewer", recurringPrice("rack-v1", "chi-1", "us-east-1"), recurringPrice("rack-v1", "chi-1"), "us-east-1 can't be removed"},
		{"one place for another", recurringPrice("rack-v1", "chi-1"), recurringPrice("rack-v1", "us-east-1"), "chi-1 can't be removed"},
		{"no places any more", recurringPrice("rack-v1", "chi-1"), recurringPrice("rack-v1"), "chi-1 can't be removed"},
		{"a place for a fee sold anywhere", recurringPrice("support-v1"), recurringPrice("support-v1", "chi-1"), "created without locations"},
		{"another place and another amount", recurringPrice("rack-v1", "chi-1"), dearer, "only locations can be added"},
		{"a customer's price, where its list price is now", own("chi-1"), own("chi-1", "us-central-1"), ""},
		{"a customer's price, where its list price isn't", own("chi-1"), own("chi-1", "us-east-1"), "rack-v1, which this pricing is based on, isn't sold there"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateServicePricingUpdate(context.Background(), c, tc.old, tc.new, sellFrom).ToAggregate()
			switch {
			case tc.wantErr == "" && got != nil:
				t.Errorf("unexpected error: %v", got)
			case tc.wantErr != "" && (got == nil || !strings.Contains(got.Error(), tc.wantErr)):
				t.Errorf("error = %v, want it to contain %q", got, tc.wantErr)
			}
		})
	}
}

// A customer's own price is sold where its list price is, in any order.
func TestValidateBasedOnLocations(t *testing.T) {
	spec := func(locations ...string) *billingv1alpha1.ServicePricingSpec {
		return &billingv1alpha1.ServicePricingSpec{
			ChargeType: billingv1alpha1.ChargeTypeRecurring, Interval: billingv1alpha1.ChargeIntervalMonthly,
			Currency: "USD", Amount: "900", Locations: soldAt(locations...),
		}
	}
	path := field.NewPath("spec")
	if errs := validateBasedOnSpec(spec("chi-1", "us-central-1"), spec("us-central-1", "chi-1"), path); len(errs) > 0 {
		t.Errorf("the same places in another order: %v", errs)
	}
	// And taxed where its list price is.
	list, own := spec("chi-1"), spec("chi-1")
	list.Tax = &billingv1alpha1.PricingTax{Code: "txcd_20030000", Location: billingv1alpha1.TaxLocationFacility}
	own.Tax = &billingv1alpha1.PricingTax{Code: "txcd_20030000"}
	if errs := validateBasedOnSpec(own, list, path); len(errs) != 1 || errs[0].Field != "spec.tax" {
		t.Errorf("taxed at the customer's address: errors = %v, want one on spec.tax", errs)
	}
	own.Tax.Location = billingv1alpha1.TaxLocationCustomer
	list.Tax.Location = ""
	if errs := validateBasedOnSpec(own, list, path); len(errs) > 0 {
		t.Errorf("the default, said: %v", errs)
	}
	for name, got := range map[string]*billingv1alpha1.ServicePricingSpec{"fewer": spec("chi-1"), "none": spec()} {
		if errs := validateBasedOnSpec(got, spec("us-central-1", "chi-1"), path); len(errs) != 1 || errs[0].Field != "spec.locations" {
			t.Errorf("%s places: errors = %v, want one on spec.locations", name, errs)
		}
	}
}
