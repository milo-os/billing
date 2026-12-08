// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

var chargeNow = time.Date(2026, 11, 22, 15, 0, 0, 0, time.UTC)

func chargeTestAccount(writerReady bool) *billingv1alpha1.BillingAccount {
	status := metav1.ConditionFalse
	if writerReady {
		status = metav1.ConditionTrue
	}
	return &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme", UID: "acme-uid"},
		Spec:       billingv1alpha1.BillingAccountSpec{CurrencyCode: "USD"},
		Status: billingv1alpha1.BillingAccountStatus{Conditions: []metav1.Condition{{
			Type: billingv1alpha1.BillingAccountConditionInvoiceWriterReady, Status: status, Reason: "Test",
		}}},
	}
}

func chargeTestPricing(name string, chargeType billingv1alpha1.ChargeType, amount string) *billingv1alpha1.ServicePricing {
	return &billingv1alpha1.ServicePricing{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "milo-system"},
		Spec: billingv1alpha1.ServicePricingSpec{
			ChargeType:  chargeType,
			Currency:    "USD",
			DisplayName: "Cross-connect install",
			Amount:      amount,
			Tax:         &billingv1alpha1.PricingTax{Code: "txcd_20030000"},
		},
	}
}

func chargeTestClient(t *testing.T, objs ...client.Object) client.Client {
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

func customCharge() *billingv1alpha1.Charge {
	return &billingv1alpha1.Charge{
		ObjectMeta: metav1.ObjectMeta{Name: "remote-hands", Namespace: "org-acme"},
		Spec: billingv1alpha1.ChargeSpec{
			BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
			Description:       "Remote hands, December",
			Quantity:          "3.5",
			UnitAmount:        "150.00",
			Currency:          "USD",
			ServicePeriod:     &billingv1alpha1.ServicePeriod{Start: "2026-12-01", End: "2026-12-31"},
			Invoice:           billingv1alpha1.ChargeInvoiceNext,
		},
	}
}

func TestChargeDefaultServicePeriod(t *testing.T) {
	contract := func(day int32, starts time.Time) *billingv1alpha1.BillingAccountContract {
		return &billingv1alpha1.BillingAccountContract{StartsAt: metav1.NewTime(starts), BillingDayOfMonth: day}
	}
	tests := []struct {
		name     string
		now      time.Time
		contract *billingv1alpha1.BillingAccountContract
		invDay   int32
		want     billingv1alpha1.ServicePeriod
	}{
		{name: "standard terms bill on the 1st", now: chargeNow,
			want: billingv1alpha1.ServicePeriod{Start: "2026-11-01", End: "2026-11-30"}},
		{name: "on the billing day itself", now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			want: billingv1alpha1.ServicePeriod{Start: "2026-12-01", End: "2026-12-31"}},
		{name: "contract billing on the 15th, before it", now: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC),
			contract: contract(15, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2026-10-15", End: "2026-11-14"}},
		{name: "contract billing on the 31st, through February", now: time.Date(2027, 2, 28, 12, 0, 0, 0, time.UTC),
			contract: contract(31, time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2027-02-28", End: "2027-03-30"}},
		{name: "contract billing on the 31st, in January", now: time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC),
			contract: contract(31, time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)),
			want:     billingv1alpha1.ServicePeriod{Start: "2026-12-31", End: "2027-01-30"}},
		{name: "a contract that hasn't started uses the invoice day", now: chargeNow,
			contract: contract(15, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)), invDay: 5,
			want: billingv1alpha1.ServicePeriod{Start: "2026-11-05", End: "2026-12-04"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := chargeTestAccount(true)
			account.Status.Contract = tt.contract
			if tt.invDay > 0 {
				account.Spec.PaymentTerms = &billingv1alpha1.PaymentTerms{InvoiceDayOfMonth: tt.invDay}
			}
			if got := ChargeDefaultServicePeriod(account, tt.now); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestChargeAmounts(t *testing.T) {
	tests := []struct {
		qty, unit, pct  string
		amount, due     string
		wantErrContains string
	}{
		{qty: "2", unit: "300", amount: "600.00", due: "600.00"},
		{qty: "3.5", unit: "150.00", amount: "525.00", due: "525.00"},
		{qty: "2", unit: "250.00", pct: "10", amount: "500.00", due: "450.00"},
		{qty: "1", unit: "0", amount: "0.00", due: "0.00"},
		{qty: "1", unit: "99.99", pct: "100", amount: "99.99", due: "0.00"},
		{qty: "3.33", unit: "0.15", amount: "0.50", due: "0.50"},
		{qty: "192", unit: "26.480729", amount: "5084.30", due: "5084.30"},
		{qty: "3", unit: "0.333", amount: "1.00", due: "1.00"},
		{qty: "1", unit: "0.004", amount: "0.00", due: "0.00"},
		{qty: "2", unit: "26.480729", pct: "50", amount: "52.96", due: "26.48"},
		{qty: "1", unit: "0.005", wantErrContains: "exactly half a cent"},
		{qty: "3", unit: "1.835", wantErrContains: "exactly half a cent"},
		{qty: "1", unit: "3.35", pct: "10", wantErrContains: "discount on 3.35"},
		{qty: "0", unit: "1", wantErrContains: "positive"},
	}
	for _, tt := range tests {
		spec := &billingv1alpha1.ChargeSpec{Quantity: tt.qty, UnitAmount: tt.unit, DiscountPercent: tt.pct}
		amount, due, err := ChargeAmounts(spec)
		if tt.wantErrContains != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErrContains) {
				t.Errorf("%s × %s less %s%%: got err %v, want it to contain %q", tt.qty, tt.unit, tt.pct, err, tt.wantErrContains)
			}
			continue
		}
		if err != nil || amount != tt.amount || due != tt.due {
			t.Errorf("%s × %s less %s%%: got %s, %s, %v; want %s, %s", tt.qty, tt.unit, tt.pct, amount, due, err, tt.amount, tt.due)
		}
	}
}

func TestApplyChargeDefaults(t *testing.T) {
	pricing := chargeTestPricing("cross-connect-install-v1", billingv1alpha1.ChargeTypeOneTime, "300")
	spec := &billingv1alpha1.ChargeSpec{
		BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
		ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: pricing.Name},
		Quantity:          "2",
	}
	ApplyChargeDefaults(spec, pricing, chargeTestAccount(true), chargeNow)

	if spec.Description != "Cross-connect install" || spec.UnitAmount != "300.00" ||
		spec.Tax == nil || spec.Tax.Code != "txcd_20030000" || spec.Currency != "USD" ||
		spec.Invoice != billingv1alpha1.ChargeInvoiceNext || spec.ServicePricingRef.Namespace != "milo-system" {
		t.Fatalf("catalog defaults not applied: %+v", spec)
	}
	if spec.ServicePeriod == nil || *spec.ServicePeriod != (billingv1alpha1.ServicePeriod{Start: "2026-11-01", End: "2026-11-30"}) {
		t.Fatalf("period not defaulted: %+v", spec.ServicePeriod)
	}

	// Staff's own values win over the catalog's.
	own := &billingv1alpha1.ChargeSpec{
		ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: pricing.Name},
		Description:       "Cross-connect install, cage 12",
		UnitAmount:        "250.00",
		Tax:               &billingv1alpha1.PricingTax{Code: "txcd_99999999"},
		ServicePeriod:     &billingv1alpha1.ServicePeriod{Start: "2026-12-15", End: "2026-12-15"},
	}
	ApplyChargeDefaults(own, pricing, chargeTestAccount(true), chargeNow)
	if own.Description != "Cross-connect install, cage 12" || own.UnitAmount != "250.00" ||
		own.Tax.Code != "txcd_99999999" || own.ServicePeriod.Start != "2026-12-15" {
		t.Fatalf("staff values overwritten: %+v", own)
	}

	// A pricing priced in fractions of a cent is a default price, and its
	// unit comes with it.
	hourly := chargeTestPricing("p", billingv1alpha1.ChargeTypeOneTime, "26.4807290")
	hourly.Spec.PricingUnit = "hr"
	fractional := &billingv1alpha1.ChargeSpec{ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: "p"}}
	ApplyChargeDefaults(fractional, hourly, nil, chargeNow)
	if fractional.UnitAmount != "26.480729" || fractional.PricingUnit != "hr" || fractional.ServicePeriod != nil {
		t.Fatalf("got %+v; want 26.480729 per hr and no period", fractional)
	}

	// Staff's own unit wins over the catalog's.
	ownUnit := &billingv1alpha1.ChargeSpec{ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: "p"}, PricingUnit: "GPU-hr"}
	ApplyChargeDefaults(ownUnit, hourly, nil, chargeNow)
	if ownUnit.PricingUnit != "GPU-hr" {
		t.Fatalf("got unit %q, want GPU-hr", ownUnit.PricingUnit)
	}

	// More decimal places than a charge takes can't be a default price.
	tooFine := &billingv1alpha1.ChargeSpec{ServicePricingRef: &billingv1alpha1.ChargeServicePricingRef{Name: "p"}}
	ApplyChargeDefaults(tooFine, chargeTestPricing("p", billingv1alpha1.ChargeTypeOneTime, "0.0000000000001"), nil, chargeNow)
	if tooFine.UnitAmount != "" {
		t.Fatalf("got price %q; want none", tooFine.UnitAmount)
	}
}

func TestUnitAmountString(t *testing.T) {
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"300", "300.00", true},
		{"300.5", "300.50", true},
		{"26.4807290", "26.480729", true},
		{"0", "0.00", true},
		{"0.000000000001", "0.000000000001", true},
		{"0.0000000000001", "", false},
		{"-1", "", false},
		{"abc", "", false},
	}
	for _, tt := range tests {
		got, ok := UnitAmountString(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("UnitAmountString(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

// onPaymentTerms puts the account on an Invoice payment arrangement, so its
// invoices are sent with a due date.
func onPaymentTerms(a *billingv1alpha1.BillingAccount) *billingv1alpha1.BillingAccount {
	a.Status.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{
		Name: "acme-terms", Type: billingv1alpha1.BillingArrangementTypeInvoice,
	}
	return a
}

// dueIn gives a charge invoiced now its own due date.
func dueIn(days int32) func(*billingv1alpha1.Charge) {
	return func(c *billingv1alpha1.Charge) {
		c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNow
		c.Spec.DaysUntilDue = &days
	}
}

// inGroup puts a charge invoiced now in an invoice group.
func inGroup(name string, size int32) func(*billingv1alpha1.Charge) {
	return func(c *billingv1alpha1.Charge) {
		c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNow
		c.Spec.InvoiceGroup = &billingv1alpha1.ChargeInvoiceGroup{Name: name, Size: size}
	}
}

// groupMember is another charge on acme in an invoice group.
func groupMember(name, group string, size int32, mutate func(*billingv1alpha1.Charge)) *billingv1alpha1.Charge {
	c := customCharge()
	c.Name = name
	inGroup(group, size)(c)
	if mutate != nil {
		mutate(c)
	}
	return c
}

func TestValidateChargeCreate(t *testing.T) {
	oneTime := chargeTestPricing("cross-connect-install-v1", billingv1alpha1.ChargeTypeOneTime, "300")
	usage := chargeTestPricing("egress-v1", billingv1alpha1.ChargeTypeUsage, "0.05")
	customerPrice := chargeTestPricing("acme-install", billingv1alpha1.ChargeTypeOneTime, "200")
	customerPrice.Spec.BasedOn = oneTime.Name

	tests := []struct {
		name    string
		mutate  func(*billingv1alpha1.Charge)
		account *billingv1alpha1.BillingAccount
		extra   []client.Object
		// dueDatesOff turns enableChargeDueDates off, as before the
		// invoice providers carry daysUntilDue.
		dueDatesOff bool
		wantErr     string
	}{
		{name: "a custom charge"},
		{name: "a catalog charge at a changed price", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePricingRef = &billingv1alpha1.ChargeServicePricingRef{Name: oneTime.Name, Namespace: "milo-system"}
			c.Spec.UnitAmount = "250.00"
		}},
		{name: "an account not on the invoice writer", account: chargeTestAccount(false), wantErr: "charges aren't available"},
		{name: "an account billed in EUR", account: func() *billingv1alpha1.BillingAccount {
			a := chargeTestAccount(true)
			a.Spec.CurrencyCode = "EUR"
			return a
		}(), wantErr: "USD only"},
		{name: "a missing account", account: &billingv1alpha1.BillingAccount{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "org-acme"}}, wantErr: "Not found"},
		{name: "a usage pricing", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePricingRef = &billingv1alpha1.ChargeServicePricingRef{Name: usage.Name, Namespace: "milo-system"}
		}, wantErr: "needs a OneTime or Recurring pricing"},
		{name: "a missing pricing", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePricingRef = &billingv1alpha1.ChargeServicePricingRef{Name: "gone", Namespace: "milo-system"}
		}, wantErr: "Not found"},
		{name: "another customer's price", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePricingRef = &billingv1alpha1.ChargeServicePricingRef{Name: customerPrice.Name, Namespace: "milo-system"}
		}, wantErr: "isn't one of billing account"},
		{name: "this account's own customer price", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePricingRef = &billingv1alpha1.ChargeServicePricingRef{Name: customerPrice.Name, Namespace: "milo-system"}
		}, extra: []client.Object{
			&billingv1alpha1.BillingEntitlement{
				ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "org-acme"},
				Spec: billingv1alpha1.BillingEntitlementSpec{
					BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"},
					OfferRef:          billingv1alpha1.OfferReference{Name: "contract-acme"},
				},
			},
			&billingv1alpha1.Offer{
				ObjectMeta: metav1.ObjectMeta{Name: "contract-acme"},
				Spec: billingv1alpha1.OfferSpec{ServicePricingRefs: []billingv1alpha1.ServicePricingRef{
					{Name: customerPrice.Name, Namespace: "milo-system"},
				}},
			},
		}},
		{name: "no price", mutate: func(c *billingv1alpha1.Charge) { c.Spec.UnitAmount = "" }, wantErr: "a price is required"},
		{name: "a price in fractions of a cent", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Quantity, c.Spec.UnitAmount, c.Spec.PricingUnit = "192", "26.480729", "hr"
		}},
		{name: "an amount of exactly half a cent", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Quantity, c.Spec.UnitAmount = "1", "0.005"
		}, wantErr: "exactly half a cent"},
		{name: "its own due date", mutate: dueIn(15), account: onPaymentTerms(chargeTestAccount(true))},
		{name: "its own due date, on the next invoice", mutate: func(c *billingv1alpha1.Charge) {
			dueIn(15)(c)
			c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNext
		}, account: onPaymentTerms(chargeTestAccount(true)), wantErr: "only a charge invoiced now"},
		{name: "its own due date, for an account paying by card", mutate: dueIn(15), wantErr: "isn't on payment terms"},
		{name: "its own due date, before due dates are turned on", mutate: dueIn(15), account: onPaymentTerms(chargeTestAccount(true)),
			dueDatesOff: true, wantErr: "isn't available yet"},
		{name: "no due date, before due dates are turned on", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNow
		}, account: onPaymentTerms(chargeTestAccount(true)), dueDatesOff: true},
		{name: "an invoice group due on the same day", account: onPaymentTerms(chargeTestAccount(true)),
			mutate: func(c *billingv1alpha1.Charge) { inGroup("install-cage-12", 2)(c); dueIn(15)(c) },
			extra:  []client.Object{groupMember("cpu", "install-cage-12", 2, dueIn(15))}},
		{name: "an invoice group due on another day", account: onPaymentTerms(chargeTestAccount(true)),
			mutate: func(c *billingv1alpha1.Charge) { inGroup("install-cage-12", 2)(c); dueIn(15)(c) },
			extra:  []client.Object{groupMember("cpu", "install-cage-12", 2, dueIn(30))}, wantErr: "is due in 30 days"},
		{name: "an invoice group partly due by the payment terms", account: onPaymentTerms(chargeTestAccount(true)),
			mutate: func(c *billingv1alpha1.Charge) { inGroup("install-cage-12", 2)(c); dueIn(15)(c) },
			extra:  []client.Object{groupMember("cpu", "install-cage-12", 2, nil)}, wantErr: "due by the account's payment terms"},
		{name: "a discount that doesn't divide", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Quantity, c.Spec.UnitAmount, c.Spec.DiscountPercent = "1", "3.35", "10"
		}, wantErr: "change the discount"},
		{name: "not taxable without a note", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Tax = &billingv1alpha1.PricingTax{Taxable: new(bool)}
		}, wantErr: "needs a note"},
		{name: "not taxable with a note", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.Tax = &billingv1alpha1.PricingTax{Taxable: new(bool)}
			c.Spec.Note = "Reseller, exempt"
		}},
		{name: "no period", mutate: func(c *billingv1alpha1.Charge) { c.Spec.ServicePeriod = nil }, wantErr: "service period is required"},
		{name: "a single day", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-12-15", End: "2026-12-15"}
		}},
		{name: "a past period", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-10-01", End: "2026-10-31"}
		}},
		{name: "a period ending before it starts", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-12-15", End: "2026-12-14"}
		}, wantErr: "can't end before it starts"},
		{name: "a typo in the year", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2062-12-01", End: "2062-12-31"}
		}, wantErr: "more than 5 years from now"},
		{name: "starting too long ago", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2024-01-01", End: "2024-01-31"}
		}, wantErr: "more than 2 years ago"},
		{name: "too long", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-01-01", End: "2031-06-30"}
		}, wantErr: "longer than 5 years"},
		{name: "the first of an invoice group", mutate: inGroup("install-cage-12", 2)},
		{name: "the last of an invoice group", mutate: inGroup("install-cage-12", 2),
			extra: []client.Object{groupMember("cpu", "install-cage-12", 2, nil)}},
		{name: "an invoice group sent next invoice", mutate: func(c *billingv1alpha1.Charge) {
			inGroup("install-cage-12", 2)(c)
			c.Spec.Invoice = billingv1alpha1.ChargeInvoiceNext
		}, wantErr: "only a charge invoiced now"},
		{name: "a full invoice group", mutate: inGroup("install-cage-12", 2), extra: []client.Object{
			groupMember("cpu", "install-cage-12", 2, nil), groupMember("gpu", "install-cage-12", 2, nil),
		}, wantErr: "already has all 2 of its charges"},
		{name: "an invoice group of another size", mutate: inGroup("install-cage-12", 3),
			extra: []client.Object{groupMember("cpu", "install-cage-12", 2, nil)}, wantErr: "has 2 charges"},
		{name: "an invoice group already invoiced", mutate: inGroup("install-cage-12", 3),
			extra: []client.Object{groupMember("cpu", "install-cage-12", 3, func(m *billingv1alpha1.Charge) {
				m.Status.Phase = billingv1alpha1.ChargePhaseInvoiced
			})}, wantErr: "already on an invoice"},
		{name: "an invoice group already being added", mutate: inGroup("install-cage-12", 3),
			extra: []client.Object{groupMember("cpu", "install-cage-12", 3, func(m *billingv1alpha1.Charge) {
				m.Status.Conditions = []metav1.Condition{{Type: billingv1alpha1.ChargeConditionOnInvoice, Status: metav1.ConditionTrue, Reason: "Adding"}}
			})}, wantErr: "already on an invoice"},
		{name: "a group of the same name on another account", mutate: inGroup("install-cage-12", 2), extra: []client.Object{
			groupMember("cpu", "install-cage-12", 2, func(m *billingv1alpha1.Charge) { m.Spec.BillingAccountRef.Name = "other" }),
			groupMember("gpu", "install-cage-12", 2, func(m *billingv1alpha1.Charge) { m.Spec.BillingAccountRef.Name = "other" }),
		}},
		{name: "not a real date", mutate: func(c *billingv1alpha1.Charge) {
			c.Spec.ServicePeriod = &billingv1alpha1.ServicePeriod{Start: "2026-02-30", End: "2026-03-01"}
		}, wantErr: "must be a date"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := tt.account
			if account == nil {
				account = chargeTestAccount(true)
			}
			objs := append([]client.Object{account, oneTime, usage, customerPrice}, tt.extra...)
			c := chargeTestClient(t, objs...)
			charge := customCharge()
			if tt.mutate != nil {
				tt.mutate(charge)
			}
			errs := ValidateChargeCreate(context.Background(), c, charge, chargeNow, ChargeOptions{DueDates: !tt.dueDatesOff})
			if tt.wantErr == "" {
				if len(errs) > 0 {
					t.Fatalf("unexpected errors: %v", errs)
				}
				return
			}
			if !strings.Contains(errs.ToAggregate().Error(), tt.wantErr) {
				t.Fatalf("got %v, want an error containing %q", errs, tt.wantErr)
			}
		})
	}
}

func TestValidateChargeUpdate(t *testing.T) {
	old := customCharge()
	same := old.DeepCopy()
	same.Finalizers = []string{"openmeter.billing.miloapis.com/charge"}
	if errs := ValidateChargeUpdate(old, same); len(errs) > 0 {
		t.Fatalf("a metadata-only update was refused: %v", errs)
	}
	changed := old.DeepCopy()
	changed.Spec.Quantity = "4"
	if errs := ValidateChargeUpdate(old, changed); len(errs) == 0 {
		t.Fatal("a spec change was accepted")
	}
}

func TestValidateChargeDelete(t *testing.T) {
	invoiced := func() *billingv1alpha1.Charge {
		c := customCharge()
		c.Status.Phase = billingv1alpha1.ChargePhaseInvoiced
		c.OwnerReferences = []metav1.OwnerReference{{APIVersion: billingv1alpha1.GroupVersion.String(), Kind: "BillingAccount", Name: "acme", UID: "acme-uid"}}
		return c
	}
	onInvoice := func(status metav1.ConditionStatus) *billingv1alpha1.Charge {
		c := customCharge()
		c.Status.Phase = billingv1alpha1.ChargePhaseScheduled
		c.OwnerReferences = []metav1.OwnerReference{{APIVersion: billingv1alpha1.GroupVersion.String(), Kind: "BillingAccount", Name: "acme", UID: "acme-uid"}}
		c.Status.Conditions = []metav1.Condition{{Type: billingv1alpha1.ChargeConditionOnInvoice, Status: status, Reason: "Added"}}
		return c
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "org-acme"}}
	now := metav1.Now()

	tests := []struct {
		name    string
		charge  *billingv1alpha1.Charge
		objs    []client.Object
		allowed bool
	}{
		{name: "a scheduled charge", charge: func() *billingv1alpha1.Charge {
			c := customCharge()
			c.Status.Phase = billingv1alpha1.ChargePhaseScheduled
			return c
		}(), objs: []client.Object{ns, chargeTestAccount(true)}, allowed: true},
		{name: "an invoiced charge", charge: invoiced(), objs: []client.Object{ns, chargeTestAccount(true)}},
		{name: "a scheduled charge held in billing", charge: onInvoice(metav1.ConditionFalse), objs: []client.Object{ns, chargeTestAccount(true)}, allowed: true},
		{name: "a scheduled charge on its invoice", charge: onInvoice(metav1.ConditionTrue), objs: []client.Object{ns, chargeTestAccount(true)}},
		{name: "a charge on its invoice whose account is deleting", charge: onInvoice(metav1.ConditionTrue), objs: []client.Object{ns, func() *billingv1alpha1.BillingAccount {
			a := chargeTestAccount(true)
			a.DeletionTimestamp = &now
			a.Finalizers = []string{"test"}
			return a
		}()}, allowed: true},
		{name: "an invoiced charge whose account is deleting", charge: invoiced(), objs: []client.Object{ns, func() *billingv1alpha1.BillingAccount {
			a := chargeTestAccount(true)
			a.DeletionTimestamp = &now
			a.Finalizers = []string{"test"}
			return a
		}()}, allowed: true},
		{name: "an invoiced charge whose account is gone", charge: invoiced(), objs: []client.Object{ns}, allowed: true},
		{name: "an invoiced charge whose account was replaced", charge: func() *billingv1alpha1.Charge {
			c := invoiced()
			c.OwnerReferences[0].UID = "old-acme-uid"
			return c
		}(), objs: []client.Object{ns, chargeTestAccount(true)}, allowed: true},
		{name: "an invoiced charge owned by a same-named account from another group", charge: func() *billingv1alpha1.Charge {
			c := invoiced()
			c.OwnerReferences = append(c.OwnerReferences, metav1.OwnerReference{APIVersion: "other.example.com/v1", Kind: "BillingAccount", Name: "acme", UID: "foreign-uid"})
			return c
		}(), objs: []client.Object{ns, chargeTestAccount(true)}},
		{name: "an invoiced charge with a second owner gone and its account live", charge: func() *billingv1alpha1.Charge {
			c := invoiced()
			c.OwnerReferences = append(c.OwnerReferences, metav1.OwnerReference{APIVersion: "v1", Kind: "Namespace", Name: "org-gone", UID: "org-gone-uid"})
			return c
		}(), objs: []client.Object{ns, chargeTestAccount(true)}},
		{name: "an invoiced charge in a terminating namespace", charge: invoiced(), objs: []client.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "org-acme", DeletionTimestamp: &now, Finalizers: []string{"kubernetes"}}},
			chargeTestAccount(true),
		}, allowed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateChargeDelete(context.Background(), chargeTestClient(t, tt.objs...), tt.charge)
			if tt.allowed != (len(errs) == 0) {
				t.Fatalf("allowed = %v, want %v (%v)", len(errs) == 0, tt.allowed, errs)
			}
		})
	}
}
