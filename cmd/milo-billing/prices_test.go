// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

func (f *fakeAPI) publicPriceList(context.Context) (*billingv1alpha1.PriceList, error) {
	f.priceListReads++
	return f.priceList, f.priceListErr
}

const (
	egressMetric = "networking.datumapis.com/gateway/egress-bytes"
	cpuMetric    = "compute.datumapis.com/instance/cpu-seconds"
)

func plRate(flat, unit string) billingv1alpha1.PriceListRate {
	r := billingv1alpha1.PriceListRate{Flat: flat}
	r.Display, r.PerHour = usagereport.RateDisplay(flat, unit, "USD")
	return r
}

func plTiers(unit string, bands ...string) billingv1alpha1.PriceListRate {
	r := billingv1alpha1.PriceListRate{}
	from := "0"
	for i := 0; i < len(bands); i += 2 {
		t := billingv1alpha1.PriceListTier{From: from, UpTo: bands[i], Rate: bands[i+1],
			Range: usagereport.TierRangeDisplay(from, bands[i], i == 0, unit)}
		t.Display, t.PerHour = usagereport.RateDisplay(bands[i+1], unit, "USD")
		r.Tiers = append(r.Tiers, t)
		from = bands[i]
	}
	return r
}

func plUsage(name, service, metric, unit string, rate billingv1alpha1.PriceListRate) *billingv1alpha1.PriceListPrice {
	p := &billingv1alpha1.PriceListPrice{
		ServicePricing: name, ServiceRef: service, ChargeType: billingv1alpha1.ChargeTypeUsage,
		Currency: "USD", Metric: metric, PricingUnit: unit, Rates: []billingv1alpha1.PriceListRate{rate},
	}
	if rate.Flat != "" {
		p.Display, p.PerHour = rate.Display, rate.PerHour
	}
	return p
}

func plItem(title, display string, price *billingv1alpha1.PriceListPrice) billingv1alpha1.PriceListItemStatus {
	if display == "" && price != nil {
		display = price.Display
	}
	return billingv1alpha1.PriceListItemStatus{Name: strings.ToLower(title), Kind: billingv1alpha1.PriceListItemKindPriced, Title: title, Display: display, Price: price}
}

// testPublicList is the public price list for the tests. Egress and vCPU
// bill the same meters as acme-main's prices, at egressTiers and cpuRate.
func testPublicList(egressTiers []string, cpuRate string) *billingv1alpha1.PriceList {
	egress := plItem("Egress data", "From $0.05 per GB",
		plUsage("egress-v2", "networking.datumapis.com", egressMetric, "GB", plTiers("GB", egressTiers...)))
	egress.ContactUsNote = "Above 500 TB a month: contact us for volume pricing."

	pl := &billingv1alpha1.PriceList{}
	pl.Name = billingv1alpha1.PublicPriceListName
	pl.Status.Sections = []billingv1alpha1.PriceListSectionStatus{
		{Name: "vpc", Title: "Galactic VPC", Items: []billingv1alpha1.PriceListItemStatus{egress}},
		{Name: "hosted", Title: "Hosted Resources", Items: []billingv1alpha1.PriceListItemStatus{
			plItem("vCPU", "", plUsage("cpu-v2", "compute.datumapis.com", cpuMetric, "vcpu-second", plRate(cpuRate, "vcpu-second"))),
			plItem("ALB requests", "", plUsage("requests-v1", "networking.datumapis.com", "networking.datumapis.com/gateway/requests", "request", plRate("0.000001", "request"))),
			{Name: "private-links", Kind: billingv1alpha1.PriceListItemKindAnnounced, Title: "Private links", Display: "$0.10 per GB", NotBilled: true},
			{Name: "ingress", Kind: billingv1alpha1.PriceListItemKindFree, Title: "Ingress", Display: "Free"},
		}},
	}
	legacy := plUsage("legacy-egress-v1", "networking.datumapis.com", "networking.datumapis.com/legacy/egress-bytes", "GB", plRate("0.06", "GB"))
	legacy.DisplayName = "Legacy egress"
	pl.Status.HiddenPrices = []billingv1alpha1.PriceListPrice{*legacy}
	pl.Status.UnlistedPrices = []billingv1alpha1.PriceListUnlistedPrice{{ServicePricing: "a"}, {ServicePricing: "b"}, {ServicePricing: "c"}}
	pl.Status.Conditions = []metav1.Condition{{Type: "Complete", Status: metav1.ConditionFalse}}
	return pl
}

// sameAsAcme is a public list whose prices are acme-main's own.
func sameAsAcme() *billingv1alpha1.PriceList {
	return testPublicList([]string{"200", "0", "", "0.05"}, "0.000014")
}

// rowOf is the table row that starts with cells, with its cells split on
// runs of spaces.
func rowOf(t *testing.T, out string, cells ...string) []string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		fields := splitCells(line)
		if len(fields) >= len(cells) && strings.Join(fields[:len(cells)], "|") == strings.Join(cells, "|") {
			return fields
		}
	}
	t.Fatalf("no row starting %q in:\n%s", cells, out)
	return nil
}

func splitCells(line string) []string {
	var cells []string
	for _, c := range strings.Split(line, "   ") {
		if c = strings.TrimSpace(c); c != "" {
			cells = append(cells, c)
		}
	}
	return cells
}

func TestPublicPricesCommand(t *testing.T) {
	client := billingAPI()
	client.priceList = sameAsAcme()

	// No organization, project or account is needed.
	out := mustBilling(t, client, "prices", "--public")
	wantAll(t, out,
		"Public prices in USD, before discounts and taxes",
		"SECTION", "ITEM", "PRICE",
		"0 – 200 GB: Free", "200 GB+: $0.05 per GB",
		"$0.0504 per vCPU per hour",
		"$1.00 per million requests",
		"$0.10 per GB (announced, not billed yet)",
		"Above 500 TB a month: contact us for volume pricing.",
		"3 billed prices aren't listed yet.",
	)
	if row := rowOf(t, out, "Galactic VPC", "Egress data"); row[2] != "0 – 200 GB: Free" {
		t.Errorf("egress row = %q", row)
	}
	// The section is named on its first item only.
	if row := rowOf(t, out, "Hosted Resources"); row[1] != "vCPU" {
		t.Errorf("hosted row = %q", row)
	}
	if row := rowOf(t, out, "ALB requests"); len(row) != 2 {
		t.Errorf("second item repeats its section: %q", row)
	}
	if row := rowOf(t, out, "Ingress"); row[1] != "Free" {
		t.Errorf("free row = %q", row)
	}
	if row := rowOf(t, out, "Not on the page", "Legacy egress"); row[2] != "$0.06 per GB" {
		t.Errorf("hidden row = %q", row)
	}
	if strings.Contains(out, "beta") || client.read != [2]string{} || client.priceListReads != 1 {
		t.Errorf("reads %d price lists and account %v:\n%s", client.priceListReads, client.read, out)
	}

	// The context's organization and project don't apply, and aren't an error.
	mustBilling(t, client, "prices", "--public", "--org", "acme", "--project", "web")

	out = mustBilling(t, client, "prices", "--public", "--search", "egress")
	if strings.Contains(out, "vCPU") || !strings.Contains(out, "Egress data") || !strings.Contains(out, "Legacy egress") {
		t.Errorf("--search egress:\n%s", out)
	}
	out = mustBilling(t, client, "prices", "--public", "--type", "usage")
	if strings.Contains(out, "Private links") || strings.Contains(out, "Ingress") || !strings.Contains(out, "vCPU") {
		t.Errorf("--type usage keeps only usage prices:\n%s", out)
	}
	wantAll(t, mustBilling(t, client, "prices", "--public", "--type", "fees"), "No public prices match.")
}

func TestPublicPricesOutput(t *testing.T) {
	client := billingAPI()
	client.priceList = sameAsAcme()

	out := mustBilling(t, client, "prices", "--public", "-o", "json")
	var list publicPriceList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if !list.Published || len(list.Sections) != 2 || list.UnlistedPrices != 3 || len(list.Hidden) != 1 {
		t.Fatalf("list = %+v", list)
	}
	egress := list.Sections[0].Items[0]
	if egress.Currency != "USD" || egress.Rates[0].Tiers[1].Rate != "0.05" || egress.Rates[0].Tiers[0].UpTo != "200" {
		t.Errorf("egress = %+v", egress)
	}
	if !strings.Contains(out, `"flat": "0.000014"`) {
		t.Errorf("rates aren't exact decimal strings:\n%s", out)
	}

	out = mustBilling(t, client, "prices", "--public", "-o", "yaml")
	list = publicPriceList{}
	if err := yaml.Unmarshal([]byte(out), &list); err != nil || !list.Published || list.Sections[1].Items[0].Rates[0].Flat != "0.000014" {
		t.Errorf("yaml: %v\n%s", err, out)
	}

	_, err := billing(t, client, "prices", "--public", "-o", "wide")
	var usageErr *usageError
	if !errors.As(err, &usageErr) {
		t.Errorf("-o wide: got %v, want a usage error", err)
	}
}

func TestPublicPricesNotPublished(t *testing.T) {
	client := billingAPI()
	wantAll(t, mustBilling(t, client, "prices", "--public"), "The public price list isn't published yet.")

	out := mustBilling(t, client, "prices", "--public", "-o", "json")
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || got["published"] != false || len(got["sections"].([]any)) != 0 {
		t.Errorf("json: %v\n%s", err, out)
	}
}

func TestPublicPricesErrors(t *testing.T) {
	_, err := billing(t, billingAPI(), "prices", "--public", "--account", "acme-main")
	var usageErr *usageError
	if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "drop --account") {
		t.Errorf("--public --account: got %v, want a usage error", err)
	}

	client := billingAPI()
	client.priceListErr = errors.New("your session has expired; run `datumctl login`")
	if _, err := billing(t, client, "prices", "--public"); err == nil || !strings.Contains(err.Error(), "datumctl login") {
		t.Errorf("read error: got %v", err)
	}
}

// An account on the default Offer sees today's table, then one line saying
// its prices are the standard ones.
func TestPricesSayWhenTheyAreTheStandardPrices(t *testing.T) {
	notPublished := mustBilling(t, billingAPI(), "prices", "--org", "acme")
	if strings.Contains(notPublished, "STANDARD") || strings.Contains(notPublished, "standard prices") {
		t.Errorf("no public list:\n%s", notPublished)
	}

	client := billingAPI()
	client.priceList = sameAsAcme()
	if got := mustBilling(t, client, "prices", "--org", "acme"); got != notPublished+"\n"+standardSameNote+"\n" {
		t.Errorf("got:\n%s\nwant today's table, then %q:\n%s", got, standardSameNote, notPublished)
	}
	if client.priceListReads != 1 {
		t.Errorf("read the public list %d times", client.priceListReads)
	}

	// The account's own fee alone has nothing to compare with.
	client = billingAPI()
	client.priceList = sameAsAcme()
	if got := mustBilling(t, client, "prices", "--org", "acme", "--type", "fees"); strings.Contains(got, standardSameNote) {
		t.Errorf("nothing compared, yet:\n%s", got)
	}

	// JSON doesn't change.
	before := mustBilling(t, billingAPI(), "prices", "--org", "acme", "-o", "json")
	if after := mustBilling(t, client, "prices", "--org", "acme", "-o", "json"); after != before {
		t.Errorf("json changed:\n%s\nwas:\n%s", after, before)
	}

	// An account with no prices doesn't read the public list.
	client = billingAPI()
	client.priceList = sameAsAcme()
	wantAll(t, mustBilling(t, client, "prices", "--org", "globex", "--account", "globex-east"), "prices aren't published yet")
	if client.priceListReads != 0 {
		t.Errorf("read the public list for an account with no prices")
	}
}

func TestPricesStandardColumn(t *testing.T) {
	client := billingAPI()
	// The standard egress tiers differ, and the standard vCPU rate is lower.
	client.priceList = testPublicList([]string{"100", "0", "10000", "0.05", "", "0.04"}, "0.00001")

	out := mustBilling(t, client, "prices", "--org", "acme")
	wantAll(t, out, "SERVICE", "NAME", "PRICE", "STANDARD", "DISCOUNT", standardColumnNote)
	if row := rowOf(t, out, "Compute", "Compute vCPU"); strings.Join(row[2:], "|") != "$0.0504 per vCPU per hour|$0.036 per vCPU per hour|—" {
		t.Errorf("vCPU row = %q", row)
	}
	// The tiers' ranges differ, so every standard tier starts below the
	// account's: no tier sits beside one with another range.
	if row := rowOf(t, out, "Networking", "ALB Egress"); strings.Join(row[2:], "|") != "0 – 200 GB: Free|20% off" {
		t.Errorf("egress row = %q", row)
	}
	for _, line := range []string{"200 GB+: $0.05 per GB", "0 – 100 GB: Free", "100 GB – 10 TB: $0.05 per GB", "10 TB+: $0.04 per GB"} {
		if row := rowOf(t, out, line); len(row) != 1 {
			t.Errorf("egress line %q = %q", line, row)
		}
	}
	// A fee without a public price of its own has no standard.
	if row := rowOf(t, out, "—", "Dedicated server"); row[3] != "—" {
		t.Errorf("fee row = %q", row)
	}

	out = mustBilling(t, client, "prices", "--org", "acme", "-o", "json")
	var list priceList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	for _, p := range list.Prices {
		switch p.Name {
		case "Compute vCPU":
			if p.Standard == nil || p.Standard.PerHour != "$0.036 per vCPU per hour" || p.Standard.Price != "$0.00001000 per vCPU per second" {
				t.Errorf("vCPU standard = %+v", p.Standard)
			}
		case "ALB Egress":
			if p.Standard == nil || len(p.Standard.Tiers) != 3 {
				t.Errorf("egress standard = %+v", p.Standard)
			}
		default:
			if p.Standard != nil {
				t.Errorf("%s standard = %+v", p.Name, p.Standard)
			}
		}
	}

	// Filtered to prices that match, there's no column.
	out = mustBilling(t, client, "prices", "--org", "acme", "--type", "fees")
	if strings.Contains(out, "STANDARD") {
		t.Errorf("--type fees:\n%s", out)
	}
}

func TestPricesWhenThePublicListCantBeRead(t *testing.T) {
	today := mustBilling(t, billingAPI(), "prices", "--org", "acme")

	client := billingAPI()
	client.priceListErr = errors.New("the billing service is unavailable; try again shortly")
	out, err := billing(t, client, "prices", "--org", "acme")
	if err != nil || out != today+"\n"+standardUnreadNote+"\n" {
		t.Errorf("got %v:\n%s", err, out)
	}

	// Nothing on the list prices what the account does: nothing to say.
	client = billingAPI()
	client.priceList = &billingv1alpha1.PriceList{}
	if out := mustBilling(t, client, "prices", "--org", "acme"); out != today {
		t.Errorf("empty public list:\n%s", out)
	}
}

// standardLines puts each standard rate beside the account's rate for the
// same usage, and a standard-only rate on a line of its own.
func TestStandardLines(t *testing.T) {
	p := usagereport.PriceSummary{
		Type: "Usage",
		Rates: []usagereport.PriceRate{
			{For: "region: us", Price: "$1.00 per million tokens"},
			{For: "region: eu", Price: "$1.50 per million tokens"},
			{For: "Everything else", Price: "$3.00 per million tokens"},
		},
		Standard: &usagereport.StandardPrice{Rates: []usagereport.PriceRate{
			{For: "region: eu", Price: "$2.00 per million tokens"},
			{For: "region: asia", Price: "$2.50 per million tokens"},
		}},
	}
	want := [][2]string{
		{"region: us: $1.00 per million tokens", ""},
		{"region: eu: $1.50 per million tokens", "$2.00 per million tokens"},
		{"Everything else: $3.00 per million tokens", ""},
		{"", "region: asia: $2.50 per million tokens"},
	}
	if got := standardLines(p); len(got) != len(want) || strings.Join(flatten(got), "|") != strings.Join(flatten(want), "|") {
		t.Errorf("got %q, want %q", got, want)
	}

	// Rates that read as one price get every standard rate on its own line.
	p.Rates, p.Price = nil, "$1.00 per million tokens"
	got := standardLines(p)
	if len(got) != 3 || got[0] != [2]string{"$1.00 per million tokens", ""} || got[1][1] != "region: eu: $2.00 per million tokens" {
		t.Errorf("got %q", got)
	}
}

// Tiers sit side by side only when their ranges are the same.
func TestStandardLinesTiers(t *testing.T) {
	own := []usagereport.PriceTier{{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB+", Price: "$0.05 per GB"}}
	p := usagereport.PriceSummary{Type: "Usage", Tiers: own, Standard: &usagereport.StandardPrice{
		Tiers: []usagereport.PriceTier{{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB+", Price: "$0.04 per GB"}},
	}}
	want := [][2]string{
		{"0 – 200 GB: Free", "0 – 200 GB: Free"},
		{"200 GB+: $0.05 per GB", "200 GB+: $0.04 per GB"},
	}
	if got := standardLines(p); strings.Join(flatten(got), "|") != strings.Join(flatten(want), "|") {
		t.Errorf("same ranges: got %q, want %q", got, want)
	}

	p.Standard.Tiers = []usagereport.PriceTier{{Range: "0 – 100 GB", Price: "Free"}, {Range: "100 GB+", Price: "$0.05 per GB"}}
	want = [][2]string{
		{"0 – 200 GB: Free", ""},
		{"200 GB+: $0.05 per GB", ""},
		{"", "0 – 100 GB: Free"},
		{"", "100 GB+: $0.05 per GB"},
	}
	if got := standardLines(p); strings.Join(flatten(got), "|") != strings.Join(flatten(want), "|") {
		t.Errorf("different ranges: got %q, want %q", got, want)
	}
}

func flatten(lines [][2]string) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l[0], l[1])
	}
	return out
}
