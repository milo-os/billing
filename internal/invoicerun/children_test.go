// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func showChildPeriods(cps []ChildPeriod) string {
	var out []string
	for _, cp := range cps {
		out = append(out, cp.Child+" "+cp.Period.String()+" "+strconv.FormatInt(cp.Commitment, 10))
	}
	return strings.Join(out, "\n")
}

func TestChildPeriods(t *testing.T) {
	power := []Child{{Key: "power", ParentKey: "rack"}}
	// A 10 kW reservation from 10 December with a stub to 1 January, 12 kW
	// from February, on an account invoiced on the 15th.
	rack := Service{
		Key: "rack", StartsAt: d("2026-12-10"), BillingStartsAt: d("2027-01-01"),
		Terms: []Terms{
			{From: d("2026-12-10"), Quantity: 10, UnitAmount: rat("100"), IntervalMonths: 1},
			{From: d("2027-02-01"), Quantity: 12, UnitAmount: rat("100"), IntervalMonths: 1},
		},
	}
	in := Input{Date: d("2027-03-15"), InvoiceDay: 15, Services: []Service{rack}}

	tests := []struct {
		name       string
		usageStart time.Time
		invoiced   []time.Time
		reopened   []Period
		services   []Service
		want       string
	}{{
		name:       "never invoiced: every period that has ended, the stub included, at the commitment it started with",
		usageStart: d("2026-12-01"),
		want: "power 2026-12-10/2027-01-01 10\npower 2027-01-01/2027-02-01 10\n" +
			"power 2027-02-01/2027-03-01 12",
	}, {
		name:       "a period that starts before billing's usage isn't measured",
		usageStart: d("2027-01-15"),
		want:       "power 2027-02-01/2027-03-01 12",
	}, {
		name:       "billing's usage starting during the day the stub starts",
		usageStart: d("2026-12-10").Add(10*time.Hour + 30*time.Minute),
		want: "power 2026-12-10/2027-01-01 10\npower 2027-01-01/2027-02-01 10\n" +
			"power 2027-02-01/2027-03-01 12",
	}, {
		name:       "a period closed to late usage before the last invoice isn't measured again",
		usageStart: d("2026-12-01"),
		invoiced:   []time.Time{d("2027-01-15"), d("2027-02-15")},
		want:       "power 2027-01-01/2027-02-01 10\npower 2027-02-01/2027-03-01 12",
	}, {
		name:       "unless a voided invoice reopened it",
		usageStart: d("2026-12-01"),
		invoiced:   []time.Time{d("2027-01-15"), d("2027-02-15")},
		reopened:   []Period{{d("2026-12-15"), d("2027-01-15")}},
		want: "power 2026-12-10/2027-01-01 10\npower 2027-01-01/2027-02-01 10\n" +
			"power 2027-02-01/2027-03-01 12",
	}, {
		name:       "no master periods after the master ends",
		usageStart: d("2026-12-01"),
		services: func() []Service {
			ended := rack
			ended.EndsAt = dp("2027-01-20")
			return []Service{ended}
		}(),
		want: "power 2026-12-10/2027-01-01 10\npower 2027-01-01/2027-02-01 10",
	}, {
		name:       "no master, no periods",
		usageStart: d("2026-12-01"),
		services:   []Service{monthly("other", "2026-12-01", 1, "1")},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := in
			if tt.services != nil {
				in.Services = tt.services
			}
			got := showChildPeriods(in.ChildPeriods(tt.usageStart, power, tt.invoiced, tt.reopened, nil))
			if got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

func TestOverage(t *testing.T) {
	cp := ChildPeriod{Child: "power", Parent: "rack", Period: Period{d("2027-01-01"), d("2027-02-01")}, Commitment: 10}
	tests := []struct {
		usage, quantity, amount, discount string
	}{
		{usage: "12.25", quantity: "2.25", amount: "337.50", discount: "33.75"},
		{usage: "10", quantity: "0", amount: "0.00", discount: "0.00"},
		{usage: "7", quantity: "0", amount: "0.00", discount: "0.00"},
	}
	for _, tt := range tests {
		u := Overage(cp, rat(tt.usage), rat("150"), 10)
		if u.Quantity != tt.quantity || u.AmountBeforeDiscounts.FloatString(2) != tt.amount ||
			u.Discount.FloatString(2) != tt.discount || !u.Overage || u.Commitment != 10 || u.Key != "power" {
			t.Errorf("%s kW: %+v", tt.usage, u)
		}
	}
}

// Overage for a master period an invoice has gone out since is late, even
// when that invoice had no overage for it. Billed again from a voided
// invoice's overage for that child and period, it isn't; voided plain usage
// over the same days doesn't change that.
func TestChildPeriodsLate(t *testing.T) {
	rack := monthly("rack", "2027-01-01", 10, "100")
	in := Input{Date: d("2027-03-01"), InvoiceDay: 1, Services: []Service{rack}}
	power := []Child{{Key: "power", ParentKey: "rack"}}
	january := Period{d("2027-01-01"), d("2027-02-01")}
	late := func(reopened []Period, voided map[string][]Period) string {
		var out []string
		for _, cp := range in.ChildPeriods(d("2027-01-01"), power, []time.Time{d("2027-02-01")}, reopened, voided) {
			out = append(out, cp.Period.String()+" "+strconv.FormatBool(cp.Late))
		}
		return strings.Join(out, ", ")
	}
	tests := []struct {
		name     string
		reopened []Period
		voided   map[string][]Period
		want     string
	}{
		{name: "nothing voided", want: "2027-01-01/2027-02-01 true, 2027-02-01/2027-03-01 false"},
		{name: "plain usage voided", reopened: []Period{january}, want: "2027-01-01/2027-02-01 true, 2027-02-01/2027-03-01 false"},
		{name: "another child's overage voided", reopened: []Period{january}, voided: map[string][]Period{"bandwidth": {january}},
			want: "2027-01-01/2027-02-01 true, 2027-02-01/2027-03-01 false"},
		{name: "its overage voided", reopened: []Period{january}, voided: map[string][]Period{"power": {january}},
			want: "2027-01-01/2027-02-01 false, 2027-02-01/2027-03-01 false"},
	}
	for _, tt := range tests {
		if got := late(tt.reopened, tt.voided); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
	cp := ChildPeriod{Child: "power", Period: january, Commitment: 10, Late: true}
	a := &account{t: t, invoiceDay: 1}
	a.expectWithUsage("2027-03-01", []PricedUsage{Overage(cp, rat("12"), rat("150"), 0)},
		"Usage LateOverage power 1 Jan 2027..31 Jan 2027 300.00")
}

// Overage bills once for its master's period, and late usage tops it up.
func TestOverageLines(t *testing.T) {
	cp := ChildPeriod{Child: "power", Parent: "rack", Period: Period{d("2027-01-01"), d("2027-02-01")}, Commitment: 10}
	a := &account{t: t, invoiceDay: 1}
	a.expectWithUsage("2027-02-01", []PricedUsage{Overage(cp, rat("12"), rat("150"), 0)},
		"Usage Overage power 1 Jan 2027..31 Jan 2027 300.00")
	a.expectWithUsage("2027-03-01", []PricedUsage{Overage(cp, rat("12"), rat("150"), 0)})
	a.expectWithUsage("2027-03-01", []PricedUsage{Overage(cp, rat("13"), rat("150"), 0)},
		"Usage LateOverage power 1 Jan 2027..31 Jan 2027 150.00")
}
