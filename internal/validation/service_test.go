// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func day(y int, m time.Month, d int) *metav1.Time {
	t := metav1.NewTime(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
	return &t
}

func TestServiceBillingStart(t *testing.T) {
	tests := []struct {
		startsAt time.Time
		want     time.Time
	}{
		{day(2026, time.December, 15).Time, day(2026, time.December, 15).Time},
		{day(2026, time.December, 28).Time, day(2026, time.December, 28).Time},
		{day(2026, time.January, 30).Time, day(2026, time.February, 1).Time},
		{day(2026, time.December, 31).Time, day(2027, time.January, 1).Time},
	}
	for _, tt := range tests {
		if got := ServiceBillingStart(tt.startsAt); !got.Equal(tt.want) {
			t.Errorf("ServiceBillingStart(%s) = %s, want %s", tt.startsAt.Format(time.DateOnly), got.Format(time.DateOnly), tt.want.Format(time.DateOnly))
		}
	}
	if got := InvoiceDayFor(day(2026, time.December, 15).Time); got != 15 {
		t.Errorf("InvoiceDayFor(15 December) = %d, want 15", got)
	}
	if got := InvoiceDayFor(day(2026, time.December, 30).Time); got != 1 {
		t.Errorf("InvoiceDayFor(30 December) = %d, want 1", got)
	}
}

func TestValidateServiceLines(t *testing.T) {
	notMidnight := metav1.NewTime(time.Date(2026, time.December, 15, 9, 30, 0, 0, time.UTC))
	tests := []struct {
		name    string
		refs    []billingv1alpha1.ServicePricingRef
		wantErr string
	}{
		{
			name: "no service fields",
			refs: []billingv1alpha1.ServicePricingRef{{Name: "rack"}, {Name: "power"}},
		},
		{
			name: "a customer's own fees with their own keys and dates",
			refs: []billingv1alpha1.ServicePricingRef{
				{Name: "rack-dfw-v2", Key: "rack-dfw", StartsAt: day(2026, time.December, 30), BillingStartsAt: day(2027, time.January, 1)},
				{Name: "rack-ord-v2", Key: "rack-ord", StartsAt: day(2026, time.December, 15), EndsAt: day(2029, time.December, 15)},
				{Name: "power-overage", Key: "power-dfw", ParentKey: "rack-dfw"},
			},
		},
		{
			name: "aligned to the invoice date, billing on the 30th",
			refs: []billingv1alpha1.ServicePricingRef{
				{Name: "rack", StartsAt: day(2026, time.December, 30), BillingStartsAt: day(2026, time.December, 30), AlignToInvoiceDate: true},
			},
		},
		{
			name:    "not midnight",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", StartsAt: &notMidnight}},
			wantErr: "must be midnight UTC",
		},
		{
			name:    "billing start without activation",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", BillingStartsAt: day(2027, time.January, 1)}},
			wantErr: "required when billingStartsAt is set",
		},
		{
			name:    "billing before activation",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", StartsAt: day(2027, time.January, 2), BillingStartsAt: day(2027, time.January, 1)}},
			wantErr: "can't be before startsAt",
		},
		{
			name:    "billing on the 30th",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", StartsAt: day(2026, time.December, 30), BillingStartsAt: day(2026, time.December, 30)}},
			wantErr: "must be the 1st to the 28th",
		},
		{
			name:    "ends before it bills",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", StartsAt: day(2026, time.December, 30), EndsAt: day(2027, time.January, 1)}},
			wantErr: "must be after the service starts billing",
		},
		{
			name:    "end and periods",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack", EndsAt: day(2027, time.January, 1), Periods: 12}},
			wantErr: "not allowed with periods",
		},
		{
			name:    "two lines with one key",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack-v1", Key: "rack"}, {Name: "rack-v2", Key: "rack"}},
			wantErr: "Duplicate value",
		},
		{
			name:    "parent missing",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "power-overage", ParentKey: "rack"}},
			wantErr: "must be the key of another line",
		},
		{
			name:    "own parent",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "power-overage", ParentKey: "power-overage"}},
			wantErr: "can't be its own parent",
		},
		{
			name: "grandchild",
			refs: []billingv1alpha1.ServicePricingRef{
				{Name: "rack"},
				{Name: "power", ParentKey: "rack"},
				{Name: "power-overage", ParentKey: "power"},
			},
			wantErr: "can't itself be a child",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateServiceLines(tt.refs, field.NewPath("spec", "servicePricingRefs"))
			assertErr(t, errs, tt.wantErr)
		})
	}
}

func TestValidateServiceLineChargeTypes(t *testing.T) {
	types := map[string]billingv1alpha1.ChargeType{
		"rack":          billingv1alpha1.ChargeTypeRecurring,
		"setup":         billingv1alpha1.ChargeTypeOneTime,
		"power-overage": billingv1alpha1.ChargeTypeUsage,
		"bandwidth":     billingv1alpha1.ChargeTypeUsage,
	}
	tests := []struct {
		name    string
		refs    []billingv1alpha1.ServicePricingRef
		wantErr string
	}{
		{
			name: "dates on a fee, usage under it",
			refs: []billingv1alpha1.ServicePricingRef{
				{Name: "rack", StartsAt: day(2026, time.December, 15)},
				{Name: "power-overage", ParentKey: "rack"},
			},
		},
		{
			name:    "dates on a one-time fee",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "setup", StartsAt: day(2026, time.December, 15)}},
			wantErr: "only allowed for Recurring fees",
		},
		{
			name:    "dates on usage",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "bandwidth", AlignToInvoiceDate: true}},
			wantErr: "only allowed for Recurring fees",
		},
		{
			name:    "a fee as a child",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "rack"}, {Name: "setup", ParentKey: "rack"}},
			wantErr: "only a Usage line can be a child",
		},
		{
			name:    "usage under usage",
			refs:    []billingv1alpha1.ServicePricingRef{{Name: "bandwidth"}, {Name: "power-overage", ParentKey: "bandwidth"}},
			wantErr: "parent must be a Recurring fee",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateServiceLineChargeTypes(tt.refs, types, field.NewPath("spec", "servicePricingRefs"))
			assertErr(t, errs, tt.wantErr)
		})
	}
}

func TestServiceLineProblems(t *testing.T) {
	recurring := billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeRecurring, PricingUnit: "kW"}
	usage := billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeUsage}
	overage := billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeUsage, PricingUnit: "kW",
		Rates: []billingv1alpha1.PricingRate{{Flat: "150"}},
	}
	ok := []billingv1alpha1.ServicePricingSnapshot{
		{Name: "rack", Key: "rack", StartsAt: day(2026, time.December, 15), Spec: recurring},
		{Name: "power-overage", Key: "power-overage", ParentKey: "rack", Spec: overage},
	}
	if got := ServiceLineProblems(ok); len(got) > 0 {
		t.Errorf("ServiceLineProblems() = %v, want none", got)
	}
	bad := []billingv1alpha1.ServicePricingSnapshot{
		{Name: "bandwidth", Key: "bandwidth", EndsAt: day(2027, time.January, 1), Spec: usage},
	}
	if got := ServiceLineProblems(bad); len(got) != 1 || !strings.Contains(got[0], "only allowed for Recurring fees") {
		t.Errorf("ServiceLineProblems() = %v, want one about Recurring fees", got)
	}

	// A child bills what's above its parent's quantity: one flat rate, in
	// the parent's unit.
	for name, child := range map[string]billingv1alpha1.ServicePricingSpec{
		"one flat rate": {ChargeType: billingv1alpha1.ChargeTypeUsage, PricingUnit: "kW", Rates: []billingv1alpha1.PricingRate{
			{Flat: "150"}, {Match: &billingv1alpha1.DimensionMatch{Dimension: "region", Value: "dfw"}, Flat: "160"},
		}},
		"not tiered": {ChargeType: billingv1alpha1.ChargeTypeUsage, PricingUnit: "kW", Rates: []billingv1alpha1.PricingRate{
			{Tiered: []billingv1alpha1.PricingTierBand{{Rate: "150"}}},
		}},
		"parent's unit": {ChargeType: billingv1alpha1.ChargeTypeUsage, PricingUnit: "kWh", Rates: []billingv1alpha1.PricingRate{{Flat: "1"}}},
	} {
		lines := []billingv1alpha1.ServicePricingSnapshot{ok[0], {Name: "power-overage", Key: "power-overage", ParentKey: "rack", Spec: child}}
		want := "one flat rate"
		if name == "parent's unit" {
			want = `"kWh" isn't "kW"`
		}
		if got := ServiceLineProblems(lines); len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: ServiceLineProblems() = %v, want one saying %q", name, got, want)
		}
	}
}

func TestValidateInvoiceDay(t *testing.T) {
	tests := []struct {
		name     string
		old, day int32
		wantErr  string
	}{
		{name: "unset", old: 0, day: 0},
		{name: "set", old: 0, day: 15},
		{name: "moved by staff", old: 15, day: 1},
		{name: "removed", old: 15, day: 0, wantErr: "can't be removed"},
		{name: "the 30th", old: 0, day: 30, wantErr: "must be 1 to 28"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErr(t, validateInvoiceDay(tt.old, tt.day), tt.wantErr)
		})
	}
}

func assertErr(t *testing.T, errs field.ErrorList, want string) {
	t.Helper()
	if want == "" {
		if len(errs) > 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		return
	}
	if len(errs) == 0 {
		t.Fatalf("no error, want one containing %q", want)
	}
	if !strings.Contains(errs.ToAggregate().Error(), want) {
		t.Fatalf("errors %v don't contain %q", errs, want)
	}
}

func TestSnapshotServiceKey(t *testing.T) {
	if got := SnapshotServiceKey(billingv1alpha1.ServicePricingSnapshot{Name: "rack-v1"}); got != "rack-v1" {
		t.Errorf("an old snapshot's key = %q, want the pricing's name", got)
	}
	if got := SnapshotServiceKey(billingv1alpha1.ServicePricingSnapshot{Name: "rack-v2", Key: "rack"}); got != "rack" {
		t.Errorf("key = %q, want rack", got)
	}
}
