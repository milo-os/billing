// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"context"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

var staffLineNow = time.Date(2027, time.January, 20, 15, 0, 0, 0, time.UTC)

func staffDays(start, end string) *billingv1alpha1.BilledPeriod {
	s, err1 := time.Parse(time.DateOnly, start)
	e, err2 := time.Parse(time.DateOnly, end)
	if err1 != nil || err2 != nil {
		panic("bad date")
	}
	return &billingv1alpha1.BilledPeriod{Start: metav1.NewTime(s), End: metav1.NewTime(e)}
}

// remoteHands is a custom line staff add, complete.
func remoteHands(change ...func(*billingv1alpha1.InvoiceLine)) billingv1alpha1.InvoiceLine {
	l := billingv1alpha1.InvoiceLine{
		Source: billingv1alpha1.InvoiceLineSourceStaff, Description: "Remote hands",
		Quantity: "2", UnitAmount: "150.00", Amount: "300.00", Period: staffDays("2027-01-18", "2027-01-19"),
	}
	for _, c := range change {
		c(&l)
	}
	return l
}

func staffLineAccount() *billingv1alpha1.BillingAccount {
	return &billingv1alpha1.BillingAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "org-acme", Name: "acme", UID: "acme-uid"},
		Spec: billingv1alpha1.BillingAccountSpec{
			CurrencyCode: "USD", PaymentTerms: &billingv1alpha1.PaymentTerms{InvoiceDayOfMonth: 15},
		},
		Status: billingv1alpha1.BillingAccountStatus{Conditions: []metav1.Condition{{
			Type: billingv1alpha1.BillingAccountConditionInvoiceWriterReady, Status: metav1.ConditionTrue,
		}}},
	}
}

func staffLinePricing(name string, spec billingv1alpha1.ServicePricingSpec) *billingv1alpha1.ServicePricing {
	return &billingv1alpha1.ServicePricing{ObjectMeta: metav1.ObjectMeta{Namespace: "milo-system", Name: name}, Spec: spec}
}

func staffLineReader(t *testing.T, objs ...client.Object) client.Reader {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := billingv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func TestCompleteStaffLine(t *testing.T) {
	install := staffLinePricing("cross-connect-install-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, DisplayName: "Cross connect install", Amount: "300",
		PricingUnit: "each", SKU: "XC-INSTALL", Tax: &billingv1alpha1.PricingTax{Code: "txcd_10000000"},
	})
	untaxed := staffLinePricing("deposit-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "1000", Tax: &billingv1alpha1.PricingTax{Taxable: ptr.To(false)},
	})
	tests := []struct {
		name    string
		line    billingv1alpha1.InvoiceLine
		pricing *billingv1alpha1.ServicePricing
		want    billingv1alpha1.InvoiceLine
		wantErr string
	}{
		{
			name:    "from the price list",
			line:    billingv1alpha1.InvoiceLine{ServicePricing: install.Name, Quantity: "2"},
			pricing: install,
			want: billingv1alpha1.InvoiceLine{
				ServicePricing: install.Name, Description: "Cross connect install", Quantity: "2", UnitAmount: "300.00", Unit: "each",
				Amount: "600.00", SKU: "XC-INSTALL", TaxCode: "txcd_10000000", Period: staffDays("2027-01-15", "2027-02-15"),
			},
		},
		{
			name: "from the price list, with their own price, words and discount",
			line: billingv1alpha1.InvoiceLine{
				ServicePricing: install.Name, Description: "Install, cage 4", Quantity: "1", UnitAmount: "250", DiscountPercent: "10",
				TaxCode: "txcd_20000000", Period: staffDays("2027-01-18", "2027-01-19"), SKU: "SOMETHING-ELSE",
			},
			pricing: install,
			want: billingv1alpha1.InvoiceLine{
				ServicePricing: install.Name, Description: "Install, cage 4", Quantity: "1", UnitAmount: "250", Unit: "each", DiscountPercent: "10",
				Amount: "250.00", Discount: "25.00", SKU: "XC-INSTALL", TaxCode: "txcd_20000000", Period: staffDays("2027-01-18", "2027-01-19"),
			},
		},
		{
			name:    "from an item that's never taxed",
			line:    billingv1alpha1.InvoiceLine{ServicePricing: untaxed.Name, Quantity: "1", Period: staffDays("2027-01-18", "2027-01-19")},
			pricing: untaxed,
			want: billingv1alpha1.InvoiceLine{
				ServicePricing: untaxed.Name, Description: "deposit-v1", Quantity: "1", UnitAmount: "1000.00", Amount: "1000.00",
				TaxCode: billingv1alpha1.NontaxableTaxCode, Period: staffDays("2027-01-18", "2027-01-19"),
			},
		},
		{
			name: "a custom item, with an amount that isn't theirs to set",
			line: remoteHands(func(l *billingv1alpha1.InvoiceLine) {
				l.UnitAmount, l.Amount, l.SKU = "26.480729", "1.00", "RH"
			}),
			want: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.UnitAmount, l.Amount = "26.480729", "52.96" }),
		},
		{
			name: "a discount taken off again",
			line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Discount = "30.00" }), wantErr: "set discountPercent",
		},
		{name: "no quantity", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity = "" }), wantErr: "a quantity is required"},
		{name: "a fraction too fine", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity = "1.125" }), wantErr: "up to two decimal places"},
		{name: "no price", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.UnitAmount = "" }), wantErr: "a custom item needs a price"},
		{name: "money back", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.UnitAmount = "-50" }), wantErr: "not a negative line"},
		{
			name:    "an item that isn't there",
			line:    billingv1alpha1.InvoiceLine{ServicePricing: "gone-v1", Quantity: "1"},
			wantErr: `service pricing "gone-v1" doesn't exist`,
		},
		{
			name: "half a cent",
			line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity, l.UnitAmount = "0.5", "0.01" }), wantErr: "exactly half a cent",
		},
		{
			name:    "a discount in fractions of a cent",
			line:    remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity, l.UnitAmount, l.DiscountPercent = "1", "0.99", "33" }),
			wantErr: "isn't whole cents",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.line
			errs := CompleteStaffLine(&got, tt.pricing, "", staffDays("2027-01-15", "2027-02-15"), field.NewPath("spec", "lines").Index(0))
			assertErr(t, errs, tt.wantErr)
			if tt.wantErr == "" && !sameStaffLine(got, tt.want) {
				t.Errorf("line = %+v\nwant   %+v", got, tt.want)
			}
		})
	}
}

func TestChangedStaffLines(t *testing.T) {
	by := func(who string) func(*billingv1alpha1.InvoiceLine) {
		return func(l *billingv1alpha1.InvoiceLine) { l.AddedBy = who }
	}
	service := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
	old := invoiceDraft("", service, remoteHands(by("sam@example.com")), remoteHands(by("sam@example.com")))
	// One kept without saying who added it, one kept claiming someone else
	// did, one more the same, and one that's new.
	changed := invoiceDraft("", service, remoteHands(), remoteHands(by("alex@example.com")), remoteHands(),
		remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity = "3" }))
	got := ChangedStaffLines(old, changed)
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("changed = %v, want lines 3 and 4", got)
	}
	for _, i := range []int{1, 2} {
		if who := changed.Spec.Lines[i].AddedBy; who != "sam@example.com" {
			t.Errorf("line %d was added by %q, want who added it at first", i, who)
		}
	}
}

func TestValidateStaffLines(t *testing.T) {
	usage := staffLinePricing("cpu-v1", billingv1alpha1.ServicePricingSpec{ChargeType: billingv1alpha1.ChargeTypeUsage})
	theirs := staffLinePricing("other-rack-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Amount: "900", BasedOn: "rack",
	})
	untaxed := staffLinePricing("deposit-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, Tax: &billingv1alpha1.PricingTax{Taxable: ptr.To(false)},
	})
	install := staffLinePricing("rack-setup-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, Amount: "500", Locations: soldAt("chi-1", "us-central-1"),
		Tax: &billingv1alpha1.PricingTax{Code: "txcd_20020009", Location: billingv1alpha1.TaxLocationFacility},
	})
	at := func(location string) billingv1alpha1.InvoiceLine {
		return remoteHands(func(l *billingv1alpha1.InvoiceLine) {
			l.ServicePricing, l.TaxCode, l.Location = install.Name, "txcd_20020009", location
		})
	}
	taxed := staffLinePricing("remote-hands-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeOneTime, Tax: &billingv1alpha1.PricingTax{Code: "txcd_20030000"},
	})
	crossConnect := staffLinePricing("cross-connect-v1", billingv1alpha1.ServicePricingSpec{
		ChargeType: billingv1alpha1.ChargeTypeRecurring, Tax: &billingv1alpha1.PricingTax{Code: billingv1alpha1.NontaxableTaxCode},
	})
	reader := staffLineReader(t, usage, theirs, untaxed, install, taxed, crossConnect)
	tests := []struct {
		name    string
		line    billingv1alpha1.InvoiceLine
		wantErr string
	}{
		{name: "a custom item", line: remoteHands()},
		{name: "a usage price", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.ServicePricing = usage.Name }), wantErr: "needs a OneTime or Recurring one"},
		{name: "another customer's price", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.ServicePricing = theirs.Name }), wantErr: "a customer's own price"},
		{name: "an item that isn't there", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.ServicePricing = "gone-v1" }), wantErr: "Not found"},
		{name: "no description", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Description = " " }), wantErr: "a description is required"},
		{name: "a service key", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.ServiceKey = "rack" }), wantErr: "only lines billing writes"},
		{name: "a parent", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.ParentKey = "rack" }), wantErr: "only a child service's overage lines"},
		{name: "untaxed without saying why", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.TaxCode = billingv1alpha1.NontaxableTaxCode }), wantErr: "needs a note saying why"},
		{name: "untaxed, with why", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) {
			l.TaxCode, l.Note = billingv1alpha1.NontaxableTaxCode, "Reimbursed shipping"
		})},
		{name: "an item that's never taxed", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) {
			l.TaxCode, l.ServicePricing = billingv1alpha1.NontaxableTaxCode, untaxed.Name
		})},
		{name: "an item whose own tax code is nontaxable", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) {
			l.TaxCode, l.ServicePricing = billingv1alpha1.NontaxableTaxCode, crossConnect.Name
		})},
		{name: "a taxed item, untaxed without saying why", line: func() billingv1alpha1.InvoiceLine {
			l := remoteHands()
			l.TaxCode, l.ServicePricing = billingv1alpha1.NontaxableTaxCode, taxed.Name
			return l
		}(), wantErr: "needs a note saying why"},
		{name: "an item sold at certain places, at one", line: at("chi-1")},
		{name: "an item sold at certain places, nowhere", line: at(""), wantErr: "rack-setup-v1 is sold at chi-1, us-central-1; say which"},
		{name: "an item sold at certain places, at another", line: at("us-east-1"), wantErr: "isn't sold there"},
		{name: "a custom item at a place", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Location = "chi-1" }), wantErr: "only a catalog item sold at certain locations"},
		{name: "taxed at its facility, with another code", line: func() billingv1alpha1.InvoiceLine {
			l := at("chi-1")
			l.TaxCode = "txcd_10000000"
			return l
		}(), wantErr: "with its own tax code"},
		{name: "no service period", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Period = nil }), wantErr: "a service period is required"},
		{name: "part of a day", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) {
			l.Period.End = metav1.NewTime(l.Period.End.Add(time.Hour))
		}), wantErr: "must be midnight UTC"},
		{name: "the wrong year", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Period = staffDays("2007-01-01", "2007-02-01") }), wantErr: "more than 2 years ago"},
		{name: "backwards", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Period = staffDays("2027-02-01", "2027-01-01") }), wantErr: "must end after it starts"},
		{name: "five whole years", line: remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Period = staffDays("2027-01-01", "2032-01-01") })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErr(t, ValidateStaffLines(context.Background(), reader, invoiceDraft(""), invoiceDraft("", tt.line), staffLineAccount(), staffLineNow), tt.wantErr)
			// Already on the draft, it isn't checked again.
			assertErr(t, ValidateStaffLines(context.Background(), reader, invoiceDraft("", tt.line), invoiceDraft("", tt.line), staffLineAccount(), staffLineNow), "")
		})
	}
}

func TestValidateSeparateInvoice(t *testing.T) {
	draft := separate(billingv1alpha1.InvoiceDraftSendManual)
	draft.Namespace = "org-acme"
	eur, waiting := staffLineAccount(), staffLineAccount()
	eur.Spec.CurrencyCode = "EUR"
	waiting.Status.Conditions = nil
	taken := &billingv1alpha1.Invoice{ObjectMeta: metav1.ObjectMeta{Namespace: "org-acme", Name: draft.Name}}
	tests := []struct {
		name    string
		objs    []client.Object
		wantErr string
	}{
		{name: "an account that can be invoiced", objs: []client.Object{staffLineAccount()}},
		{name: "no account", wantErr: "Not found"},
		{name: "not in USD", objs: []client.Object{eur}, wantErr: "USD only"},
		{name: "not written to Stripe", objs: []client.Object{waiting}, wantErr: "can't be sent an invoice yet"},
		{name: "a name an invoice has", objs: []client.Object{staffLineAccount(), taken}, wantErr: "already has this name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := ValidateSeparateInvoice(context.Background(), staffLineReader(t, tt.objs...), draft)
			assertErr(t, errs, tt.wantErr)
		})
	}
}

func TestValidateInvoiceDraftDelete(t *testing.T) {
	draft := func(phase billingv1alpha1.InvoiceDraftPhase) *billingv1alpha1.InvoiceDraft {
		d := invoiceDraft(phase)
		d.Namespace, d.Spec.BillingAccountRef.Name = "org-acme", "acme"
		return d
	}
	account := staffLineReader(t, staffLineAccount())
	assertErr(t, ValidateInvoiceDraftDelete(context.Background(), account, draft(billingv1alpha1.InvoiceDraftPhaseDraft)), "")
	assertErr(t, ValidateInvoiceDraftDelete(context.Background(), account, draft(billingv1alpha1.InvoiceDraftPhaseSent)), "record of what was billed")
	assertErr(t, ValidateInvoiceDraftDelete(context.Background(), account, draft(billingv1alpha1.InvoiceDraftPhaseHeld)), "record of what was billed")
	// Its account is gone, so it goes too.
	assertErr(t, ValidateInvoiceDraftDelete(context.Background(), staffLineReader(t), draft(billingv1alpha1.InvoiceDraftPhaseSent)), "")
}

func TestValidateInvoiceDraftDueDate(t *testing.T) {
	card, terms := staffLineAccount(), staffLineAccount()
	terms.Status.PaymentArrangement = &billingv1alpha1.BillingAccountPaymentArrangement{Type: billingv1alpha1.BillingArrangementTypeInvoice}
	draft := draftDueIn(45, separate(billingv1alpha1.InvoiceDraftSendManual))
	assertErr(t, ValidateInvoiceDraftDueDate(draft, terms), "")
	assertErr(t, ValidateInvoiceDraftDueDate(draft, card), "isn't on payment terms")
	draft.Spec.DaysUntilDue = nil
	assertErr(t, ValidateInvoiceDraftDueDate(draft, card), "")
}

func TestStaffLineDefaultPeriod(t *testing.T) {
	entitlement := func(day int32, switched bool) *billingv1alpha1.BillingEntitlement {
		be := &billingv1alpha1.BillingEntitlement{
			ObjectMeta: metav1.ObjectMeta{Namespace: "org-acme", Name: "acme"},
			Spec: billingv1alpha1.BillingEntitlementSpec{
				BillingAccountRef: billingv1alpha1.BillingAccountRef{Name: "acme"}, InvoiceDay: day,
			},
		}
		if switched {
			be.Annotations = map[string]string{billingv1alpha1.BillingEntitlementInvoiceRunSwitchDateAnnotation: "2027-02-01"}
		}
		return be
	}
	// Moved to the 1st after the invoice on 15 January, so the period since
	// then is a short one.
	moved := entitlement(1, true)
	days := staffDays("2027-01-15", "2027-02-01")
	moved.Status.InvoiceSchedule = &billingv1alpha1.InvoiceSchedule{Day: 1, PeriodStart: days.Start, NextInvoiceDate: days.End}
	tests := []struct {
		name string
		objs []client.Object
		want *billingv1alpha1.BilledPeriod
	}{
		{name: "no entitlement", want: staffDays("2027-01-15", "2027-02-15")},
		{name: "OpenMeter bills it", objs: []client.Object{entitlement(1, false)}, want: staffDays("2027-01-15", "2027-02-15")},
		{name: "billing does, on another day", objs: []client.Object{entitlement(1, true)}, want: staffDays("2027-01-01", "2027-02-01")},
		{name: "its invoice day has just moved", objs: []client.Object{moved}, want: days},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := StaffLineDefaultPeriod(context.Background(), staffLineReader(t, tt.objs...), staffLineAccount(), staffLineNow)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Start.Equal(&tt.want.Start) || !got.End.Equal(&tt.want.End) {
				t.Errorf("period = %s to %s, want %s to %s", got.Start, got.End, tt.want.Start, tt.want.End)
			}
		})
	}
}

func TestRecordStaffLineChanges(t *testing.T) {
	hands := remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Discount = "30.00" })
	cable := remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Description, l.Amount = "Cable", "12.00" })
	more := remoteHands(func(l *billingv1alpha1.InvoiceLine) { l.Quantity, l.Amount = "3", "450.00" })
	service := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
	added, changed, removed := billingv1alpha1.EventReasonInvoiceLineAdded, billingv1alpha1.EventReasonInvoiceLineChanged, billingv1alpha1.EventReasonInvoiceLineRemoved
	tests := []struct {
		name     string
		old, new *billingv1alpha1.InvoiceDraft
		want     []StaffLineChange
	}{
		{name: "a new invoice", new: invoiceDraft("", hands), want: []StaffLineChange{{added, "sam", "Remote hands", "270.00"}}},
		{name: "a line added", old: invoiceDraft("", service, hands), new: invoiceDraft("", service, hands, cable), want: []StaffLineChange{{added, "sam", "Cable", "12.00"}}},
		{name: "one of two the same removed", old: invoiceDraft("", hands, hands), new: invoiceDraft("", hands), want: []StaffLineChange{{removed, "sam", "Remote hands", "270.00"}}},
		{name: "a line changed", old: invoiceDraft("", hands, cable), new: invoiceDraft("", more, cable), want: []StaffLineChange{{changed, "sam", "Remote hands", "450.00"}}},
		{name: "one changed and one removed", old: invoiceDraft("", hands, cable), new: invoiceDraft("", more), want: []StaffLineChange{{changed, "sam", "Remote hands", "450.00"}, {removed, "sam", "Cable", "12.00"}}},
		{name: "billing's own lines", old: invoiceDraft("", service, hands), new: invoiceDraft("", hands)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := RecordStaffLineChanges(tt.old, tt.new, ChangedStaffLines(tt.old, tt.new), "sam"); err != nil {
				t.Fatal(err)
			}
			got, err := StaffLineChanges(tt.new)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("changes = %+v (%v), want %+v", got, err, tt.want)
			}
		})
	}
}
