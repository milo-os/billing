// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

func (f *fakeAPI) projectOrganization(_ context.Context, project string) (string, error) {
	p, ok := f.projects[project]
	if !ok {
		return "", fmt.Errorf("project %s not found", project)
	}
	return p[0], nil
}

func (f *fakeAPI) billingAccounts(_ context.Context, org string) ([]billingv1alpha1.BillingAccount, error) {
	return f.accounts[org], nil
}

func (f *fakeAPI) projectBillingAccount(_ context.Context, org, project string) (*billingv1alpha1.BillingAccount, error) {
	for i, a := range f.accounts[org] {
		if a.Name == f.projects[project][1] {
			return &f.accounts[org][i], nil
		}
	}
	return nil, nil
}

func (f *fakeAPI) paymentMethods(_ context.Context, org, account string) ([]billingv1alpha1.PaymentMethod, error) {
	f.read = [2]string{org, account}
	return f.methods, nil
}

func (f *fakeAPI) invoices(_ context.Context, org, account string) ([]billingv1alpha1.Invoice, error) {
	f.read = [2]string{org, account}
	return f.invs, nil
}

func (f *fakeAPI) creditGrants(_ context.Context, org, account string) ([]billingv1alpha1.CreditGrant, error) {
	f.read = [2]string{org, account}
	return f.grants, f.grantsErr
}

func (f *fakeAPI) balance(_ context.Context, org, account string) (*usagev1alpha1.BillingAccountBalance, error) {
	f.read = [2]string{org, account}
	if f.balanceErr != nil {
		return nil, f.balanceErr
	}
	return f.bal, nil
}

func at(y int, m time.Month, d int) metav1.Time { return metav1.NewTime(date(y, m, d)) }

// billingAPI has organization acme with one billing account on a contract,
// billed to project web, and organization globex with two accounts.
func billingAPI() *fakeAPI {
	main := billingv1alpha1.BillingAccount{}
	main.Name = "acme-main"
	main.Annotations = map[string]string{displayNameAnnotation: "Acme"}
	main.Spec.CurrencyCode = "USD"
	main.Spec.PaymentTerms = &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 1, NetDays: 30}
	main.Spec.DefaultPaymentMethodRef = &billingv1alpha1.DefaultPaymentMethodRef{Name: "pm-card"}
	main.Spec.ContactInfo = &billingv1alpha1.BillingContactInfo{Email: "billing@acme.example"}
	main.Status.Phase = billingv1alpha1.BillingAccountPhaseReady
	main.Status.LinkedProjectsCount = 2
	main.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Message: "Billing account is active."}}
	main.Status.Discounts = []billingv1alpha1.BillingAccountDiscount{
		{Name: "egress-v1", DisplayName: "ALB Egress", Percentage: 20},
		{Name: "server-v1", DisplayName: "Dedicated server", Percentage: 10},
		{Name: "requests-v1", DisplayName: "ALB Requests", Percentage: 0},
	}
	due := at(2029, time.January, 18)
	main.Status.Contract = &billingv1alpha1.BillingAccountContract{
		StartsAt: at(2026, time.April, 18), BillingDayOfMonth: 18, BillingDay: billingv1alpha1.ContractBillingDayStartDate, UsageBilled: true,
		Term: &billingv1alpha1.BillingAccountContractTerm{
			Months: 36, AtEnd: billingv1alpha1.ContractTermAtEndRenew, RenewMonths: 12, Phase: billingv1alpha1.ContractTermPhaseInTerm,
			CurrentTermStartsAt: at(2026, time.April, 18), EndsAt: at(2029, time.April, 18), RenewalDueAt: &due,
		},
		Fees: []billingv1alpha1.BillingAccountContractFee{{
			Name: "server-v1", DisplayName: "Dedicated server", SKU: "SKU-SRV-001", ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Interval: billingv1alpha1.ChargeIntervalMonthly, BillingTiming: billingv1alpha1.BillingTimingInAdvance,
			Amount: "1200.00", Quantity: 2, Currency: "USD",
		}},
	}
	main.Status.Prices = []billingv1alpha1.BillingAccountPrice{
		{Name: "server-v1", DisplayName: "Dedicated server", SKU: "SKU-SRV-001", ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Interval: billingv1alpha1.ChargeIntervalMonthly, Amount: "1200.00", Quantity: 2, Currency: "USD", DiscountPercentage: 10},
		{Name: "egress-v1", DisplayName: "ALB Egress", SKU: "SKU-NET-002", ServiceRef: "networking.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeUsage,
			Currency: "USD", Metric: "networking.datumapis.com/gateway/egress-bytes", PricingUnit: "GB", DiscountPercentage: 20,
			Rates: []billingv1alpha1.PricingRate{{Tiered: []billingv1alpha1.PricingTierBand{{UpTo: "200", Rate: "0"}, {Rate: "0.05"}}}}},
		{Name: "cpu-v1", DisplayName: "Compute vCPU", SKU: "SKU-CMP-001", ServiceRef: "compute.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeUsage,
			Currency: "USD", Metric: "compute.datumapis.com/instance/cpu-seconds", PricingUnit: "vcpu-second",
			Rates: []billingv1alpha1.PricingRate{{Flat: "0.000014"}}},
	}

	east, west := billingv1alpha1.BillingAccount{}, billingv1alpha1.BillingAccount{}
	east.Name, west.Name = "globex-east", "globex-west"
	east.Spec.CurrencyCode, west.Spec.CurrencyCode = "USD", "USD"
	east.Status.Phase, west.Status.Phase = billingv1alpha1.BillingAccountPhaseReady, billingv1alpha1.BillingAccountPhaseArchived

	card := billingv1alpha1.PaymentMethod{}
	card.Name = "pm-card"
	card.Spec.DisplayName = "Company card"
	card.Status.Phase = billingv1alpha1.PaymentMethodPhaseActive
	card.Status.Details = &billingv1alpha1.PaymentMethodDetails{
		Type: billingv1alpha1.PaymentMethodInstrumentTypeCard,
		Card: &billingv1alpha1.PaymentMethodCardDetails{Brand: "visa", Last4: "4242", ExpiryMonth: 10, ExpiryYear: 2030, IssuerIdentificationNumber: "424242"},
	}
	old := billingv1alpha1.PaymentMethod{}
	old.Name = "pm-old"
	old.Status.Phase = billingv1alpha1.PaymentMethodPhaseFailed
	old.Status.FailureMessage = "Your card was declined."
	old.Status.Details = &billingv1alpha1.PaymentMethodDetails{
		Type: billingv1alpha1.PaymentMethodInstrumentTypeCard,
		Card: &billingv1alpha1.PaymentMethodCardDetails{Brand: "mastercard", Last4: "4444", ExpiryMonth: 9, ExpiryYear: 2026},
	}

	invoice := func(name, number string, month time.Month, phase billingv1alpha1.InvoicePhase, due string) billingv1alpha1.Invoice {
		inv := billingv1alpha1.Invoice{}
		inv.Name = name
		inv.Annotations = map[string]string{"openmeter.miloapis.com/invoiceId": "inv_" + name}
		inv.Spec.Period.Start, inv.Spec.Period.End = at(2026, month, 18), at(2026, month+1, 18)
		inv.Status.Phase, inv.Status.Number, inv.Status.CurrencyCode = phase, number, "USD"
		inv.Status.Total, inv.Status.AmountDue = "2400.00", due
		inv.Status.DocumentURI = "https://invoice.stripe.com/i/" + name
		d := at(2026, month+2, 17)
		inv.Status.DueDate = &d
		return inv
	}

	welcome := billingv1alpha1.CreditGrant{}
	welcome.Name = "welcome"
	welcome.Spec.Amount, welcome.Spec.Currency, welcome.Spec.Reason, welcome.Spec.Description = "500.00", "USD", billingv1alpha1.CreditGrantReasonPromotional, "Welcome credit"
	welcome.Status.Phase = billingv1alpha1.CreditGrantPhaseActive
	expired := billingv1alpha1.CreditGrant{}
	expired.Name = "spring"
	expired.Spec.Amount, expired.Spec.Currency, expired.Spec.Reason = "25.00", "USD", billingv1alpha1.CreditGrantReasonGoodwill
	expired.Status.Phase = billingv1alpha1.CreditGrantPhaseExpired

	expires := at(2027, time.January, 1)
	bal := &usagev1alpha1.BillingAccountBalance{}
	bal.Status = usagev1alpha1.BillingAccountBalanceStatus{
		RetrievedAt: metav1.NewTime(testNow), Currency: "USD",
		Balance: usagev1alpha1.AccountBalanceSummary{CreditRemaining: "80.00", AmountOwed: "2400.00"},
		Forecast: usagev1alpha1.AccountBalanceForecast{
			PeriodStart: at(2026, time.October, 18), PeriodEnd: at(2026, time.November, 18),
			EstimatedSpend: "60.00", EstimatedCreditUsed: "60.00", EstimatedAmountDue: "0.00", EstimatedCreditRemaining: "20.00",
		},
		Grants: []usagev1alpha1.BillingAccountBalanceGrant{{Name: "welcome", Amount: "500.00", Used: "420.00", Remaining: "80.00", ExpiresAt: &expires}},
	}

	return &fakeAPI{
		accounts: map[string][]billingv1alpha1.BillingAccount{"acme": {main}, "globex": {east, west}},
		projects: map[string][2]string{"web": {"acme", "acme-main"}, "lab": {"acme", ""}, "shop": {"globex", "globex-west"}},
		methods:  []billingv1alpha1.PaymentMethod{card, old},
		invs: []billingv1alpha1.Invoice{
			invoice("aug", "1042-0001", time.August, billingv1alpha1.InvoicePhasePaid, "0"),
			invoice("sep", "1042-0002", time.September, billingv1alpha1.InvoicePhaseOpen, "2400.00"),
		},
		grants: []billingv1alpha1.CreditGrant{welcome, expired},
		bal:    bal,
	}
}

// billing runs `datumctl billing <args>` against client.
func billing(t *testing.T, client *fakeAPI, args ...string) (string, error) {
	t.Helper()
	t.Setenv("DATUM_ORG", "")
	t.Setenv("DATUM_PROJECT", "")
	var out bytes.Buffer
	root := newRootCommand(&out, func() (api, error) { return client, nil })
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func mustBilling(t *testing.T, client *fakeAPI, args ...string) string {
	t.Helper()
	out, err := billing(t, client, args...)
	if err != nil {
		t.Fatalf("datumctl billing %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func wantAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

// Nothing a command prints may carry a SKU, a contact detail or more of a
// card than identifies it.
func wantNoLeaks(t *testing.T, out string) {
	t.Helper()
	for _, leak := range []string{"SKU-", "sku", "billing@acme.example", "424242"} {
		if strings.Contains(out, leak) {
			t.Errorf("output leaks %q:\n%s", leak, out)
		}
	}
}

func TestResolveAccount(t *testing.T) {
	cases := []struct {
		name    string
		scope   usagereport.Scope
		account string
		want    [2]string // organization, account
		usage   bool
		err     string
	}{
		{name: "a project's bound account", scope: usagereport.Scope{Org: "acme", Project: "web"}, want: [2]string{"acme", "acme-main"}},
		{name: "the project's own organization wins over the context's", scope: usagereport.Scope{Org: "acme", Project: "shop"}, want: [2]string{"globex", "globex-west"}},
		{name: "a project without an organization flag", scope: usagereport.Scope{Project: "web"}, want: [2]string{"acme", "acme-main"}},
		{name: "an unbound project", scope: usagereport.Scope{Org: "acme", Project: "lab"}, err: "project lab isn't billed to a billing account yet"},
		{name: "an organization's only account", scope: usagereport.Scope{Org: "acme"}, want: [2]string{"acme", "acme-main"}},
		{name: "several accounts need --account", scope: usagereport.Scope{Org: "globex"}, usage: true, err: "organization globex has 2 billing accounts; choose one with --account"},
		{name: "--account picks one", scope: usagereport.Scope{Org: "globex"}, account: "globex-east", want: [2]string{"globex", "globex-east"}},
		{name: "--account wins over the project's binding", scope: usagereport.Scope{Org: "globex", Project: "shop"}, account: "globex-east", want: [2]string{"globex", "globex-east"}},
		{name: "an unknown --account", scope: usagereport.Scope{Org: "globex"}, account: "nope", usage: true, err: `no billing account named "nope"`},
		{name: "no account at all", scope: usagereport.Scope{Org: "initech"}, err: "organization initech has no billing account"},
	}
	for _, c := range cases {
		got, err := resolveAccount(context.Background(), billingAPI(), c.scope, c.account)
		if c.err != "" {
			var usageErr *usageError
			if err == nil || !strings.Contains(err.Error(), c.err) || errors.As(err, &usageErr) != c.usage {
				t.Errorf("%s: err = %v, want %q (usage error: %v)", c.name, err, c.err, c.usage)
			}
			continue
		}
		if err != nil || got.org != c.want[0] || got.account.Name != c.want[1] {
			t.Errorf("%s: got %s/%v, %v; want %v", c.name, got.org, got.account, err, c.want)
		}
	}

	// The choices are listed, with anything that isn't ready marked.
	_, err := resolveAccount(context.Background(), billingAPI(), usagereport.Scope{Org: "globex"}, "")
	if !strings.Contains(err.Error(), "\n  globex-east\n  globex-west [Archived]") {
		t.Errorf("choices = %v", err)
	}
}

func TestAccountCommand(t *testing.T) {
	client := billingAPI()
	var out bytes.Buffer
	target, err := resolveAccount(context.Background(), client, usagereport.Scope{Org: "acme", Project: "web"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runAccount(context.Background(), &out, client, target, "table", testNow); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	wantAll(t, got,
		"Billing account acme-main (Acme), organization acme",
		"Status:", "Ready: Billing account is active.",
		"Billing cycle:", "18 Oct - 18 Nov 2026", // the contract's day, not the invoice day
		"Invoiced monthly on the 1st, due in 30 days",
		"Visa ending 4242, expires 10/2030 (Active)",
		"Discounts on 2 of the account's 3 prices", "20% off ALB Egress",
		"Contract since 18 April 2026, with 1 fixed fee, plus usage at the account's rates. 36-month term, until 18 April 2029. "+
			"Then it renews for 12 months at a time, at the same prices.",
		"Bills on the 18th of each month, the day it starts.",
		"FEE", "Dedicated server", "$2,400 / month (2 × $1,200)", "10% off: $2,160 / month", "In advance",
	)
	wantNoLeaks(t, got)
	if strings.Contains(got, "account manager") {
		t.Errorf("the renewal notice is for the last 90 days of the term:\n%s", got)
	}

	// From 90 days before the term ends, the notice shows.
	out.Reset()
	if err := runAccount(context.Background(), &out, client, target, "table", date(2029, time.February, 1)); err != nil {
		t.Fatal(err)
	}
	wantAll(t, out.String(), "contact your account manager")
}

func TestAccountCommandShowsServices(t *testing.T) {
	client := billingAPI()
	target, err := resolveAccount(context.Background(), client, usagereport.Scope{Org: "acme", Project: "web"}, "")
	if err != nil {
		t.Fatal(err)
	}
	at := func(y int, m time.Month, d int) *metav1.Time { return &metav1.Time{Time: date(y, m, d)} }
	rack := billingv1alpha1.BillingAccountService{
		Key: "rack-dallas", DisplayName: "Colocation Rack", ServiceRef: "colocation.datumapis.com", ChargeType: billingv1alpha1.ChargeTypeRecurring,
		Quantity: 2, PricingUnit: "rack", Currency: "USD", Amount: "1000.00", Interval: billingv1alpha1.ChargeIntervalMonthly,
		Location: &billingv1alpha1.ServiceLocation{Name: "us-central-1", DisplayName: "Dallas"},
		StartsAt: at(2026, time.September, 1), NextRenewalAt: at(2027, time.January, 1), DiscountPercentage: 10,
	}
	third := *rack.DeepCopy()
	third.Key, third.Quantity, third.DiscountPercentage = "rack-chicago", 1, 0
	third.Location = &billingv1alpha1.ServiceLocation{Name: "us-central-2", DisplayName: "Chicago"}
	third.StartsAt, third.NextRenewalAt = at(2027, time.February, 10), at(2027, time.February, 10)
	setup := billingv1alpha1.BillingAccountService{Key: "setup", DisplayName: "Rack Setup", ChargeType: billingv1alpha1.ChargeTypeOneTime, Currency: "USD", Amount: "500.00"}
	account := target.account.DeepCopy()
	account.Status.Services = []billingv1alpha1.BillingAccountService{setup, rack, third}
	target.account = account

	var out bytes.Buffer
	if err := runAccount(context.Background(), &out, client, target, "table", testNow); err != nil {
		t.Fatal(err)
	}
	_, services, _ := strings.Cut(out.String(), "\nServices\n")
	want := `SERVICE           LOCATION   PRICE                                DISCOUNT                  RENEWS              LAST DAY
Colocation Rack   Chicago    $1,000 / month (1 × $1,000 / rack)   —                         starts 2027-02-10   —
Colocation Rack   Dallas     $2,000 / month (2 × $1,000 / rack)   10% off: $1,800 / month   2027-01-01          —
Rack Setup        —          $500                                 —                         charged once        —
`
	if services != want {
		t.Errorf("services:\n%s\nwant:\n%s", services, want)
	}
	// They say what the contract did.
	if strings.Contains(out.String(), "Contract") {
		t.Errorf("shows a contract as well:\n%s", out.String())
	}
}

func TestAccountCommandAsJSONAndYAML(t *testing.T) {
	out := mustBilling(t, billingAPI(), "account", "--org", "acme", "-o", "json")
	var summary usagereport.AccountSummary
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatalf("not an account summary: %v\n%s", err, out)
	}
	if summary.Name != "acme-main" || summary.Contract == nil || summary.Contract.Term.EndsAt != "2029-04-18" || summary.DefaultPaymentMethod.Card.Last4 != "4242" {
		t.Errorf("summary = %+v", summary)
	}
	wantNoLeaks(t, out)

	out = mustBilling(t, billingAPI(), "account", "--org", "acme", "-o", "yaml")
	summary = usagereport.AccountSummary{}
	if err := yaml.Unmarshal([]byte(out), &summary); err != nil || summary.Name != "acme-main" || len(summary.Contract.Fees) != 1 {
		t.Errorf("yaml: %v\n%s", err, out)
	}
	wantNoLeaks(t, out)
}

func TestAccountCommandsUseTheScope(t *testing.T) {
	// A project in another organization than the context's is read in its own.
	client := billingAPI()
	client.methods = nil
	mustBilling(t, client, "payment-methods", "--org", "acme", "--project", "shop")
	if client.read != [2]string{"globex", "globex-west"} {
		t.Errorf("read = %v", client.read)
	}

	_, err := billing(t, billingAPI(), "invoices", "--org", "globex")
	var usageErr *usageError
	if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "--account") {
		t.Errorf("got %v, want a usage error naming --account", err)
	}

	client = billingAPI()
	mustBilling(t, client, "invoices", "--org", "globex", "--account", "globex-east")
	if client.read != [2]string{"globex", "globex-east"} {
		t.Errorf("read = %v", client.read)
	}
}

func TestInvoicesCommand(t *testing.T) {
	out := mustBilling(t, billingAPI(), "invoices", "--org", "acme")
	wantAll(t, out,
		"Invoices for billing account acme-main (Acme)",
		"NUMBER", "AMOUNT DUE", "LINK",
		"1042-0002", "2026-09-18 to 2026-10-18", "Open", "$2,400.00", "2026-11-17", "https://invoice.stripe.com/i/sep",
		"1042-0001", "Paid",
	)
	if strings.Index(out, "1042-0002") > strings.Index(out, "1042-0001") {
		t.Errorf("invoices should be newest first:\n%s", out)
	}

	out = mustBilling(t, billingAPI(), "invoices", "--org", "acme", "--status", "paid")
	if strings.Contains(out, "1042-0002") || !strings.Contains(out, "1042-0001") {
		t.Errorf("--status paid:\n%s", out)
	}

	out = mustBilling(t, billingAPI(), "invoices", "--org", "acme", "--limit", "1")
	if strings.Contains(out, "1042-0001") || !strings.Contains(out, "1 older invoice hidden; use --limit 0 to show it.") {
		t.Errorf("--limit 1:\n%s", out)
	}

	out = mustBilling(t, billingAPI(), "invoices", "--org", "acme", "--status", "Void")
	wantAll(t, out, "No Void invoices.")

	out = mustBilling(t, billingAPI(), "invoices", "--org", "acme", "-o", "json")
	var list invoiceList
	if err := json.Unmarshal([]byte(out), &list); err != nil || list.BillingAccount != "acme-main" || len(list.Invoices) != 2 || list.Invoices[0].Number != "1042-0002" {
		t.Errorf("json: %v\n%s", err, out)
	}

	for _, args := range [][]string{{"--status", "Unpaid"}, {"--limit", "-1"}} {
		_, err := billing(t, billingAPI(), append([]string{"invoices", "--org", "acme"}, args...)...)
		var usageErr *usageError
		if !errors.As(err, &usageErr) {
			t.Errorf("%v: got %v, want a usage error", args, err)
		}
	}
}

func TestPaymentMethodsCommand(t *testing.T) {
	// The second card expired in September 2026 and was declined.
	out := mustBilling(t, billingAPI(), "payment-methods", "--org", "acme")
	wantAll(t, out,
		"Payment methods for billing account acme-main (Acme)",
		"Company card", "Visa ending 4242, expires 10/2030", "Active", "default",
		"pm-old", "Mastercard ending 4444, expired 09/2026", "Failed",
		"pm-old: Your card was declined.",
	)
	wantNoLeaks(t, out)

	out = mustBilling(t, billingAPI(), "payment-methods", "--org", "acme", "-o", "json")
	var list paymentMethodList
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.PaymentMethods) != 2 || !list.PaymentMethods[0].Default {
		t.Errorf("json: %v\n%s", err, out)
	}
	wantNoLeaks(t, out)

	client := billingAPI()
	client.methods = nil
	wantAll(t, mustBilling(t, client, "payment-methods", "--org", "acme"), "No payment methods.")
}

func TestPricesCommand(t *testing.T) {
	out := mustBilling(t, billingAPI(), "prices", "--org", "acme")
	wantAll(t, out,
		"Prices for billing account acme-main (Acme), before discounts and taxes",
		"SERVICE", "PRICE", "DISCOUNT",
		"Contract", "Dedicated server", "$2,400 / month (2 × $1,200), billed in advance", "10% off: $2,160 / month",
		"Compute", "Compute vCPU", "$0.0504 per vCPU per hour",
		"Networking", "ALB Egress", "0 – 200 GB: Free", "200 GB+: $0.05 per GB", "20% off",
		"Discounts on 2 of the account's 3 prices.",
	)
	wantNoLeaks(t, out)

	out = mustBilling(t, billingAPI(), "prices", "--org", "acme", "--search", "egress")
	if strings.Contains(out, "Compute vCPU") || !strings.Contains(out, "ALB Egress") {
		t.Errorf("--search egress:\n%s", out)
	}
	out = mustBilling(t, billingAPI(), "prices", "--org", "acme", "--type", "fees")
	if strings.Contains(out, "ALB Egress") || !strings.Contains(out, "Dedicated server") {
		t.Errorf("--type fees:\n%s", out)
	}
	wantAll(t, mustBilling(t, billingAPI(), "prices", "--org", "acme", "--search", "gpu"), "No prices match.")

	out = mustBilling(t, billingAPI(), "prices", "--org", "acme", "--type", "usage", "-o", "json")
	var list priceList
	if err := json.Unmarshal([]byte(out), &list); err != nil || list.Currency != "USD" || len(list.Prices) != 2 || list.Prices[0].Name != "Compute vCPU" {
		t.Errorf("json: %v\n%s", err, out)
	}
	wantNoLeaks(t, out)

	// An account without a published plan has nothing to list.
	wantAll(t, mustBilling(t, billingAPI(), "prices", "--org", "globex", "--account", "globex-east"), "prices aren't published yet")

	_, err := billing(t, billingAPI(), "prices", "--org", "acme", "--type", "rates")
	var usageErr *usageError
	if !errors.As(err, &usageErr) {
		t.Errorf("--type rates: got %v, want a usage error", err)
	}
}

func TestCreditsCommand(t *testing.T) {
	out := mustBilling(t, billingAPI(), "credits", "--org", "acme")
	wantAll(t, out,
		"Credits and balance for billing account acme-main (Acme), as of 2026-10-21 12:00:00 UTC",
		"Credit remaining:", "$80.00",
		"Owed on issued invoices:", "$2,400.00",
		"Current billing period (18 Oct - 18 Nov 2026), estimated",
		"Usage so far:", "$60.00", "Due if invoiced now:", "$0", "Credit left after:", "$20.00",
		"CREDIT", "REMAINING", "EXPIRES",
		"welcome", "Promotional", "$500.00", "$420.00", "2027-01-01", "Active", "Welcome credit",
		"1 expired, voided or failed credit hidden; use --all to show it.",
	)
	if strings.Contains(out, "spring") {
		t.Errorf("an expired credit is hidden without --all:\n%s", out)
	}

	out = mustBilling(t, billingAPI(), "credits", "--org", "acme", "--all")
	if !strings.Contains(out, "spring") || !strings.Contains(out, "Expired") || strings.Contains(out, "hidden") {
		t.Errorf("--all:\n%s", out)
	}

	out = mustBilling(t, billingAPI(), "credits", "--org", "acme", "-o", "json")
	var got creditBalance
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.BillingAccount != "acme-main" || got.CreditRemaining != "$80.00" || len(got.Credits) != 1 {
		t.Errorf("json: %v\n%s", err, out)
	}

	// Without the live balance, the grants are still listed.
	client := billingAPI()
	client.balanceErr = errors.New("the billing service is unavailable; try again shortly")
	out = mustBilling(t, client, "credits", "--org", "acme")
	wantAll(t, out, "The live balance couldn't be read (the billing service is unavailable; try again shortly)", "welcome", "$500.00")
	if strings.Contains(out, "Credit remaining") {
		t.Errorf("no balance to show:\n%s", out)
	}

	client.grantsErr = errors.New("forbidden")
	if _, err := billing(t, client, "credits", "--org", "acme"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("with neither read: %v", err)
	}
}

func TestInvoicesCommandShowsAlphanumericNumbersAsAssigned(t *testing.T) {
	api := billingAPI()
	api.invs[0].Status.Number = "DATUM-0042"
	api.invs[1].Status.Number = "inv_7a/B-0002"
	api.invs[1].Status.Conditions = []metav1.Condition{{
		Type: "Ready", Status: metav1.ConditionFalse, Reason: "CurrencyMismatch", Message: "Currency does not match.",
	}}

	out := mustBilling(t, api, "invoices", "--org", "acme")
	wantAll(t, out, "DATUM-0042", "inv_7a/B-0002", "Invoice inv_7a/B-0002: Currency does not match.")

	out = mustBilling(t, api, "invoices", "--org", "acme", "-o", "json")
	var list invoiceList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	got := []string{list.Invoices[0].Number, list.Invoices[1].Number}
	if got[0] != "inv_7a/B-0002" || got[1] != "DATUM-0042" {
		t.Errorf("json numbers = %q, want them unchanged", got)
	}
}
