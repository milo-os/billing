// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"testing"
	"time"
)

func TestBilledByOpenMeter(t *testing.T) {
	switchDate := d("2027-01-15")
	switchedAt := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	had := Service{Key: "rack", Terms: []Terms{{From: d("2026-06-15"), MadeAt: d("2026-06-01")}}}
	added := Service{Key: "xc", Terms: []Terms{{From: d("2027-01-05"), MadeAt: time.Date(2027, time.January, 5, 9, 0, 0, 0, time.UTC)}}}
	period := func(start, end string) servicePeriod {
		return servicePeriod{Period: Period{Start: d(start), End: d(end)}}
	}
	for _, tc := range []struct {
		name       string
		svc        Service
		p          servicePeriod
		switchedAt time.Time
		want       bool
	}{
		{"the period before the switch date, in advance", had, period("2026-12-15", "2027-01-15"), switchedAt, true},
		{"a one-time fee before the switch date", had, period("2027-01-10", "2027-01-10"), switchedAt, true},
		{"the period from the switch date", had, period("2027-01-15", "2027-02-15"), switchedAt, false},
		{"a one-time fee on the switch date", had, period("2027-01-15", "2027-01-15"), switchedAt, false},
		{"a service added after the account switched", added, period("2027-01-05", "2027-02-05"), switchedAt, false},
		{"not knowing when it switched", added, period("2027-01-05", "2027-02-05"), time.Time{}, true},
	} {
		if got := billedByOpenMeter(tc.svc, tc.p, switchDate, tc.switchedAt); got != tc.want {
			t.Errorf("%s: billed by OpenMeter = %v, want %v", tc.name, got, tc.want)
		}
	}
	if billedByOpenMeter(had, period("2026-12-15", "2027-01-15"), time.Time{}, time.Time{}) {
		t.Error("an account that hasn't switched has nothing billed by OpenMeter")
	}
}

// TestLinesFromTheSwitch: a monthly fee in arrears. Its period ending on
// the switch date was on OpenMeter's last invoice, that day, so billing's
// first invoice bills nothing for it, and its second bills the month from
// the switch date.
func TestLinesFromTheSwitch(t *testing.T) {
	svc := Service{
		Key: "power", IntervalMonths: 1, InArrears: true,
		StartsAt: d("2026-06-15"), BillingStartsAt: d("2026-06-15"),
		Terms: []Terms{{From: d("2026-06-15"), Quantity: 1, UnitAmount: big.NewRat(500, 1)}},
	}
	in := Input{InvoiceDay: 15, Services: []Service{svc}, BilledBefore: d("2027-01-15")}

	in.Date = d("2027-01-15")
	lines, err := Lines(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("first invoice bills %+v, want nothing", lines)
	}

	in.Date = d("2027-02-15")
	lines, err = Lines(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || !lines[0].Period.Start.Equal(d("2027-01-15")) || lines[0].Amount.Cmp(big.NewRat(500, 1)) != 0 {
		t.Fatalf("second invoice bills %+v, want the month from the switch date", lines)
	}
}
