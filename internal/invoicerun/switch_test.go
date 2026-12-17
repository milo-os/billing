// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"testing"
	"time"
)

func TestBilledByOpenMeter(t *testing.T) {
	switchDate := d("2027-01-15")
	had := Service{Key: "rack", Terms: []Terms{{From: d("2026-06-15"), MadeAt: d("2026-06-01")}}}
	// On a contract set on 20 January, backdated to 1 January.
	backdated := Service{Key: "colo", Terms: []Terms{{From: d("2027-01-01"), MadeAt: d("2027-01-20")}}}
	period := func(start, end string) servicePeriod {
		return servicePeriod{Period: Period{Start: d(start), End: d(end)}}
	}
	for _, tc := range []struct {
		name string
		svc  Service
		p    servicePeriod
		want bool
	}{
		{"the period before the switch date", had, period("2026-12-15", "2027-01-15"), true},
		{"a one-time fee before the switch date", had, period("2027-01-10", "2027-01-11"), true},
		{"the period from the switch date", had, period("2027-01-15", "2027-02-15"), false},
		{"a one-time fee on the switch date", had, period("2027-01-15", "2027-01-16"), false},
		{"a service made after the switch date, backdated before it", backdated, period("2027-01-01", "2027-01-15"), false},
	} {
		if got := billedByOpenMeter(tc.svc, tc.p, switchDate); got != tc.want {
			t.Errorf("%s: billed by OpenMeter = %v, want %v", tc.name, got, tc.want)
		}
	}
	if billedByOpenMeter(had, period("2026-12-15", "2027-01-15"), time.Time{}) {
		t.Error("an account that hasn't switched has nothing billed by OpenMeter")
	}
}

// TestLinesBackdatedAfterTheSwitch: a contract set on 20 January, after a
// 15 January switch date, backdated to 1 January. OpenMeter's subscription
// had ended, so billing bills it from its start: the stub from 1 January
// on the next invoice.
func TestLinesBackdatedAfterTheSwitch(t *testing.T) {
	for _, arrears := range []bool{false, true} {
		svc := Service{
			Key: "colo", AlignToInvoiceDate: true,
			StartsAt: d("2027-01-01"), BillingStartsAt: d("2027-01-01"),
			Terms: []Terms{{From: d("2027-01-01"), MadeAt: time.Date(2027, time.January, 20, 9, 0, 0, 0, time.UTC),
				Quantity: 1, UnitAmount: big.NewRat(620, 1), IntervalMonths: 1, InArrears: arrears}},
		}
		in := Input{InvoiceDay: 15, Services: []Service{svc}, BilledBefore: d("2027-01-15"), Date: d("2027-02-15")}
		lines, err := Lines(in)
		if err != nil {
			t.Fatal(err)
		}
		var stub bool
		for _, l := range lines {
			if l.Period.Start.Equal(d("2027-01-01")) {
				stub = true
			}
		}
		if !stub {
			t.Errorf("in arrears %v: the 15 February invoice bills %+v, want the days from 1 January", arrears, lines)
		}
	}
}

func TestNoPeriodAcross(t *testing.T) {
	monthly := Service{Key: "rack", StartsAt: d("2026-06-15"), BillingStartsAt: d("2026-06-15"), Terms: []Terms{{IntervalMonths: 1}}}
	// A quarterly fee on the invoice day, Nov to Feb to May.
	quarterly := Service{Key: "power", StartsAt: d("2026-11-15"), BillingStartsAt: d("2026-11-15"), Terms: []Terms{{IntervalMonths: 3, InArrears: true}}}
	// A monthly fee renewing on its own anniversary, the 5th.
	anniversary := Service{Key: "xc", StartsAt: d("2026-10-05"), BillingStartsAt: d("2026-10-05"), Terms: []Terms{{IntervalMonths: 1}}}
	// A monthly fee starting after the date.
	later := Service{Key: "ip", StartsAt: d("2027-03-01"), BillingStartsAt: d("2027-03-01"), Terms: []Terms{{IntervalMonths: 1}}}
	oneTime := Service{Key: "setup", OneTime: true, StartsAt: d("2026-12-20"), Terms: []Terms{{}}}
	for _, tc := range []struct {
		svc  Service
		date string
		want bool
	}{
		{monthly, "2027-01-15", true},
		{quarterly, "2027-01-15", false},
		{quarterly, "2027-02-15", true},
		{anniversary, "2027-01-15", false},
		{later, "2027-01-15", true},
		{oneTime, "2027-01-15", true},
	} {
		if got := NoPeriodAcross(tc.svc, 15, d(tc.date)); got != tc.want {
			t.Errorf("%s on %s: no period across = %v, want %v", tc.svc.Key, tc.date, got, tc.want)
		}
	}
}

// TestLinesFromTheSwitch: monthly and quarterly fees in arrears, for an
// account switched on 15 February, a date no period runs across. Each
// period is billed once: before the switch date by OpenMeter, from it by
// billing.
func TestLinesFromTheSwitch(t *testing.T) {
	terms := func(amount int64, months int) []Terms {
		return []Terms{{From: d("2026-11-15"), Quantity: 1, UnitAmount: big.NewRat(amount, 1), IntervalMonths: months, InArrears: true}}
	}
	monthly := Service{Key: "remote-hands",
		StartsAt: d("2026-11-15"), BillingStartsAt: d("2026-11-15"), Terms: terms(500, 1)}
	quarterly := Service{Key: "power",
		StartsAt: d("2026-11-15"), BillingStartsAt: d("2026-11-15"), Terms: terms(900, 3)}
	in := Input{InvoiceDay: 15, Services: []Service{monthly, quarterly}, BilledBefore: d("2027-02-15")}

	in.Date = d("2027-02-15")
	lines, err := Lines(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("first invoice bills %+v, want nothing: both periods ending on the switch date were OpenMeter's", lines)
	}

	in.Date = d("2027-03-15")
	if lines, err = Lines(in); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0].Key != "remote-hands" || !lines[0].Period.Start.Equal(d("2027-02-15")) {
		t.Fatalf("second invoice bills %+v, want remote hands from the switch date", lines)
	}

	in.Date = d("2027-05-15")
	if lines, err = Lines(in); err != nil {
		t.Fatal(err)
	}
	var power []Line
	for _, l := range lines {
		if l.Key == "power" {
			power = append(power, l)
		}
	}
	if len(power) != 1 || !power[0].Period.Start.Equal(d("2027-02-15")) || power[0].Amount.Cmp(big.NewRat(900, 1)) != 0 {
		t.Fatalf("May invoice bills power %+v, want the quarter from the switch date", power)
	}
}
