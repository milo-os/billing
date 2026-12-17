// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestNextInvoiceDate(t *testing.T) {
	for _, tt := range []struct {
		after string
		day   int
		want  string
	}{
		{"2027-01-01", 1, "2027-02-01"},
		{"2027-01-01", 15, "2027-01-15"},
		{"2027-01-15", 1, "2027-02-01"},
		{"2027-01-28", 28, "2027-02-28"},
		{"2027-12-20", 5, "2028-01-05"},
	} {
		if got := NextInvoiceDate(d(tt.after), tt.day); !got.Equal(d(tt.want)) {
			t.Errorf("after %s on the %d: %s, want %s", tt.after, tt.day, got.Format(time.DateOnly), tt.want)
		}
	}
}

// Usage periods run from one invoice to the next, so a period already
// billed keeps its dates after the invoice day moves.
func TestUsagePeriodsAfterAMove(t *testing.T) {
	invoiced := []time.Time{d("2026-12-01"), d("2027-01-01"), d("2027-01-15")}
	for date, want := range map[string]string{
		"2027-01-15": "2026-12-01/2027-01-01 2027-01-01/2027-01-15",
		// January's first half can still get late events, and December's
		// closed on 31 January.
		"2027-02-15": "2026-12-01/2027-01-01 2027-01-01/2027-01-15 2027-01-15/2027-02-15",
		"2027-03-15": "2027-01-15/2027-02-15 2027-02-15/2027-03-15",
	} {
		dates := invoiced
		if date == "2027-03-15" {
			dates = append([]time.Time{d("2027-02-15")}, invoiced...)
		}
		var got []string
		for _, p := range UsagePeriods(d(date), d("2026-01-01"), dates, nil) {
			got = append(got, p.String())
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v, want %s", date, got, want)
		}
	}
}

// Moving the day, either way and at any point, bills every period of every
// service once, whole, and never after it started for one billed in
// advance.
func TestMovingTheDayBillsEachPeriodOnce(t *testing.T) {
	made := d("2026-12-20")
	terms := func(months int, inArrears bool) []Terms {
		return []Terms{{From: made, Quantity: 1, UnitAmount: big.NewRat(100, 1), IntervalMonths: months, InArrears: inArrears}}
	}
	services := []Service{
		{Key: "first", StartsAt: d("2027-01-01"), BillingStartsAt: d("2027-01-01"), Terms: terms(1, false)},
		{Key: "twentieth", StartsAt: d("2027-01-20"), BillingStartsAt: d("2027-01-20"), Terms: terms(1, false)},
		{Key: "quarterly", StartsAt: d("2027-01-10"), BillingStartsAt: d("2027-01-10"), Terms: terms(3, false)},
		{Key: "arrears", StartsAt: d("2027-01-01"), BillingStartsAt: d("2027-01-01"), Terms: terms(1, true)},
		{Key: "aligned", AlignToInvoiceDate: true, StartsAt: d("2027-01-12"), BillingStartsAt: d("2027-01-12"), Terms: terms(1, false)},
	}
	for to := 1; to <= 28; to++ {
		for moveAfter := 1; moveAfter <= 4; moveAfter++ {
			day, date := 1, d("2027-01-01")
			var (
				billed  []BilledLine
				earlier []EarlierDay
			)
			for n := 1; date.Before(d("2027-12-01")); n++ {
				lines, err := Lines(Input{Date: date, InvoiceDay: day, EarlierDays: earlier, Services: services, Billed: billed})
				if err != nil {
					t.Fatal(err)
				}
				for _, l := range lines {
					if l.Kind != KindPeriod && l.Kind != KindStub {
						t.Fatalf("to the %d after %d invoices, %s: %s", to, moveAfter, date.Format(time.DateOnly), show(l))
					}
					if l.Key != "arrears" && n > 1 && l.Period.Start.Before(date) {
						t.Fatalf("to the %d after %d invoices: billed on %s, after it started: %s", to, moveAfter, date.Format(time.DateOnly), show(l))
					}
					billed = append(billed, BilledLine{Key: l.Key, Period: l.Period, Amount: l.Amount, Discount: l.Discount})
				}
				if n == moveAfter && to != day {
					earlier = append(earlier, EarlierDay{Day: day, Until: date.Add(time.Hour)})
					day = to
				}
				next := NextInvoiceDate(date, day)
				if next.After(date.AddDate(0, 1, 0)) {
					t.Fatalf("to the %d: %s then %s, more than a month", to, date, next)
				}
				date = next
			}
			// Each service's periods follow on from each other, with no gap
			// or overlap.
			ends := map[string]time.Time{}
			for _, b := range billed {
				if end, ok := ends[b.Key]; ok && !end.Equal(b.Period.Start) {
					t.Fatalf("to the %d after %d invoices: %s billed to %s, then %s", to, moveAfter, b.Key, end.Format(time.DateOnly), b.Period)
				}
				ends[b.Key] = b.Period.End
			}
			for _, svc := range services {
				if ends[svc.Key].Before(d("2027-11-01")) {
					t.Errorf("to the %d after %d invoices: %s billed only to %s", to, moveAfter, svc.Key, ends[svc.Key].Format(time.DateOnly))
				}
			}
		}
	}
}

// A service lined up with the invoice date renews on the day it was made
// under: the old one from before a move, the new one after it.
func TestAlignedServiceKeepsItsDay(t *testing.T) {
	aligned := func(key, made string) Service {
		return Service{Key: key, AlignToInvoiceDate: true, StartsAt: d("2027-03-10"), BillingStartsAt: d("2027-03-10"),
			Terms: []Terms{{From: d("2027-03-10"), MadeAt: d(made), Quantity: 1, UnitAmount: rat("310"), IntervalMonths: 1}}}
	}
	lines, err := Lines(Input{
		Date: d("2027-03-15"), InvoiceDay: 15, EarlierDays: []EarlierDay{{Day: 1, Until: d("2027-03-05")}},
		Services: []Service{aligned("before", "2027-03-01"), aligned("after", "2027-03-06")},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, show(l))
	}
	want := []string{
		"Service Stub after 10 Mar 2027..14 Mar 2027 55.36",
		"Service Period after 15 Mar 2027..14 Apr 2027 310.00",
		"Service Stub before 10 Mar 2027..31 Mar 2027 220.00",
		"Service Period before 1 Apr 2027..30 Apr 2027 310.00",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An account's first invoice has all its usage, however long ago.
func TestUsagePeriodsOnAFirstInvoice(t *testing.T) {
	var got []string
	for _, p := range UsagePeriods(d("2026-12-10"), d("2026-08-20"), nil, nil) {
		got = append(got, p.String())
	}
	want := "2026-08-20/2026-09-10 2026-09-10/2026-10-10 2026-10-10/2026-11-10 2026-11-10/2026-12-10"
	if strings.Join(got, " ") != want {
		t.Errorf("periods = %v, want %s", got, want)
	}
}

// Usage on a voided invoice is priced again long after its period closed to
// late usage, without the ones in between.
func TestUsagePeriodsReopened(t *testing.T) {
	invoiced := []time.Time{d("2026-12-01"), d("2027-01-01"), d("2027-02-01"), d("2027-03-01"), d("2027-04-01")}
	show := func(reopened ...Period) string {
		var out []string
		for _, p := range UsagePeriods(d("2027-05-01"), d("2026-10-01"), invoiced, reopened) {
			out = append(out, p.String())
		}
		return strings.Join(out, " ")
	}
	usual := "2027-03-01/2027-04-01 2027-04-01/2027-05-01"
	for _, tt := range []struct {
		name     string
		reopened []Period
		want     string
	}{
		{"none", nil, usual},
		{"January", []Period{{d("2027-01-01"), d("2027-02-01")}}, "2027-01-01/2027-02-01 " + usual},
		{"part of January, on one Offer", []Period{{d("2027-01-10"), d("2027-01-20")}}, "2027-01-01/2027-02-01 " + usual},
		{"one still open", []Period{{d("2027-03-01"), d("2027-04-01")}}, usual},
	} {
		if got := show(tt.reopened...); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}
