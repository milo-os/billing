// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

var testNow = time.Date(2026, time.October, 21, 12, 0, 0, 0, time.UTC)

type fakeAPI struct {
	scope  usagereport.Scope
	spec   usagev1alpha1.UsageQuerySpec
	status usagev1alpha1.UsageQueryStatus
	defs   []billingv1alpha1.MeterDefinition
	terms  *billingv1alpha1.PaymentTerms
	err    error

	// Billing accounts by organization, and what belongs to them.
	accounts map[string][]billingv1alpha1.BillingAccount
	// projects maps a project to its organization and the account it is
	// bound to ("" for none).
	projects map[string][2]string
	methods  []billingv1alpha1.PaymentMethod
	invs     []billingv1alpha1.Invoice
	grants   []billingv1alpha1.CreditGrant
	bal      *usagev1alpha1.BillingAccountBalance
	// balanceErr and grantsErr fail those reads.
	balanceErr, grantsErr error
	// read records the organization and account the last account read was for.
	read [2]string
	// priceList is the public PriceList (nil: not published), and
	// priceListErr fails reading it. priceListReads counts the reads.
	priceList      *billingv1alpha1.PriceList
	priceListErr   error
	priceListReads int
}

func (f *fakeAPI) queryUsage(_ context.Context, s usagereport.Scope, spec usagev1alpha1.UsageQuerySpec) (*usagev1alpha1.UsageQuery, error) {
	f.scope, f.spec = s, spec
	if f.err != nil {
		return nil, f.err
	}
	return &usagev1alpha1.UsageQuery{Spec: spec, Status: f.status}, nil
}

func (f *fakeAPI) listMeterDefinitions(context.Context) ([]billingv1alpha1.MeterDefinition, error) {
	return f.defs, nil
}

func (f *fakeAPI) cycleAccount(context.Context, usagereport.Scope) *billingv1alpha1.BillingAccount {
	return &billingv1alpha1.BillingAccount{Spec: billingv1alpha1.BillingAccountSpec{PaymentTerms: f.terms}}
}

func meterDef(name, meterName, display, unit, aggregation string, dims ...string) billingv1alpha1.MeterDefinition {
	d := billingv1alpha1.MeterDefinition{}
	d.Name = name
	d.Spec.MeterName = meterName
	d.Spec.DisplayName = display
	d.Spec.Phase = billingv1alpha1.PhasePublished
	d.Spec.Measurement.Unit = unit
	d.Spec.Measurement.Aggregation = billingv1alpha1.MeterAggregation(aggregation)
	d.Spec.Measurement.Dimensions = dims
	return d
}

func point(day int, value string) usagev1alpha1.UsagePoint {
	start := time.Date(2026, time.October, day, 0, 0, 0, 0, time.UTC)
	return usagev1alpha1.UsagePoint{Start: metav1.NewTime(start), End: metav1.NewTime(start.AddDate(0, 0, 1)), Value: value}
}

// sampleAPI has three meters: memory with usage and spend, egress with a
// region breakdown, and DNS queries with no usage.
func sampleAPI() *fakeAPI {
	return &fakeAPI{
		defs: []billingv1alpha1.MeterDefinition{
			meterDef("memory", "compute.datumapis.com/instance/memory-seconds", "Memory Seconds", "By.s", "Sum"),
			meterDef("egress", "networking.datumapis.com/gateway/egress-bytes", "ALB Egress", "By", "Sum", "region"),
			meterDef("queries", "dns.networking.miloapis.com/zone/queries", "DNS Queries", "{query}", "Sum"),
		},
		status: usagev1alpha1.UsageQueryStatus{
			BillingAccounts: []usagev1alpha1.BillingAccountReference{{Name: "acme-main"}},
			Spend:           &usagev1alpha1.UsageSpend{Amount: "1.75", Currency: "USD"},
			Meters: []usagev1alpha1.MeterUsage{
				{
					MeterDefinition: "memory", MeterName: "compute.datumapis.com/instance/memory-seconds",
					Unit: "By.s", Aggregation: "Sum",
					Spend: &usagev1alpha1.UsageSpend{Amount: "1.70", Currency: "USD"},
					Groupings: []usagev1alpha1.UsageGroupingResult{
						{Series: []usagev1alpha1.UsageSeries{{Total: "1352914698240000", Points: []usagev1alpha1.UsagePoint{point(1, "1352914698240000")}}}},
					},
				},
				{
					MeterDefinition: "egress", MeterName: "networking.datumapis.com/gateway/egress-bytes",
					Unit: "By", Aggregation: "Sum",
					Spend: &usagev1alpha1.UsageSpend{Amount: "0.05", Currency: "USD"},
					Groupings: []usagev1alpha1.UsageGroupingResult{
						{Series: []usagev1alpha1.UsageSeries{{Total: "283115520", Points: []usagev1alpha1.UsagePoint{point(1, "104857600"), point(2, "178257920")}}}},
						{GroupBy: []string{"region"}, Series: []usagev1alpha1.UsageSeries{
							{Group: map[string]string{"region": "us-east-1"}, Total: "283115520", Points: []usagev1alpha1.UsagePoint{point(1, "104857600"), point(2, "178257920")}},
						}},
					},
				},
				{
					MeterDefinition: "queries", MeterName: "dns.networking.miloapis.com/zone/queries",
					Unit: "{query}", Aggregation: "Sum",
					Groupings: []usagev1alpha1.UsageGroupingResult{{}, {GroupBy: []string{"region"}}},
				},
			},
		},
	}
}

func run(t *testing.T, client *fakeAPI, s usagereport.Scope, format string, opts summaryOptions) string {
	t.Helper()
	if opts.cycle == "" {
		opts.cycle = "current"
	}
	var out bytes.Buffer
	if err := runSummary(context.Background(), &out, client, s, format, opts, testNow); err != nil {
		t.Fatalf("runSummary: %v", err)
	}
	return out.String()
}

func TestSummaryQueriesTheCurrentCycleWithSpend(t *testing.T) {
	client := sampleAPI()
	run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{})

	if !client.spec.StartTime.Equal(&metav1.Time{Time: date(2026, time.October, 1)}) {
		t.Errorf("start = %v", client.spec.StartTime)
	}
	if !client.spec.EndTime.Time.Equal(testNow) {
		t.Errorf("end = %v, want now", client.spec.EndTime)
	}
	if !client.spec.IncludeSpend || len(client.spec.Meters) != 0 || len(client.spec.Groupings) != 1 {
		t.Errorf("spec = %+v", client.spec)
	}
	if client.spec.Granularity != "" {
		t.Errorf("a summary needs no buckets, got %q", client.spec.Granularity)
	}
}

func TestSummaryTable(t *testing.T) {
	out := run(t, sampleAPI(), usagereport.Scope{Org: "acme"}, "table", summaryOptions{})

	for _, want := range []string{
		"Usage for organization acme, current billing cycle (1 Oct - 1 Nov 2026)",
		"SERVICE", "SPEND",
		"Compute", "Memory Seconds", "350 GB·h", "$1.70",
		"Networking", "ALB Egress", "270 MB", "$0.05",
		"Spend this period: $1.75",
		"1 meter with no usage hidden; use --all to show them.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "DNS Queries") {
		t.Errorf("a meter with no usage should be hidden:\n%s", out)
	}
}

func TestSummaryTableShowsDiscounts(t *testing.T) {
	client := sampleAPI()
	// Staging's default offer discounts usage 100%: spend is $0 on purpose.
	client.status.Spend = &usagev1alpha1.UsageSpend{Amount: "0", AmountBeforeDiscounts: "1.75", DiscountAmount: "1.75", Currency: "USD"}
	client.status.Meters[0].Spend = &usagev1alpha1.UsageSpend{Amount: "0", AmountBeforeDiscounts: "1.70", DiscountAmount: "1.70", Currency: "USD"}
	client.status.Meters[1].Spend = &usagev1alpha1.UsageSpend{Amount: "0.05", AmountBeforeDiscounts: "0.05", DiscountAmount: "0", Currency: "USD"}
	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{})

	for _, want := range []string{
		"BEFORE DISCOUNT", "DISCOUNT", "SPEND",
		"$1.70", "\u2212$1.70 (100% off)", "$0",
		"Spend this period: $0 after a $1.75 discount (100% off $1.75)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	// Egress has no discount: its amount before discounts is its spend.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "ALB Egress") && strings.Join(strings.Fields(line), " ") != "Networking ALB Egress 270 MB $0.05 — $0.05" {
			t.Errorf("egress row = %q", line)
		}
	}
}

func TestSummaryTableWithoutDiscountsHasNoDiscountColumns(t *testing.T) {
	client := sampleAPI()
	client.status.Spend = &usagev1alpha1.UsageSpend{Amount: "1.75", AmountBeforeDiscounts: "1.75", DiscountAmount: "0", Currency: "USD"}
	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{})
	if strings.Contains(out, "DISCOUNT") || !strings.Contains(out, "Spend this period: $1.75\n") {
		t.Errorf("a zero discount should not add columns:\n%s", out)
	}
}

func TestSummaryAllShowsIdleMeters(t *testing.T) {
	out := run(t, sampleAPI(), usagereport.Scope{Org: "acme"}, "table", summaryOptions{all: true})
	if !strings.Contains(out, "DNS Queries") || strings.Contains(out, "hidden") {
		t.Errorf("--all should list every meter:\n%s", out)
	}
}

func TestSummaryDeprecatedMeters(t *testing.T) {
	client := sampleAPI()
	// Memory has usage, DNS queries has none; deprecate both.
	client.defs[0].Spec.Phase = billingv1alpha1.PhaseDeprecated
	client.defs[2].Spec.Phase = billingv1alpha1.PhaseDeprecated

	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{all: true})
	if !strings.Contains(out, "Memory Seconds") {
		t.Errorf("a deprecated meter with usage stays, so the rows add up:\n%s", out)
	}
	if strings.Contains(out, "DNS Queries") {
		t.Errorf("a deprecated meter without usage is left out, even with --all:\n%s", out)
	}

	out = run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{})
	if strings.Contains(out, "hidden") {
		t.Errorf("deprecated meters don't count as hidden:\n%s", out)
	}
}

func TestSummaryBreakdown(t *testing.T) {
	client := sampleAPI()
	client.defs[0].Status.SystemDimensions = []string{"project_name"}
	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{by: "region"})

	if got := client.spec.Groupings; len(got) != 2 || got[1].GroupBy[0] != "region" {
		t.Errorf("groupings = %+v", got)
	}
	if !strings.Contains(out, "REGION") || !strings.Contains(out, "us-east-1") {
		t.Errorf("missing the region breakdown:\n%s", out)
	}
	if strings.Contains(out, "Memory Seconds") {
		t.Errorf("a meter without the dimension has no rows:\n%s", out)
	}
	if strings.Contains(out, "SPEND\n") || strings.Contains(out, "$0.05") {
		t.Errorf("spend is per meter, so a breakdown leaves it out:\n%s", out)
	}
}

func TestSummaryDaily(t *testing.T) {
	client := sampleAPI()
	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{daily: true})

	if client.spec.Granularity != usagev1alpha1.UsageGranularityDay {
		t.Errorf("granularity = %q", client.spec.Granularity)
	}
	for _, want := range []string{"DATE", "2026-10-01", "2026-10-02", "100 MB", "170 MB"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

func TestSummaryProjectScope(t *testing.T) {
	client := sampleAPI()
	client.status.BillingAccounts = nil // project queries never list them
	out := run(t, client, usagereport.Scope{Org: "acme", Project: "web"}, "table", summaryOptions{})

	if client.scope.Project != "web" {
		t.Errorf("scope = %+v", client.scope)
	}
	if !strings.Contains(out, "Usage for project web") || !strings.Contains(out, "Memory Seconds") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestSummaryNoBillingAccount(t *testing.T) {
	client := sampleAPI()
	client.status.BillingAccounts = nil
	out := run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{})
	if !strings.Contains(out, "no billing account") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestSummaryJSONIsTheUsageQuery(t *testing.T) {
	out := run(t, sampleAPI(), usagereport.Scope{Org: "acme"}, "json", summaryOptions{})
	var q usagev1alpha1.UsageQuery
	if err := json.Unmarshal([]byte(out), &q); err != nil {
		t.Fatalf("not a UsageQuery: %v\n%s", err, out)
	}
	if len(q.Status.Meters) != 3 || q.Status.Spend.Amount != "1.75" {
		t.Errorf("unexpected query: %+v", q.Status)
	}
}

func TestPreviousCycleUsesPaymentTerms(t *testing.T) {
	client := sampleAPI()
	client.terms = &billingv1alpha1.PaymentTerms{InvoiceFrequency: "Monthly", InvoiceDayOfMonth: 15}
	run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{cycle: "previous"})

	if !client.spec.StartTime.Time.Equal(date(2026, time.September, 15)) || !client.spec.EndTime.Time.Equal(date(2026, time.October, 15)) {
		t.Errorf("window = %v - %v", client.spec.StartTime, client.spec.EndTime)
	}
}

func TestCustomRange(t *testing.T) {
	client := sampleAPI()
	run(t, client, usagereport.Scope{Org: "acme"}, "table", summaryOptions{from: "2026-10-01", to: "2026-10-15"})
	if !client.spec.StartTime.Time.Equal(date(2026, time.October, 1)) || !client.spec.EndTime.Time.Equal(date(2026, time.October, 15)) {
		t.Errorf("window = %v - %v", client.spec.StartTime, client.spec.EndTime)
	}
}

func TestInvalidOptionsAreUsageErrors(t *testing.T) {
	cases := []summaryOptions{
		{cycle: "next"},
		{from: "yesterday"},
		{from: "2026-10-15", to: "2026-10-01"},
		{cycle: "current", to: "2026-10-01"},
		{cycle: "current", by: "regoin"},
	}
	for _, opts := range cases {
		err := runSummary(context.Background(), &bytes.Buffer{}, sampleAPI(), usagereport.Scope{Org: "acme"}, "table", opts, testNow)
		var usageErr *usageError
		if !errors.As(err, &usageErr) {
			t.Errorf("%+v: got %v, want a usage error", opts, err)
		}
	}
}

func TestRootCommandNeedsAnOrganization(t *testing.T) {
	root := newRootCommand(&bytes.Buffer{}, func() (api, error) { return sampleAPI(), nil })
	root.SetArgs([]string{"usage", "--org", "", "--project", ""})
	err := root.Execute()
	var usageErr *usageError
	if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "no organization selected") {
		t.Errorf("got %v", err)
	}
}

func TestOrgFlagOverridesTheContextProject(t *testing.T) {
	t.Setenv("DATUM_ORG", "home-org")
	t.Setenv("DATUM_PROJECT", "home-project")

	cases := []struct {
		args []string
		want usagereport.Scope
	}{
		{nil, usagereport.Scope{Org: "home-org", Project: "home-project"}},
		{[]string{"--org", "other-org"}, usagereport.Scope{Org: "other-org"}},
		{[]string{"--org", "other-org", "--project", "web"}, usagereport.Scope{Org: "other-org", Project: "web"}},
		{[]string{"--project", "web"}, usagereport.Scope{Org: "home-org", Project: "web"}},
	}
	for _, c := range cases {
		client := sampleAPI()
		root := newRootCommand(&bytes.Buffer{}, func() (api, error) { return client, nil })
		root.SetArgs(append(append([]string{"usage"}, c.args...), "-o", "json"))
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if client.scope != c.want {
			t.Errorf("%v: scope = %+v, want %+v", c.args, client.scope, c.want)
		}
	}
}

func TestCommandTree(t *testing.T) {
	if got := pluginManifest().Name; got != "billing" {
		t.Errorf("plugin name = %q, want billing", got)
	}
	root := newRootCommand(&bytes.Buffer{}, func() (api, error) { return sampleAPI(), nil })
	for _, name := range []string{"usage", "meters", "account", "invoices", "payment-methods", "prices", "credits"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Name() != name {
			t.Errorf("datumctl billing %s: got %v, %v", name, cmd, err)
		}
	}
	// The commands about one billing account all take --account.
	for _, name := range []string{"account", "invoices", "payment-methods", "prices", "credits"} {
		cmd, _, _ := root.Find([]string{name})
		for _, flag := range []string{"account", "org", "project", "output"} {
			if cmd.Flag(flag) == nil {
				t.Errorf("datumctl billing %s has no --%s", name, flag)
			}
		}
	}
	// --org, --project and -o come from the root, for every subcommand.
	usage, _, _ := root.Find([]string{"usage"})
	for _, flag := range []string{"org", "project", "output", "cycle", "by"} {
		if usage.Flag(flag) == nil {
			t.Errorf("datumctl billing usage has no --%s", flag)
		}
	}
}
