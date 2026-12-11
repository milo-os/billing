// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"

	"go.miloapis.com/billing/internal/usagereport"
)

// fakeMilo stands in for the Milo API: it records UsageQuery requests and
// answers with a small catalog and one meter's usage.
type fakeMilo struct {
	mu sync.Mutex
	// userAgents records the User-Agent of every request.
	userAgents   []string
	queryPaths   []string
	queryAuth    []string
	querySpecs   []map[string]any
	forbidden    bool
	paymentTerms bool
	// unbound leaves the project without a billing account binding.
	unbound bool
	// discounted prices usage under a 100% discount, as staging does.
	discounted bool
	// noBalance and noGrants fail the balance and credit grant reads.
	noBalance, noGrants bool
	entitlementReads    int
	// unpublished serves the account with no prices and no contract.
	unpublished bool
	// priceList is the public PriceList's JSON; empty serves a 404.
	// priceListStatus fails reading it with that status instead.
	priceList       string
	priceListStatus int
	priceListReads  []string
}

func (f *fakeMilo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.userAgents = append(f.userAgents, r.Header.Get("User-Agent"))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/apis/billing.miloapis.com/v1alpha1/pricelists/public":
		f.mu.Lock()
		f.priceListReads = append(f.priceListReads, r.Header.Get("Authorization"))
		f.mu.Unlock()
		switch {
		case f.priceListStatus != 0:
			w.WriteHeader(f.priceListStatus)
			_, _ = io.WriteString(w, `{"message":"failed"}`)
		case f.priceList == "":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"pricelists.billing.miloapis.com \"public\" not found"}`)
		default:
			_, _ = io.WriteString(w, f.priceList)
		}
	case strings.HasSuffix(r.URL.Path, "/billingaccounts/acme-main") && f.unpublished:
		_, _ = io.WriteString(w, `{"metadata":{"name":"acme-main"},"spec":{"currencyCode":"USD"},"status":{"phase":"Ready"}}`)
	case r.URL.Path == "/apis/billing.miloapis.com/v1alpha1/meterdefinitions":
		_, _ = io.WriteString(w, `{"items":[
			{"metadata":{"name":"egress"},"spec":{"meterName":"networking.datumapis.com/gateway/egress-bytes","displayName":"ALB Egress","phase":"Published","measurement":{"unit":"By","aggregation":"Sum","dimensions":["region"]}},"status":{"systemDimensions":["project_name"]}},
			{"metadata":{"name":"old"},"spec":{"meterName":"compute.datumapis.com/instance/old","displayName":"Old","phase":"Deprecated","measurement":{"unit":"s","aggregation":"Sum"}}}
		]}`)
	case r.URL.Path == "/apis/resourcemanager.miloapis.com/v1alpha1/projects/web":
		_, _ = io.WriteString(w, `{"spec":{"ownerRef":{"kind":"Organization","name":"acme"}}}`)
	case strings.HasSuffix(r.URL.Path, "/billingaccountbindings"):
		if !f.paymentTerms {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"forbidden"}`)
			return
		}
		if f.unbound {
			_, _ = io.WriteString(w, `{"items":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"spec":{"projectRef":{"name":"web"},"billingAccountRef":{"name":"acme-main"}},"status":{"phase":"Active"}}]}`)
	case strings.HasSuffix(r.URL.Path, "/billingaccounts/acme-main"):
		_, _ = io.WriteString(w, `{"metadata":{"name":"acme-main","annotations":{"kubernetes.io/display-name":"Acme"}},
			"spec":{"currencyCode":"USD","defaultPaymentMethodRef":{"name":"pm-card"},"paymentTerms":{"invoiceFrequency":"Monthly","invoiceDayOfMonth":1,"netDays":30},
			        "contactInfo":{"email":"billing@acme.example","address":{"line1":"1 Main St"}}},
			"status":{"phase":"Ready","linkedProjectsCount":2,"conditions":[{"type":"Ready","status":"True","reason":"Ready","message":"Billing account is active."}],
			  "discounts":[{"name":"egress-v1","displayName":"ALB Egress","percentage":20},{"name":"server-v1","displayName":"Dedicated server","percentage":0}],
			  "contract":{"startsAt":"2026-04-18T00:00:00Z","billingDayOfMonth":18,"billingDay":"StartDate","usageBilled":true,
			    "term":{"months":36,"atEnd":"Renew","renewMonths":12,"phase":"InTerm","currentTermStartsAt":"2026-04-18T00:00:00Z","endsAt":"2029-04-18T00:00:00Z","renewalDueAt":"2029-01-18T00:00:00Z"},
			    "fees":[{"name":"server-v1","displayName":"Dedicated server","sku":"SKU-SRV-001","chargeType":"Recurring","interval":"monthly","billingTiming":"InAdvance","amount":"1200.00","quantity":2,"currency":"USD"}]},
			  "prices":[
			    {"name":"server-v1","displayName":"Dedicated server","sku":"SKU-SRV-001","chargeType":"Recurring","interval":"monthly","amount":"1200.00","quantity":2,"currency":"USD"},
			    {"name":"egress-v1","displayName":"ALB Egress","sku":"SKU-NET-002","serviceRef":"networking.datumapis.com","chargeType":"Usage","currency":"USD","metric":"networking.datumapis.com/gateway/egress-bytes","pricingUnit":"GB",
			     "rates":[{"tiered":[{"upTo":"200","rate":"0"},{"rate":"0.05"}]}],"discountPercentage":20},
			    {"name":"requests-v1","displayName":"ALB Requests","sku":"SKU-NET-001","serviceRef":"networking.datumapis.com","chargeType":"Usage","currency":"USD","metric":"networking.datumapis.com/gateway/requests","pricingUnit":"request","rates":[{"flat":"0.000001"}]}
			  ]}}`)
	case strings.HasSuffix(r.URL.Path, "/paymentmethods"):
		_, _ = io.WriteString(w, `{"items":[
			{"metadata":{"name":"pm-card"},"spec":{"billingAccountRef":{"name":"acme-main"},"displayName":"Company card"},
			 "status":{"phase":"Active","details":{"type":"card","card":{"brand":"visa","last4":"4242","expiryMonth":10,"expiryYear":2030,"issuerIdentificationNumber":"424242","country":"US","billingAddress":{"line1":"1 Main St"}}}}},
			{"metadata":{"name":"pm-other-account"},"spec":{"billingAccountRef":{"name":"other"},"displayName":"Other"},"status":{"phase":"Active"}}
		]}`)
	case strings.HasSuffix(r.URL.Path, "/invoices"):
		_, _ = io.WriteString(w, `{"items":[
			{"metadata":{"name":"acme-main-2026-08"},"spec":{"billingAccountRef":{"name":"acme-main"},"period":{"start":"2026-08-01T00:00:00Z","end":"2026-09-01T00:00:00Z"}},
			 "status":{"phase":"PastDue","currencyCode":"USD","total":"99.00","amountDue":"99.00","documentUri":"payments/invoices/legacy"}},
			{"metadata":{"name":"acme-main-2026-09","annotations":{"openmeter.miloapis.com/invoiceId":"inv_9"}},"spec":{"billingAccountRef":{"name":"acme-main"},"period":{"start":"2026-09-01T00:00:00Z","end":"2026-10-01T00:00:00Z"}},
			 "status":{"phase":"Paid","currencyCode":"USD","total":"12.50","amountPaid":"12.50","amountDue":"0","paidAt":"2026-10-03T00:00:00Z","documentUri":"https://invoice.stripe.com/i/acct_1/test_9"}}
		]}`)
	case strings.HasSuffix(r.URL.Path, "/creditgrants"):
		if f.noGrants {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"forbidden"}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[
			{"metadata":{"name":"welcome","creationTimestamp":"2026-09-01T00:00:00Z"},"spec":{"billingAccountRef":{"name":"acme-main"},"amount":"500.00","currency":"USD","reason":"Promotional","description":"Welcome credit"},
			 "status":{"phase":"Active","effectiveAt":"2026-09-01T00:00:00Z","expiresAt":"2027-01-01T00:00:00Z"}},
			{"metadata":{"name":"old","creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"billingAccountRef":{"name":"acme-main"},"amount":"25.00","currency":"USD","reason":"Goodwill","description":"Sorry"},"status":{"phase":"Expired"}},
			{"metadata":{"name":"theirs"},"spec":{"billingAccountRef":{"name":"other"},"amount":"999.00","currency":"USD","reason":"Goodwill","description":"Another account's"},"status":{"phase":"Active"}}
		]}`)
	case strings.HasSuffix(r.URL.Path, "/control-plane/apis/usage.billing.miloapis.com/v1alpha1/namespaces/organization-acme/billingaccountbalances/acme-main"):
		if f.noBalance {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"message":"unavailable"}`)
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"name":"acme-main"},"status":{"retrievedAt":"2026-10-21T12:00:00Z","currency":"USD",
			"balance":{"creditRemaining":"80.00","amountOwed":"0.00"},
			"forecast":{"periodStart":"2026-10-18T00:00:00Z","periodEnd":"2026-11-18T00:00:00Z","estimatedSpend":"60.00","estimatedCreditUsed":"60.00","estimatedAmountDue":"0.00","estimatedCreditRemaining":"20.00"},
			"grants":[{"name":"welcome","amount":"500.00","used":"420.00","remaining":"80.00","expiresAt":"2027-01-01T00:00:00Z"}]}}`)
	case strings.HasSuffix(r.URL.Path, "/billingentitlements"):
		// Customers can't read entitlements, and no tool should try.
		f.mu.Lock()
		f.entitlementReads++
		f.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"forbidden"}`)
	case strings.HasSuffix(r.URL.Path, "/billingaccounts"):
		_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"acme-main"},"spec":{"paymentTerms":{"invoiceFrequency":"Monthly","invoiceDayOfMonth":15}}}]}`)
	case strings.HasSuffix(r.URL.Path, "/usagequeries"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.queryPaths = append(f.queryPaths, r.URL.Path)
		f.queryAuth = append(f.queryAuth, r.Header.Get("Authorization"))
		f.querySpecs = append(f.querySpecs, body["spec"].(map[string]any))
		f.mu.Unlock()
		if f.forbidden {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"usagequeries is forbidden"}`)
			return
		}
		if f.discounted {
			_, _ = io.WriteString(w, `{"status":{"spend":{"amount":"0","amountBeforeDiscounts":"412.30","discountAmount":"412.30","currency":"USD"},"meters":[
				{"meterDefinition":"egress","meterName":"networking.datumapis.com/gateway/egress-bytes","unit":"By","aggregation":"Sum",
				 "spend":{"amount":"0","amountBeforeDiscounts":"412.30","discountAmount":"412.30","currency":"USD"},
				 "groupings":[{"series":[{"total":"283115520"}]}]}
			]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":{"spend":{"amount":"0.05","currency":"USD"},"meters":[
			{"meterDefinition":"egress","meterName":"networking.datumapis.com/gateway/egress-bytes","unit":"By","aggregation":"Sum",
			 "spend":{"amount":"0.05","currency":"USD"},
			 "groupings":[{"series":[{"total":"283115520","points":[{"start":"2026-10-02T00:00:00Z","end":"2026-10-03T00:00:00Z","value":"283115520"}]}]},
			              {"groupBy":["region"],"series":[{"group":{"region":"us-east-1"},"total":"283115520"}]}]}
		]}}`)
	default:
		http.NotFound(w, r)
	}
}

// headerTransport adds the headers Patch sends with every MCP request.
type headerTransport struct {
	headers map[string]string
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.headers {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func setup(t *testing.T, headers map[string]string) (*fakeMilo, *mcp.ClientSession, string) {
	t.Helper()
	milo := &fakeMilo{}
	miloServer := httptest.NewServer(milo)
	t.Cleanup(miloServer.Close)

	handler, err := NewHandler(Options{
		BaseConfig: &rest.Config{Host: miloServer.URL},
		Version:    "v1.2.3",
		Now:        func() time.Time { return time.Date(2026, time.October, 21, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   server.URL + MCPPath,
		HTTPClient: &http.Client{Transport: headerTransport{headers: headers}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return milo, session, server.URL
}

var asCaller = map[string]string{"Authorization": "Bearer caller-token", ProjectHeader: "web"}

func call(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestListsTheTools(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s should be marked read-only", tool.Name)
		}
	}
	for _, want := range Tools {
		if !got[want] {
			t.Errorf("missing tool %s", want)
		}
	}
}

func TestUsageSummaryReadsTheProjectAsTheCaller(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	text, isErr := call(t, session, ToolUsageSummary, nil)
	if isErr {
		t.Fatalf("error: %s", text)
	}

	if len(milo.queryPaths) != 1 || milo.queryPaths[0] != "/apis/resourcemanager.miloapis.com/v1alpha1/projects/web/control-plane/apis/usage.billing.miloapis.com/v1alpha1/usagequeries" {
		t.Errorf("query paths = %v", milo.queryPaths)
	}
	if milo.queryAuth[0] != "Bearer caller-token" {
		t.Errorf("query sent as %q, want the caller's token", milo.queryAuth[0])
	}
	if milo.querySpecs[0]["includeSpend"] != true {
		t.Errorf("spec = %v", milo.querySpecs[0])
	}

	var report toolReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("not a report: %v\n%s", err, text)
	}
	if report.Scope != "project web" || len(report.Meters) != 1 || report.Meters[0].Display != "270 MB" || report.Spend.Display != "$0.05" {
		t.Errorf("report = %+v", report)
	}
	// The binding couldn't be read, so the cycle falls back to calendar
	// months, and the notes say so.
	if report.Period.Label != "1 Oct - 1 Nov 2026" || len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "calendar months") {
		t.Errorf("period = %+v, notes = %v", report.Period, report.Notes)
	}
}

func TestReadsNameTheServerInTheUserAgent(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	if text, isErr := call(t, session, ToolUsageSummary, nil); isErr {
		t.Fatalf("error: %s", text)
	}

	want := "datum-billing-mcp/v1.2.3 (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
	if len(milo.userAgents) == 0 {
		t.Fatal("no requests reached Milo")
	}
	for _, got := range milo.userAgents {
		if got != want {
			t.Errorf("User-Agent = %q, want %q", got, want)
		}
	}
}

func TestUsageSummaryExplainsADiscountedSpend(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.discounted = true
	text, isErr := call(t, session, ToolUsageSummary, nil)
	if isErr {
		t.Fatalf("error: %s", text)
	}
	var report toolReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("not a report: %v\n%s", err, text)
	}
	for name, s := range map[string]*usagereport.Spend{"total": report.Spend, "meter": report.Meters[0].Spend} {
		if s.Display != "$0" || s.BeforeDiscounts.Display != "$412.30" || s.Discount.Amount != "412.30" || s.DiscountPercent != 100 ||
			s.Summary != "$0 after a $412.30 discount (100% off $412.30)" {
			t.Errorf("%s spend = %+v", name, s)
		}
	}
}

func TestUsageSummaryUsesTheBillingAccountsCycle(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	text, _ := call(t, session, ToolUsageSummary, map[string]any{"cycle": "previous"})

	var report toolReport
	_ = json.Unmarshal([]byte(text), &report)
	if report.Period.Label != "15 Sep - 15 Oct 2026" || len(report.Notes) != 0 {
		t.Errorf("period = %+v, notes = %v", report.Period, report.Notes)
	}
}

func TestUsageBreakdownAndDaily(t *testing.T) {
	milo, session, _ := setup(t, asCaller)

	text, isErr := call(t, session, ToolUsageBreakdown, map[string]any{"dimension": "region"})
	if isErr || !strings.Contains(text, `"us-east-1"`) {
		t.Errorf("breakdown: %s", text)
	}
	if g := milo.querySpecs[0]["groupings"].([]any); len(g) != 2 {
		t.Errorf("groupings = %v", g)
	}

	text, isErr = call(t, session, ToolUsageDaily, map[string]any{"meter": "ALB Egress", "from": "2026-10-01", "to": "2026-10-05"})
	if isErr || !strings.Contains(text, `"2026-10-02"`) {
		t.Errorf("daily: %s", text)
	}
	if milo.querySpecs[1]["granularity"] != "Day" {
		t.Errorf("spec = %v", milo.querySpecs[1])
	}
}

func TestBadArgumentsAreToolErrors(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{ToolUsageBreakdown, map[string]any{"dimension": ""}, "dimension is required"},
		{ToolUsageBreakdown, map[string]any{"dimension": "regoin"}, `No meter has a dimension named "regoin"`},
		{ToolUsageSummary, map[string]any{"cycle": "next"}, "unknown cycle"},
		{ToolUsageSummary, map[string]any{"from": "2026-10-15", "to": "2026-10-01"}, "to must be after from"},
	}
	for _, c := range cases {
		text, isErr := call(t, session, c.tool, c.args)
		if !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s %v: got %q (error=%v), want %q", c.tool, c.args, text, isErr, c.want)
		}
	}
}

func TestBreakdownRequiresADimension(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	// The schema marks dimension required, so the SDK rejects the call.
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolUsageBreakdown})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !res.IsError || !strings.Contains(text, "dimension") {
		t.Errorf("got %q (error=%v)", text, res.IsError)
	}
}

func TestForbiddenExplainsTheRole(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.forbidden = true
	text, isErr := call(t, session, ToolUsageSummary, nil)
	if !isErr || !strings.Contains(text, "billing viewer role") {
		t.Errorf("got %q", text)
	}
}

func TestMissingCallerContextIsTheClientsFault(t *testing.T) {
	for name, headers := range map[string]map[string]string{
		"no token":        {ProjectHeader: "web"},
		"no project":      {"Authorization": "Bearer caller-token"},
		"path in project": {"Authorization": "Bearer caller-token", ProjectHeader: "web/../acme"},
	} {
		_, session, _ := setup(t, headers)
		text, isErr := call(t, session, ToolUsageSummary, nil)
		if !isErr || !strings.Contains(text, "configuration problem") {
			t.Errorf("%s: got %q", name, text)
		}
	}
}

func TestBillingAccountTools(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true

	text, isErr := call(t, session, ToolGetBillingAccount, nil)
	if isErr {
		t.Fatalf("get_billing_account: %s", text)
	}
	for _, want := range []string{
		`"displayName": "Acme"`, `"netDays": 30`, `"last4": "4242"`, `"default": true`,
		// The contract, its term and its fees, and the account's discounts.
		`"summary": "Contract since 18 April 2026, with 1 fixed fee, plus usage at the account's rates. 36-month term, until 18 April 2029. Then it renews for 12 months at a time, at the same prices."`,
		`"endsAt": "2029-04-18"`, `"renewalDueAt": "2029-01-18"`, `"atEnd": "Renew"`,
		`"price": "$2,400 / month"`, `"quantity": "2 × $1,200"`, `"billed": "In advance"`,
		`"summary": "Discounts on 1 of the account's 2 prices"`,
		// A contract that has started bills on its own day.
		`"label": "18 Oct - 18 Nov 2026"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("get_billing_account is missing %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, `"plan"`) || milo.entitlementReads != 0 {
		t.Errorf("the plan isn't readable by customers, so it isn't looked up (%d reads):\n%s", milo.entitlementReads, text)
	}
	// Contact details, card internals and SKUs never reach the model.
	for _, leak := range []string{"billing@acme.example", "1 Main St", "424242", "issuerIdentificationNumber", "SKU-", `"sku"`} {
		if strings.Contains(text, leak) {
			t.Errorf("get_billing_account leaks %q:\n%s", leak, text)
		}
	}

	text, isErr = call(t, session, ToolListPaymentMethods, nil)
	if isErr || !strings.Contains(text, "pm-card") || strings.Contains(text, "pm-other-account") || strings.Contains(text, "1 Main St") {
		t.Errorf("list_payment_methods: %s", text)
	}

	text, isErr = call(t, session, ToolListInvoices, nil)
	if isErr || !strings.Contains(text, "acme-main-2026-09") || strings.Contains(text, "acme-main-2026-08") {
		t.Errorf("list_invoices should show only OpenMeter invoices: %s", text)
	}
	if !strings.Contains(text, "https://invoice.stripe.com/i/acct_1/test_9") || !strings.Contains(text, `"total": "$12.50"`) {
		t.Errorf("list_invoices: %s", text)
	}

	text, isErr = call(t, session, ToolListInvoices, map[string]any{"status": "Unpaid"})
	if !isErr || !strings.Contains(text, "Unknown status") {
		t.Errorf("bad status: %s", text)
	}
}

func TestListPrices(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true

	text, isErr := call(t, session, ToolListPrices, nil)
	if isErr {
		t.Fatalf("list_prices: %s", text)
	}
	var list priceList
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("not a price list: %v\n%s", err, text)
	}
	if list.BillingAccount != "acme-main" || list.Currency != "USD" || len(list.Prices) != 3 || list.Total != 0 {
		t.Fatalf("list = %+v", list)
	}
	// The contract's fee, then usage by service and name.
	fee, egress, requests := list.Prices[0], list.Prices[1], list.Prices[2]
	if fee.Name != "Dedicated server" || !fee.InContract || fee.Price != "$2,400 / month" {
		t.Errorf("fee = %+v", fee)
	}
	if egress.Name != "ALB Egress" || egress.Service != "Networking" || egress.DiscountPercent != 20 || len(egress.Tiers) != 2 ||
		egress.Tiers[0] != (usagereport.PriceTier{Range: "0 – 200 GB", Price: "Free"}) || egress.Tiers[1].Price != "$0.05 per GB" {
		t.Errorf("egress = %+v", egress)
	}
	if requests.Price != "$1.00 per million requests" || requests.Meter != "networking.datumapis.com/gateway/requests" {
		t.Errorf("requests = %+v", requests)
	}
	if list.Discounts == nil || len(list.Notes) != 1 || !strings.Contains(list.Notes[0], "before discounts") {
		t.Errorf("discounts = %+v, notes = %v", list.Discounts, list.Notes)
	}
	if strings.Contains(text, "SKU-") || strings.Contains(text, `"sku"`) {
		t.Errorf("list_prices leaks a SKU:\n%s", text)
	}

	text, _ = call(t, session, ToolListPrices, map[string]any{"search": "egress"})
	list = priceList{}
	_ = json.Unmarshal([]byte(text), &list)
	if len(list.Prices) != 1 || list.Prices[0].Name != "ALB Egress" || list.Total != 3 {
		t.Errorf("search: %+v", list)
	}

	text, _ = call(t, session, ToolListPrices, map[string]any{"type": "fees"})
	list = priceList{}
	_ = json.Unmarshal([]byte(text), &list)
	if len(list.Prices) != 1 || list.Prices[0].Type != "Recurring" {
		t.Errorf("fees: %+v", list)
	}

	text, _ = call(t, session, ToolListPrices, map[string]any{"search": "gpu"})
	if !strings.Contains(text, "None of the account's 3 prices match") {
		t.Errorf("no match: %s", text)
	}

	text, isErr = call(t, session, ToolListPrices, map[string]any{"type": "rates"})
	if !isErr || !strings.Contains(text, "Unknown type") {
		t.Errorf("bad type: %s", text)
	}
}

func TestGetBalance(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true

	text, isErr := call(t, session, ToolGetBalance, nil)
	if isErr {
		t.Fatalf("get_balance: %s", text)
	}
	var got balanceResult
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("not a balance: %v\n%s", err, text)
	}
	if got.BillingAccount != "acme-main" || got.CreditRemaining != "$80.00" || got.AmountOwed != "$0" || got.CurrentPeriod.AmountDue != "$0" {
		t.Errorf("balance = %+v", got)
	}
	if !strings.HasPrefix(got.Summary, "$80.00 of credit left; nothing owed") {
		t.Errorf("summary = %q", got.Summary)
	}
	// The account's active grant, with its reason; the expired one is
	// counted, and another account's is never seen.
	if len(got.Credits) != 1 || got.Credits[0].Reason != "Promotional" || got.Credits[0].Remaining != "$80.00" || got.Credits[0].ExpiresAt != "2027-01-01" {
		t.Errorf("credits = %+v", got.Credits)
	}
	if got.EndedCredits != 1 || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "includeEnded") || strings.Contains(text, "999.00") {
		t.Errorf("ended = %d, notes = %v", got.EndedCredits, got.Notes)
	}

	text, _ = call(t, session, ToolGetBalance, map[string]any{"includeEnded": true})
	if !strings.Contains(text, `"status": "Expired"`) {
		t.Errorf("includeEnded: %s", text)
	}

	// Without the live balance the grants still answer part of the question.
	milo.noBalance = true
	text, isErr = call(t, session, ToolGetBalance, nil)
	if isErr || !strings.Contains(text, "The live balance isn't available right now") || !strings.Contains(text, `"amount": "$500.00"`) || strings.Contains(text, "creditRemaining") {
		t.Errorf("without the balance: %s", text)
	}

	milo.noGrants = true
	text, isErr = call(t, session, ToolGetBalance, nil)
	if !isErr || !strings.Contains(text, "temporarily unavailable") {
		t.Errorf("without either: %s (error=%v)", text, isErr)
	}
}

func TestBillingAccountToolsExplainMissingAccess(t *testing.T) {
	milo, session, _ := setup(t, asCaller)
	// The organization's billing resources are forbidden to this caller.
	text, isErr := call(t, session, ToolListInvoices, nil)
	if !isErr || !strings.Contains(text, "organization role") {
		t.Errorf("forbidden: %s", text)
	}

	milo.paymentTerms, milo.unbound = true, true
	text, isErr = call(t, session, ToolGetBillingAccount, nil)
	if !isErr || !strings.Contains(text, "isn't bound to a billing account") {
		t.Errorf("unbound: %s", text)
	}
}

func TestListMetersLeavesOutDeprecated(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	text, isErr := call(t, session, ToolListMeters, nil)
	if isErr || !strings.Contains(text, "ALB Egress") || strings.Contains(text, `"Old"`) {
		t.Errorf("got %s", text)
	}
	if !strings.Contains(text, `"project_name"`) {
		t.Errorf("dimensions should include system dimensions: %s", text)
	}
}

func TestServesKnowledgeAndRunbooks(t *testing.T) {
	_, _, base := setup(t, asCaller)
	for path, want := range map[string]int{
		"/llms-full.txt":                    http.StatusOK,
		"/runbooks/explain-spend.md":        http.StatusOK,
		"/runbooks/usage-spike.md":          http.StatusOK,
		"/runbooks/contract-and-renewal.md": http.StatusOK,
		"/runbooks/what-will-i-pay.md":      http.StatusOK,
		"/runbooks/missing.md":              http.StatusNotFound,
		HealthzPath:                         http.StatusOK,
	} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestCheckBaseConfig(t *testing.T) {
	for host, ok := range map[string]bool{
		"https://api.example.com":           true,
		"api.example.com":                   true,
		"":                                  false,
		"https://user:pw@api.example.com":   false,
		"https://api.example.com/some/path": false,
	} {
		err := CheckBaseConfig(&rest.Config{Host: host})
		if (err == nil) != ok {
			t.Errorf("%q: err = %v", host, err)
		}
	}
}
