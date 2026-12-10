// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/usagereport"
)

// datumClient turns the public PriceList read into advice: a missing list
// is not an error, the rest are.
func TestDatumClientPublicPriceList(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		nilList bool
		wantErr string
	}{
		{"published", http.StatusOK, false, ""},
		{"not published yet", http.StatusNotFound, true, ""},
		{"session expired", http.StatusUnauthorized, true, "datumctl login"},
		{"forbidden", http.StatusForbidden, true, "readable by anyone signed in"},
		{"unavailable", http.StatusServiceUnavailable, true, "unavailable"},
		{"other failure", http.StatusInternalServerError, true, "HTTP 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"metadata":{"name":"public"}}`))
				} else {
					_, _ = w.Write([]byte(`{"message":"nope"}`))
				}
			}))
			t.Cleanup(server.Close)
			c := &datumClient{client: &usagereport.Client{BaseURL: server.URL, HTTP: server.Client(),
				Token: func() (string, error) { return "t", nil }}}

			pl, err := c.publicPriceList(context.Background())
			if path != "/apis/billing.miloapis.com/v1alpha1/pricelists/public" {
				t.Errorf("path = %s", path)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if tc.nilList != (pl == nil) {
				t.Errorf("list = %+v, want nil: %v", pl, tc.nilList)
			}
		})
	}
}

func TestPublicPricesTableEdgeCases(t *testing.T) {
	complete := func(pl *billingv1alpha1.PriceList) *billingv1alpha1.PriceList {
		pl.Status.Conditions = []metav1.Condition{{Type: "Complete", Status: metav1.ConditionTrue}}
		return pl
	}
	mixed := func() *billingv1alpha1.PriceList {
		pl := sameAsAcme()
		pl.Status.Sections[1].Items[0].Price.Currency = "EUR"
		return pl
	}
	perRegion := func() *billingv1alpha1.PriceList {
		pl := sameAsAcme()
		price := plUsage("model-v1", "ai.datumapis.com", "ai.datumapis.com/model/tokens", "token", plRate("0.000002", "token"))
		price.Rates[0].For = "region: eu"
		pl.Status.Sections[1].Items = append(pl.Status.Sections[1].Items, plItem("Model tokens", "", price))
		fee := &billingv1alpha1.PriceListPrice{ServicePricing: "support-v1", ChargeType: billingv1alpha1.ChargeTypeRecurring,
			Currency: "USD", Amount: "500.00", Quantity: 1, Interval: billingv1alpha1.ChargeIntervalMonthly, Display: "$500 / month"}
		pl.Status.Sections[1].Items = append(pl.Status.Sections[1].Items, plItem("Business support", "", fee))
		return pl
	}

	cases := []struct {
		name    string
		list    *billingv1alpha1.PriceList
		want    []string
		notWant []string
	}{
		{"Complete=True says nothing is unlisted", complete(sameAsAcme()), []string{"Public prices in USD"}, []string{"aren't listed yet", "isn't listed yet"}},
		{"mixed currencies: no single currency in the header, each price says its own",
			mixed(), []string{"Public prices, before discounts and taxes", "(EUR)", "(USD)"}, []string{"Public prices in USD"}},
		{"per-dimension rate and a fee", perRegion(), []string{"region: eu: ", "$500 / month", "Business support"}, nil},
		{"list with no items", &billingv1alpha1.PriceList{}, []string{"The public price list has no prices yet."}, []string{"SECTION"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := billingAPI()
			client.priceList = tc.list
			out := mustBilling(t, client, "prices", "--public")
			wantAll(t, out, tc.want...)
			for _, s := range tc.notWant {
				if strings.Contains(out, s) {
					t.Errorf("output should not contain %q:\n%s", s, out)
				}
			}
		})
	}
}

// --public validates --type like the account view does.
func TestPublicPricesInvalidType(t *testing.T) {
	_, err := billing(t, billingAPI(), "prices", "--public", "--type", "bogus")
	var usageErr *usageError
	if err == nil || !asUsageError(err, &usageErr) {
		t.Errorf("--type bogus: got %v, want a usage error", err)
	}
}

func asUsageError(err error, target **usageError) bool {
	u, ok := err.(*usageError)
	if ok {
		*target = u
	}
	return ok
}
