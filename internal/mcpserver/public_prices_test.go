// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// testPublicList prices egress at $0.04 per GB above the allowance, where
// acme-main pays $0.05, and requests as acme-main does. It also has an
// announced item, a contact-us threshold, a hidden price and an unlisted
// one.
const testPublicList = `{"metadata":{"name":"public"},"status":{
	"resolvedAt":"2026-12-01T09:30:00Z",
	"sections":[
	  {"name":"vpc","title":"Galactic VPC","items":[
	    {"name":"egress","kind":"Priced","title":"Egress data","display":"From $0.04 per GB",
	     "contactUsAbove":"500000","contactUsNote":"Above 500 TB a month: contact us for volume pricing.",
	     "price":{"servicePricing":"egress-v2","serviceRef":"networking.datumapis.com","chargeType":"Usage","currency":"USD",
	       "metric":"networking.datumapis.com/gateway/egress-bytes","pricingUnit":"GB",
	       "rates":[{"tiers":[{"from":"0","upTo":"200","rate":"0","range":"0 – 200 GB","display":"Free"},
	                          {"from":"200","rate":"0.04","range":"200 GB+","display":"$0.04 per GB"}]}]}},
	    {"name":"private-links","kind":"Announced","title":"Private links","display":"$0.10 per GB","notBilled":true}]},
	  {"name":"hosted","title":"Hosted Resources","items":[
	    {"name":"alb-requests","kind":"Priced","title":"ALB requests","display":"$1.00 per million requests",
	     "price":{"servicePricing":"requests-v1","serviceRef":"networking.datumapis.com","chargeType":"Usage","currency":"USD",
	       "metric":"networking.datumapis.com/gateway/requests","pricingUnit":"request","display":"$1.00 per million requests",
	       "rates":[{"flat":"0.000001","display":"$1.00 per million requests"}]}},
	    {"name":"support","kind":"Priced","title":"Business support","display":"$500 / month",
	     "price":{"servicePricing":"support-v1","chargeType":"Recurring","currency":"USD","amount":"500.00","quantity":1,"interval":"monthly","display":"$500 / month"}}]}],
	"hiddenPrices":[{"servicePricing":"legacy-egress-v1","displayName":"Legacy egress","serviceRef":"networking.datumapis.com","chargeType":"Usage","currency":"USD",
	   "metric":"networking.datumapis.com/legacy/egress-bytes","pricingUnit":"GB","display":"$0.06 per GB","rates":[{"flat":"0.06","display":"$0.06 per GB"}]}],
	"unlistedPrices":[{"servicePricing":"dns-v1"}],
	"conditions":[{"type":"Ready","status":"True","reason":"Resolved","message":"ok","lastTransitionTime":"2026-12-01T09:30:00Z"},
	              {"type":"Complete","status":"False","reason":"Unlisted","message":"1 price","lastTransitionTime":"2026-12-01T09:30:00Z"}]}}`

func publicPrices(t *testing.T, text string) publicPriceListResult {
	t.Helper()
	var out publicPriceListResult
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("not a public price list: %v\n%s", err, text)
	}
	return out
}

func hasNote(notes []string, part string) bool {
	for _, n := range notes {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

func TestListPublicPrices(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.priceList = testPublicList

	text, isErr := call(t, session, ToolListPublicPrices, nil)
	if isErr {
		t.Fatalf("list_public_prices: %s", text)
	}
	out := publicPrices(t, text)
	if !out.Published || len(out.Sections) != 2 || len(out.Hidden) != 1 || out.UnlistedPrices != 1 || out.ResolvedAt != "2026-12-01T09:30:00Z" {
		t.Fatalf("list = %+v", out)
	}
	egress := out.Sections[0].Items[0]
	if egress.Rates[0].Tiers[1].Rate != "0.04" || egress.Currency != "USD" || egress.ContactUsNote == "" {
		t.Errorf("egress = %+v", egress)
	}
	for _, want := range []string{"Datum's public prices, what a new customer pays", "before discounts", "hidden aren't on the pricing page",
		"notBilled", "contactUsNote", "1 billed price isn't on the public price list"} {
		if !hasNote(out.Notes, want) {
			t.Errorf("notes are missing %q: %v", want, out.Notes)
		}
	}
	// Read as the caller.
	if len(milo.priceListReads) != 1 || milo.priceListReads[0] != "Bearer caller-token" {
		t.Errorf("reads = %v", milo.priceListReads)
	}

	out = publicPrices(t, mustCall(t, session, ToolListPublicPrices, map[string]any{"search": "egress"}))
	if len(out.Sections) != 1 || out.Sections[0].Items[0].Name != "Egress data" || len(out.Hidden) != 1 {
		t.Errorf("search: %+v", out)
	}
	out = publicPrices(t, mustCall(t, session, ToolListPublicPrices, map[string]any{"type": "fee"}))
	if len(out.Sections) != 1 || out.Sections[0].Items[0].Name != "Business support" || len(out.Hidden) != 0 {
		t.Errorf("fees: %+v", out)
	}
	out = publicPrices(t, mustCall(t, session, ToolListPublicPrices, map[string]any{"search": "gpu"}))
	if len(out.Sections) != 0 || !hasNote(out.Notes, "Nothing on the public price list matches") {
		t.Errorf("no match: %+v", out)
	}
	text, isErr = call(t, session, ToolListPublicPrices, map[string]any{"type": "rates"})
	if !isErr || !strings.Contains(text, "Unknown type") {
		t.Errorf("bad type: %s", text)
	}
}

func mustCall(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	text, isErr := call(t, session, name, args)
	if isErr {
		t.Fatalf("%s: %s", name, text)
	}
	return text
}

// The public price list is the platform's, so it needs no project (FR-5).
func TestListPublicPricesNeedsNoProject(t *testing.T) {
	for name, headers := range map[string]map[string]string{
		"no project":      {"Authorization": "Bearer caller-token"},
		"path in project": {"Authorization": "Bearer caller-token", ProjectHeader: "web/../acme"},
	} {
		milo, session, _ := setup(t, headers)
		milo.priceList = testPublicList
		text, isErr := call(t, session, ToolListPublicPrices, nil)
		if isErr || !publicPrices(t, text).Published {
			t.Errorf("%s: %s", name, text)
		}
		// Project tools still need one.
		if text, isErr := call(t, session, ToolListPrices, nil); !isErr || !strings.Contains(text, "configuration problem") {
			t.Errorf("%s: list_prices: %s", name, text)
		}
	}

	// It still needs the caller's identity.
	_, session, _ := setup(t, map[string]string{ProjectHeader: "web"})
	if text, isErr := call(t, session, ToolListPublicPrices, nil); !isErr || !strings.Contains(text, "configuration problem") {
		t.Errorf("no token: %s", text)
	}
}

func TestListPublicPricesNotPublished(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	text, isErr := call(t, session, ToolListPublicPrices, nil)
	if isErr {
		t.Fatalf("a missing list is an answer, not an error: %s", text)
	}
	out := publicPrices(t, text)
	if out.Published || out.Sections == nil || len(out.Sections) != 0 || !hasNote(out.Notes, "isn't published yet") {
		t.Errorf("got %+v\n%s", out, text)
	}
}

func TestListPublicPricesErrors(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusUnauthorized:        "session has expired",
		http.StatusForbidden:           "anyone signed in normally can",
		http.StatusServiceUnavailable:  "temporarily unavailable",
		http.StatusInternalServerError: "HTTP 500",
	} {
		milo, session, _ := setup(t, asCaller)
		milo.priceListStatus = status
		if text, isErr := call(t, session, ToolListPublicPrices, nil); !isErr || !strings.Contains(text, want) {
			t.Errorf("HTTP %d: %s", status, text)
		}
	}
}

func listPricesResult(t *testing.T, text string) priceList {
	t.Helper()
	var list priceList
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("not a price list: %v\n%s", err, text)
	}
	return list
}

func TestListPricesGivesTheStandardPrice(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	milo.priceList = testPublicList

	text := mustCall(t, session, ToolListPrices, nil)
	list := listPricesResult(t, text)
	if len(list.Prices) != 3 {
		t.Fatalf("prices = %+v", list.Prices)
	}
	fee, egress, requests := list.Prices[0], list.Prices[1], list.Prices[2]
	want := &usagereport.StandardPrice{Tiers: []usagereport.PriceTier{{Range: "0 – 200 GB", Price: "Free"}, {Range: "200 GB+", Price: "$0.04 per GB"}}}
	if !reflect.DeepEqual(egress.Standard, want) {
		t.Errorf("egress standard = %+v", egress.Standard)
	}
	if fee.Standard != nil || requests.Standard != nil {
		t.Errorf("only egress differs: fee %+v, requests %+v", fee.Standard, requests.Standard)
	}
	if !hasNote(list.Notes, "standard is Datum's public price") || hasNote(list.Notes, standardSameNote) {
		t.Errorf("notes = %v", list.Notes)
	}
	if len(milo.priceListReads) != 1 || milo.priceListReads[0] != "Bearer caller-token" {
		t.Errorf("reads = %v", milo.priceListReads)
	}

	// The figure is the shared code's, which datumctl prints too.
	var account billingv1alpha1.BillingAccount
	var pl billingv1alpha1.PriceList
	accountJSON := fetch(t, milo, "/billingaccounts/acme-main")
	if err := json.Unmarshal([]byte(accountJSON), &account); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(testPublicList), &pl); err != nil {
		t.Fatal(err)
	}
	shared := usagereport.SummarizePricesWithStandard(&account, usagereport.PriceFilter{}, usagereport.NewPublicPrices(&pl))
	if !reflect.DeepEqual(shared, list.Prices) {
		t.Errorf("list_prices = %+v\nshared code = %+v", list.Prices, shared)
	}

	// Only the requests rate: compared, and the same.
	list = listPricesResult(t, mustCall(t, session, ToolListPrices, map[string]any{"search": "requests"}))
	if !hasNote(list.Notes, standardSameNote) || hasNote(list.Notes, "standard is Datum's public price") {
		t.Errorf("same prices: notes = %v", list.Notes)
	}
	// Only the account's own fee: nothing compared, nothing said.
	list = listPricesResult(t, mustCall(t, session, ToolListPrices, map[string]any{"type": "fees"}))
	if len(list.Notes) != 1 {
		t.Errorf("nothing compared: notes = %v", list.Notes)
	}
}

// fetch reads a path from the fake Milo, as a tool would.
func fetch(t *testing.T, milo *fakeMilo, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	milo.ServeHTTP(rec, req)
	return rec.Body.String()
}

func TestListPricesWithoutTheStandardPrices(t *testing.T) {
	// Not published: no standard and nothing said (TestListPrices has the rest).
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	list := listPricesResult(t, mustCall(t, session, ToolListPrices, nil))
	for _, p := range list.Prices {
		if p.Standard != nil {
			t.Errorf("%s standard = %+v", p.Name, p.Standard)
		}
	}
	if len(list.Notes) != 1 {
		t.Errorf("not published: notes = %v", list.Notes)
	}

	// Unreadable: the account's prices, with a note.
	milo, session, _ = setup(t, asCaller)
	milo.paymentTerms = true
	milo.priceListStatus = http.StatusInternalServerError
	list = listPricesResult(t, mustCall(t, session, ToolListPrices, nil))
	if len(list.Prices) != 3 || !hasNote(list.Notes, standardUnreadNote) {
		t.Errorf("unreadable: %+v", list)
	}
}

// Without the account's prices, Patch is pointed at the public ones, to be
// quoted as such.
func TestListPricesPointsToThePublicPrices(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	milo.unpublished = true
	milo.priceList = testPublicList
	list := listPricesResult(t, mustCall(t, session, ToolListPrices, nil))
	if len(list.Prices) != 0 || len(list.Notes) != 1 || !strings.Contains(list.Notes[0], "Call list_public_prices") ||
		strings.Contains(list.Notes[0], "Don't quote public list prices") {
		t.Errorf("unpublished: %+v", list)
	}
	if len(milo.priceListReads) != 0 {
		t.Errorf("read the public list with nothing to compare")
	}

	milo, session, _ = setup(t, asCaller)
	milo.paymentTerms = true
	milo.unbound = true
	text, isErr := call(t, session, ToolListPrices, nil)
	if !isErr || !strings.Contains(text, errNoAccount) || !strings.Contains(text, "list_public_prices") {
		t.Errorf("unbound: %s", text)
	}
	// Other account tools say nothing about prices.
	if text, _ := call(t, session, ToolListInvoices, nil); strings.Contains(text, "list_public_prices") {
		t.Errorf("list_invoices: %s", text)
	}

	_, session, _ = setup(t, asCaller) // bindings are forbidden by default
	if text, isErr := call(t, session, ToolListPrices, nil); !isErr || !strings.Contains(text, "organization role") ||
		!strings.Contains(text, "list_public_prices") {
		t.Errorf("forbidden: %s", text)
	}
}

// FR-5: only list_public_prices works without a project. Every other tool
// keeps failing as a client configuration problem, so a project check can't
// be dropped from a tool by accident.
func TestEveryToolButPublicPricesNeedsAProject(t *testing.T) {
	for _, tool := range Tools {
		if tool == ToolListPublicPrices {
			continue
		}
		t.Run(tool, func(t *testing.T) {
			for name, headers := range map[string]map[string]string{
				"no project":      {"Authorization": "Bearer caller-token"},
				"path in project": {"Authorization": "Bearer caller-token", ProjectHeader: "web/../acme"},
			} {
				_, session, _ := setup(t, headers)
				// breakdown needs a dimension; give it one so the project
				// is the only thing that can fail.
				var args map[string]any
				if tool == ToolUsageBreakdown {
					args = map[string]any{"dimension": "region"}
				}
				text, isErr := call(t, session, tool, args)
				if !isErr || !strings.Contains(text, "configuration problem") {
					t.Errorf("%s: got isErr=%v %q", name, isErr, text)
				}
			}
		})
	}
}
