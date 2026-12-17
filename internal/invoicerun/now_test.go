// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"strings"
	"testing"
)

// now invoices services straight away, before the account's invoice on
// next, and keeps what it billed.
func (a *account) now(next string, keys []string, want ...string) {
	a.t.Helper()
	lines, err := NowLines(Input{Date: d(next), InvoiceDay: a.invoiceDay, Services: a.services, Billed: a.billed}, keys)
	if err != nil {
		a.t.Fatalf("invoicing %v before %s: %v", keys, next, err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, show(l))
		a.billed = append(a.billed, BilledLine{Key: l.Key, Period: l.Period, Amount: l.Amount, Discount: l.Discount})
	}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		a.t.Errorf("invoicing %v before %s:\n%s\nwant:\n%s", keys, next, g, w)
	}
}

// A service invoiced now leaves the next invoice, with the rest of the
// account's services still on it, and is back on the one after.
func TestNowLeavesTheNextInvoice(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{
		monthly("power", "2027-01-01", 1, "50"), monthly("rack", "2027-01-01", 1, "100"),
	}}
	a.expect("2027-01-01", "Service Period power 1 Jan 2027..31 Jan 2027 50.00", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
	a.now("2027-02-01", []string{"rack"}, "Service Period rack 1 Feb 2027..28 Feb 2027 100.00")
	a.expect("2027-02-01", "Service Period power 1 Feb 2027..28 Feb 2027 50.00")
	a.expect("2027-03-01", "Service Period power 1 Mar 2027..31 Mar 2027 50.00", "Service Period rack 1 Mar 2027..31 Mar 2027 100.00")
}

// Done twice, it bills a period further ahead each time, never the same one.
func TestNowTwice(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{monthly("rack", "2027-01-01", 1, "100")}}
	a.expect("2027-01-01", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
	a.now("2027-02-01", []string{"rack"}, "Service Period rack 1 Feb 2027..28 Feb 2027 100.00")
	a.now("2027-02-01", []string{"rack"}, "Service Period rack 1 Mar 2027..31 Mar 2027 100.00")
	a.expect("2027-02-01")
	a.expect("2027-03-01")
	a.expect("2027-04-01", "Service Period rack 1 Apr 2027..30 Apr 2027 100.00")
}

// A service added part way through the month bills everything the next
// invoice would have: 26 December's period and the one that renews before
// the invoice after.
func TestNowBillsWhatTheNextInvoiceWould(t *testing.T) {
	a := &account{t: t, invoiceDay: 15, services: []Service{monthly("rack", "2026-12-26", 1, "100")}}
	a.now("2027-01-15", []string{"rack"},
		"Service Period rack 26 Dec 2026..25 Jan 2027 100.00", "Service Period rack 26 Jan 2027..25 Feb 2027 100.00")
	a.expect("2027-01-15")
	a.expect("2027-02-15", "Service Period rack 26 Feb 2027..25 Mar 2027 100.00")
}

// A large annual order can be invoiced months before it starts.
func TestNowBeforeItStarts(t *testing.T) {
	svc := monthly("order", "2027-06-01", 1, "120000")
	svc.Terms[0].IntervalMonths = 12
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.now("2027-02-01", []string{"order"}, "Service Period order 1 Jun 2027..31 May 2028 120000.00")
	a.expect("2027-06-01")
	a.expect("2028-06-01", "Service Period order 1 Jun 2028..31 May 2029 120000.00")
}

// A service that starts on the 30th bills its part month with the month
// after, even when only the part month would be on the next invoice.
func TestNowBillsAPartPeriodWithTheNext(t *testing.T) {
	svc := monthly("rack", "2027-03-01", 1, "280")
	svc.StartsAt = d("2027-02-15")
	a := &account{t: t, invoiceDay: 20, services: []Service{svc}}
	a.now("2027-01-20", []string{"rack"},
		"Service Stub rack 15 Feb 2027..28 Feb 2027 140.00", "Service Period rack 1 Mar 2027..31 Mar 2027 280.00")
	a.expect("2027-02-20")
	a.expect("2027-03-20", "Service Period rack 1 Apr 2027..30 Apr 2027 280.00")
}

// A fee billed in arrears can be invoiced before its period ends, and isn't
// again when it does.
func TestNowInArrears(t *testing.T) {
	svc := monthly("support", "2027-01-01", 1, "500")
	svc.Terms[0].InArrears = true
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.now("2027-01-01", []string{"support"}, "Service Period support 1 Jan 2027..31 Jan 2027 500.00")
	a.expect("2027-02-01")
	a.expect("2027-03-01", "Service Period support 1 Feb 2027..28 Feb 2027 500.00")
}

// A one-time fee is billed once, and then there's nothing left of it.
func TestNowOneTime(t *testing.T) {
	svc := Service{Key: "install", OneTime: true, StartsAt: d("2027-01-20"), Terms: []Terms{{From: d("2027-01-01"), Quantity: 1, UnitAmount: rat("300")}}}
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.now("2027-01-01", []string{"install"}, "Service Once install 20 Jan 2027..20 Jan 2027 300.00")
	a.now("2027-01-01", []string{"install"})
	a.expect("2027-02-01")
}

// Nothing is billed past the end of a service.
func TestNowAfterTheLastPeriod(t *testing.T) {
	svc := monthly("rack", "2027-01-01", 1, "100")
	svc.EndsAt = dp("2027-02-01")
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.expect("2027-01-01", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
	a.now("2027-02-01", []string{"rack"})
}

// A service that ends after its next period was invoiced now gets it back.
func TestNowThenEnded(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{monthly("rack", "2027-01-01", 1, "100")}}
	a.expect("2027-01-01", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
	a.now("2027-02-01", []string{"rack"}, "Service Period rack 1 Feb 2027..28 Feb 2027 100.00")
	a.services[0].EndsAt = dp("2027-02-01")
	a.expect("2027-02-01", "Credit Ended rack 1 Feb 2027..28 Feb 2027 -100.00")
}

// Discounts come off as on any invoice, and a free period is left for the
// account's own.
func TestNowDiscounts(t *testing.T) {
	svc := monthly("rack", "2027-01-01", 1, "100")
	svc.Terms[0].DiscountPercent = 100
	svc.Terms = append(svc.Terms, Terms{From: d("2027-02-01"), Quantity: 1, UnitAmount: rat("100"), DiscountPercent: 10, IntervalMonths: 1})
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.now("2027-02-01", []string{"rack"}, "Service Period rack 1 Feb 2027..28 Feb 2027 100.00-10.00")
}

// What OpenMeter billed before the switch date isn't billed again.
func TestNowAfterTheSwitch(t *testing.T) {
	lines, err := NowLines(Input{Date: d("2027-02-01"), InvoiceDay: 1, BilledBefore: d("2027-02-01"),
		Services: []Service{monthly("rack", "2026-06-01", 1, "100")}}, []string{"rack"})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || show(lines[0]) != "Service Period rack 1 Feb 2027..28 Feb 2027 100.00" {
		t.Errorf("lines = %v", lines)
	}
}
