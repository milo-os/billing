// SPDX-License-Identifier: AGPL-3.0-only

package mcpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"go.miloapis.com/billing/internal/usagereport"
)

func estimateResult(t *testing.T, text string) estimateCostResult {
	t.Helper()
	var out estimateCostResult
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("not an estimate: %v\n%s", err, text)
	}
	return out
}

func usageArgs(pairs ...string) []any {
	var out []any
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, map[string]any{"item": pairs[i], "quantity": pairs[i+1]})
	}
	return out
}

// estimateSetup is a caller who can read acme-main, with the public list.
func estimateSetup(t *testing.T) (*fakeMilo, func(args map[string]any) (string, bool)) {
	t.Helper()
	milo, session, _ := setup(t, asCaller)
	milo.paymentTerms = true
	milo.priceList = testPublicList
	return milo, func(args map[string]any) (string, bool) { return call(t, session, ToolEstimateCost, args) }
}

func TestEstimateCostAtAccountPrices(t *testing.T) {
	milo, estimate := estimateSetup(t)
	text, isErr := estimate(map[string]any{"usage": usageArgs(
		"egress", "800GB",
		"networking.datumapis.com/gateway/requests", "50M",
	)})
	if isErr {
		t.Fatalf("estimate_cost: %s", text)
	}
	out := estimateResult(t, text)
	if out.Public || !out.Published || out.BillingAccount != "acme-main" || !out.Complete || out.Currency != "USD" {
		t.Fatalf("estimate = %+v", out)
	}
	// Egress: acme's 200 GB allowance, then 600 GB at $0.05, 20% off.
	// Requests: 50M at $0.000001. The fee isn't asked for.
	if out.Subtotal != "80.00" || out.Discounts != "6.00" || out.Total != "74.00" || len(out.Lines) != 2 {
		t.Fatalf("totals %s - %s = %s, lines %+v", out.Subtotal, out.Discounts, out.Total, out.Lines)
	}
	egress, requests := out.Lines[0], out.Lines[1]
	if egress.Item != "Egress data" || egress.ServicePricing != "egress-v1" || len(egress.Bands) != 2 ||
		egress.Bands[1].Quantity != "600" || egress.Bands[1].Rate != "0.05" || egress.Bands[1].Amount != "30.00" ||
		egress.Discount != "6.00" || egress.AfterDiscount != "24.00" {
		t.Errorf("egress = %+v", egress)
	}
	// The public egress price is cheaper; requests cost the same.
	if egress.Standard == nil || egress.Standard.Amount != "24.00" || egress.Standard.RateDisplay != "From $0.04 per GB" {
		t.Errorf("egress standard = %+v", egress.Standard)
	}
	if requests.Item != "ALB requests" || requests.Amount != "50.00" || requests.Standard != nil {
		t.Errorf("requests = %+v", requests)
	}
	for _, want := range []string{usagereport.NoteRounding, usagereport.NoteInvoiceDifference, usagereport.NoteFeesLeftOut} {
		if !hasNote(out.Notes, want) {
			t.Errorf("notes are missing %q: %v", want, out.Notes)
		}
	}
	// Read as the caller.
	if len(milo.priceListReads) != 1 || milo.priceListReads[0] != "Bearer caller-token" {
		t.Errorf("reads = %v", milo.priceListReads)
	}
}

func TestEstimateCostIncludesFeesWhenAsked(t *testing.T) {
	_, estimate := estimateSetup(t)
	text, isErr := estimate(map[string]any{"usage": usageArgs("egress", "800GB"), "includeFees": true})
	if isErr {
		t.Fatalf("estimate_cost: %s", text)
	}
	out := estimateResult(t, text)
	if out.Total != "2424.00" || len(out.Lines) != 2 || out.Lines[1].Kind != "fee" || out.Lines[1].Amount != "2400.00" {
		t.Errorf("estimate = %+v", out)
	}
	if !hasNote(out.Notes, usagereport.NoteFeeShare) || hasNote(out.Notes, usagereport.NoteFeesLeftOut) {
		t.Errorf("notes = %v", out.Notes)
	}
}

func TestEstimateCostIncomplete(t *testing.T) {
	_, estimate := estimateSetup(t)
	out := estimateResult(t, mustText(t, estimate, map[string]any{"usage": usageArgs(
		"egress", "100", "private-links", "10GB", "gpu", "5",
	)}))
	if out.Complete || out.Total != "" || out.Subtotal != "0.00" || len(out.Unpriced) != 2 {
		t.Fatalf("estimate = %+v", out)
	}
	if !strings.Contains(out.Unpriced[0].Reason, "announced") || out.Unpriced[1].Item != "gpu" {
		t.Errorf("unpriced = %+v", out.Unpriced)
	}
	if !hasNote(out.Notes, usagereport.NoteIncomplete) {
		t.Errorf("notes = %v", out.Notes)
	}
}

func TestEstimateCostWithDimensions(t *testing.T) {
	_, estimate := estimateSetup(t)
	out := estimateResult(t, mustText(t, estimate, map[string]any{"usage": []any{
		map[string]any{"item": "egress", "quantity": "800GB", "dimensions": map[string]any{"region": "eu"}},
	}}))
	// acme's egress has one rate, so the region changes nothing.
	if !out.Complete || out.Lines[0].Amount != "30.00" {
		t.Errorf("estimate = %+v", out)
	}
}

func TestEstimateCostWhenPublicPricesCantBeRead(t *testing.T) {
	milo, estimate := estimateSetup(t)
	milo.priceListStatus = http.StatusInternalServerError
	out := estimateResult(t, mustText(t, estimate, map[string]any{"usage": usageArgs(
		"networking.datumapis.com/gateway/egress-bytes", "800GB", "egress", "1",
	)}))
	// Priced by meter, without a standard; an item name means nothing now.
	if len(out.Lines) != 1 || out.Lines[0].Standard != nil || len(out.Unpriced) != 1 || !hasNote(out.Notes, "couldn't be read") {
		t.Errorf("estimate = %+v", out)
	}
}

func TestEstimateCostAtPublicPrices(t *testing.T) {
	milo, estimate := estimateSetup(t)
	text, isErr := estimate(map[string]any{"public": true, "usage": usageArgs("egress", "800GB")})
	if isErr {
		t.Fatalf("estimate_cost: %s", text)
	}
	out := estimateResult(t, text)
	// Public egress: 600 GB at $0.04.
	if !out.Public || !out.Published || out.BillingAccount != "" || out.Total != "24.00" {
		t.Fatalf("estimate = %+v", out)
	}
	if out.Notes[0] != publicPricesLabelNote {
		t.Errorf("first note = %q", out.Notes[0])
	}
	if len(milo.priceListReads) != 1 || milo.priceListReads[0] != "Bearer caller-token" {
		t.Errorf("reads = %v", milo.priceListReads)
	}

	out = estimateResult(t, mustText(t, estimate, map[string]any{"public": true, "includeFees": true,
		"usage": usageArgs("egress", "800GB")}))
	if out.Total != "524.00" {
		t.Errorf("with fees: total = %s", out.Total)
	}
}

func TestEstimateCostPublicNeedsNoProject(t *testing.T) {
	milo, session, _ := setup(t, map[string]string{"Authorization": "Bearer caller-token"})
	milo.priceList = testPublicList
	text, isErr := call(t, session, ToolEstimateCost, map[string]any{"public": true, "usage": usageArgs("egress", "800GB")})
	if isErr || estimateResult(t, text).Total != "24.00" {
		t.Errorf("public without a project: %s", text)
	}
	// An account estimate does need one.
	if text, isErr := call(t, session, ToolEstimateCost, map[string]any{"usage": usageArgs("egress", "800GB")}); !isErr {
		t.Errorf("account without a project: %s", text)
	}
}

func TestEstimateCostPublicNotPublished(t *testing.T) {
	_, session, _ := setup(t, asCaller)
	out := estimateResult(t, mustCall(t, session, ToolEstimateCost, map[string]any{"public": true, "usage": usageArgs("egress", "1")}))
	if !out.Public || out.Published || !hasNote(out.Notes, "isn't published yet") || len(out.Lines) != 0 {
		t.Errorf("estimate = %+v", out)
	}
}

func TestEstimateCostRefuses(t *testing.T) {
	tests := []struct {
		name string
		prep func(*fakeMilo)
		args map[string]any
		says string
	}{
		{"no usage", nil, map[string]any{}, "at least one usage entry"},
		{"no usage, public", nil, map[string]any{"public": true}, "at least one usage entry"},
		// The schema refuses a missing field before the tool runs; the tool
		// refuses an empty one.
		{"an entry without a quantity", nil, map[string]any{"usage": []any{map[string]any{"item": "egress"}}}, `missing properties: ["quantity"]`},
		{"an entry without an item", nil, map[string]any{"usage": []any{map[string]any{"quantity": "1"}}}, `missing properties: ["item"]`},
		{"an empty quantity", nil, map[string]any{"usage": usageArgs("egress", "")}, "an item and a quantity"},
		{"an empty item", nil, map[string]any{"usage": usageArgs("", "1")}, "an item and a quantity"},
		{"a quantity that can't be read", nil, map[string]any{"usage": usageArgs("egress", "lots")}, `Usage "egress": quantity "lots" isn't a number`},
		{"a unit the price doesn't take", nil, map[string]any{"usage": usageArgs("egress", "5h")}, "not per unit of time"},
		{"a bad quantity, public", nil, map[string]any{"public": true, "usage": usageArgs("egress", "lots")}, "isn't a number"},
		{"prices not published", func(m *fakeMilo) { m.unpublished = true }, map[string]any{"usage": usageArgs("egress", "1")}, "aren't published yet"},
		{"no access to the account", func(m *fakeMilo) { m.paymentTerms = false }, map[string]any{"usage": usageArgs("egress", "1")}, "can't see the billing account"},
		{"the public list can't be read", func(m *fakeMilo) { m.priceListStatus = http.StatusInternalServerError },
			map[string]any{"public": true, "usage": usageArgs("egress", "1")}, ""},
		{"the public list is empty", func(m *fakeMilo) { m.priceList = `{"metadata":{"name":"public"},"status":{}}` },
			map[string]any{"public": true, "usage": usageArgs("egress", "1")}, "no prices to estimate with"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			milo, estimate := estimateSetup(t)
			if tt.prep != nil {
				tt.prep(milo)
			}
			text, isErr := estimate(tt.args)
			if !isErr || !strings.Contains(text, tt.says) {
				t.Errorf("got isErr=%v %q, want an error saying %q", isErr, text, tt.says)
			}
		})
	}
}

func mustText(t *testing.T, estimate func(map[string]any) (string, bool), args map[string]any) string {
	t.Helper()
	text, isErr := estimate(args)
	if isErr {
		t.Fatalf("estimate_cost: %s", text)
	}
	return text
}

func TestEstimateCostWithoutABillingAccount(t *testing.T) {
	milo, estimate := estimateSetup(t)
	milo.unbound = true
	text, isErr := estimate(map[string]any{"usage": usageArgs("egress", "1")})
	if !isErr || !strings.Contains(text, publicPricesForAccountNote) {
		t.Errorf("unbound: %s", text)
	}
}

func TestEstimateCostPublicNeedsACaller(t *testing.T) {
	milo, session, _ := setup(t, map[string]string{ProjectHeader: "web"})
	milo.priceList = testPublicList
	if text, isErr := call(t, session, ToolEstimateCost, map[string]any{"public": true, "usage": usageArgs("egress", "1")}); !isErr {
		t.Errorf("no token: %s", text)
	}
}

// A public list that can't read the default Offer keeps its last prices,
// and both kinds of estimate say so.
func TestEstimateCostWithAStalePublicList(t *testing.T) {
	stale := strings.Replace(testPublicList,
		`{"type":"Ready","status":"True","reason":"Resolved","message":"ok","lastTransitionTime":"2026-12-01T09:30:00Z"}`,
		`{"type":"Ready","status":"False","reason":"OfferNotFound","message":"gone","lastTransitionTime":"2026-12-01T09:30:00Z"}`, 1)
	if stale == testPublicList {
		t.Fatal("the test list's Ready condition wasn't found")
	}
	for _, public := range []bool{true, false} {
		milo, estimate := estimateSetup(t)
		milo.priceList = stale
		out := estimateResult(t, mustText(t, estimate, map[string]any{"public": public, "usage": usageArgs("egress", "800GB")}))
		if !hasNote(out.Notes, "its prices are the last ones it had") {
			t.Errorf("public=%v: notes = %v", public, out.Notes)
		}
	}
}
