// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"strings"
	"testing"
)

func dollarsOf(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

var testLimits = Limits{
	UsageChangePercent: 30, UsageChangeAmount: dollarsOf("100"), LateUsage: dollarsOf("100"), FirstInvoice: dollarsOf("5000"),
}

func TestCheck(t *testing.T) {
	// December has 31 days, and February 28.
	december, january := Period{d("2026-12-01"), d("2027-01-01")}, Period{d("2027-01-01"), d("2027-02-01")}
	february := Period{d("2027-02-01"), d("2027-03-01")}
	use := func(p Period, quantity, cost string) PricedUsage {
		return PricedUsage{Key: "cpu", Meter: "cpu-hours", Name: "Compute", Unit: "vcpu-hour", Period: p,
			Quantity: quantity, AmountBeforeDiscounts: dollarsOf(cost)}
	}
	line := func(kind Kind, source Source, amount string) Line {
		return Line{Kind: kind, Source: source, Amount: dollarsOf(amount), Discount: new(big.Rat)}
	}
	discounted := use(january, "9000", "900")
	discounted.Discount = dollarsOf("900")
	sonnet, opus := use(january, "600", "600"), use(january, "400", "400")
	sonnet.Key, opus.Key = "tokens/model=a", "tokens/model=b"
	half1, half2 := use(Period{d("2027-01-01"), d("2027-01-10")}, "300", "300"), use(Period{d("2027-01-10"), d("2027-02-01")}, "700", "700")

	for _, tc := range []struct {
		name   string
		in     CheckInput
		limits func(*Limits)
		// want is each finding, as "Check: message".
		want []string
	}{{
		name: "usage in line with the period before",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000"), use(january, "1300", "1300")}},
	}, {
		name: "usage up",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000"), use(january, "3000.50", "3000.50")}},
		want: []string{"UsageChange: Compute usage is up 200% on the period before: 3000.5 vcpu-hour for $3000.50, from 1000 for $1000.00"},
	}, {
		name: "usage down",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000"), use(january, "500", "500")}},
		want: []string{"UsageChange: Compute usage is down 50% on the period before: 500 vcpu-hour for $500.00, from 1000 for $1000.00"},
	}, {
		name: "usage gone",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000")}},
		want: []string{"UsageChange: Compute usage is down 100% on the period before: 0 vcpu-hour for $0.00, from 1000 for $1000.00"},
	}, {
		name: "usage of something new",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(january, "150", "150")}},
		want: []string{"UsageChange: Compute usage is new this period: 150 vcpu-hour for $150.00, from 0 for $0.00"},
	}, {
		name: "a big change that costs little",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "10", "10"), use(january, "109", "109")}},
	}, {
		name: "a change the discount covers",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{discounted}},
	}, {
		name: "a shorter month at the same rate",
		in:   CheckInput{Periods: []Period{january, february}, Usage: []PricedUsage{use(january, "3100", "3100"), use(february, "2800", "2800")}},
	}, {
		name: "a period cut short by moving the invoice day, at the same rate",
		in: CheckInput{Periods: []Period{december, {d("2027-01-01"), d("2027-01-11")}}, Usage: []PricedUsage{
			use(december, "3100", "3100"), use(Period{d("2027-01-01"), d("2027-01-11")}, "1000", "1000")}},
	}, {
		name: "use moving from one model to another",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000"), sonnet, opus}},
	}, {
		name: "a change of Offer part way through",
		in:   CheckInput{Periods: []Period{december, january}, Usage: []PricedUsage{use(december, "1000", "1000"), half1, half2}},
	}, {
		name: "usage over an older period isn't compared",
		in: CheckInput{Periods: []Period{{d("2026-11-01"), d("2026-12-01")}, december, january}, Usage: []PricedUsage{
			use(Period{d("2026-11-01"), d("2026-12-01")}, "9000", "9000"), use(december, "1000", "1000"), use(january, "1000", "1000")}},
	}, {
		name: "late usage at the limit",
		in:   CheckInput{Lines: []Line{line(KindLateUsage, SourceUsage, "60"), line(KindLateUsage, SourceUsage, "40")}},
	}, {
		name: "late usage over the limit",
		in:   CheckInput{Lines: []Line{line(KindLateUsage, SourceUsage, "60"), line(KindLateUsage, SourceUsage, "40.01"), line(KindUsage, SourceUsage, "900")}},
		want: []string{"LateUsage: $100.01 of usage arrived after the invoice for its period went out, over the limit of $100.00"},
	}, {
		name: "late overage counts as late usage",
		in:   CheckInput{Lines: []Line{line(KindLateUsage, SourceUsage, "60"), line(KindLateOverage, SourceUsage, "50000"), line(KindOverage, SourceUsage, "900")}},
		want: []string{"LateUsage: $50060.00 of usage arrived after the invoice for its period went out, over the limit of $100.00"},
	}, {
		name: "a large first invoice",
		in:   CheckInput{First: true, Lines: []Line{line(KindPeriod, SourceService, "4000"), line(KindUsage, SourceUsage, "1000.01")}},
		want: []string{"LargeFirstInvoice: it's the account's first invoice and comes to $5000.01, over the limit of $5000.00"},
	}, {
		name: "a large invoice that isn't the first",
		in:   CheckInput{Lines: []Line{line(KindPeriod, SourceService, "40000")}},
	}, {
		name: "large first usage",
		in:   CheckInput{Periods: []Period{january}, Lines: []Line{line(KindPeriod, SourceService, "40000"), line(KindUsage, SourceUsage, "6000")}},
		want: []string{"LargeFirstInvoice: it has the account's first usage, which comes to $6000.00, over the limit of $5000.00"},
	}, {
		name: "small first usage on a large contract",
		in:   CheckInput{Periods: []Period{january}, Lines: []Line{line(KindPeriod, SourceService, "40000"), line(KindUsage, SourceUsage, "60")}},
	}, {
		name:   "checks turned off",
		in:     CheckInput{First: true, Lines: []Line{line(KindPeriod, SourceService, "40000"), line(KindLateUsage, SourceUsage, "400")}},
		limits: func(l *Limits) { l.Off = []string{CheckLargeFirstInvoice, CheckLateUsage} },
	}, {
		name:   "a limit of nothing holds anything",
		in:     CheckInput{First: true, Lines: []Line{line(KindPeriod, SourceService, "1")}},
		limits: func(l *Limits) { l.FirstInvoice = new(big.Rat) },
		want:   []string{"LargeFirstInvoice: it's the account's first invoice and comes to $1.00, over the limit of $0.00"},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			limits := testLimits
			if tc.limits != nil {
				tc.limits(&limits)
			}
			var got []string
			for _, f := range Check(tc.in, limits) {
				got = append(got, f.Check+": "+f.Message)
			}
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// A child's overage that rises on the master period before, by enough,
// holds the invoice like a change in usage. A fall doesn't: overage is often
// nothing.
func TestCheckOverageRises(t *testing.T) {
	january, february := Period{d("2027-01-01"), d("2027-02-01")}, Period{d("2027-02-01"), d("2027-03-01")}
	overage := func(cost string, late bool) PricedUsage {
		return PricedUsage{Key: "power@overage", Name: "Power Overage", Unit: "kW", Period: february, Quantity: "4",
			AmountBeforeDiscounts: dollarsOf(cost), Overage: true, Late: late}
	}
	billed := func(cost string) []BilledLine {
		return []BilledLine{{Usage: true, Key: "power@overage", Period: january, Amount: dollarsOf(cost), Discount: new(big.Rat)}}
	}
	// January has 31 days and February 28: January's $155 is $140 over as
	// many days.
	for _, tc := range []struct {
		name string
		in   CheckInput
		want string
	}{
		{name: "a rise", in: CheckInput{Overage: []PricedUsage{overage("600", false)}, Billed: billed("155")},
			want: "UsageChange: Power Overage overage is up 329% on the period before: 4 kW above the commitment for $600.00, from $140.00"},
		{name: "new this period", in: CheckInput{Overage: []PricedUsage{overage("600", false)}},
			want: "UsageChange: Power Overage overage is new this period: 4 kW above the commitment for $600.00, from $0.00"},
		{name: "a small rise", in: CheckInput{Overage: []PricedUsage{overage("230", false)}, Billed: billed("155")}},
		{name: "a rise under the percentage", in: CheckInput{Overage: []PricedUsage{overage("1100", false)}, Billed: billed("1000")}},
		{name: "a fall", in: CheckInput{Overage: []PricedUsage{overage("0", false)}, Billed: billed("600")}},
		{name: "late overage is the late usage check's", in: CheckInput{Overage: []PricedUsage{overage("600", true)}}},
	} {
		var got []string
		for _, f := range Check(tc.in, Limits{UsageChangePercent: 30, UsageChangeAmount: dollarsOf("100")}) {
			got = append(got, f.Check+": "+f.Message)
		}
		if strings.Join(got, "\n") != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, strings.Join(got, "\n"), tc.want)
		}
	}
}
