// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"math/big"
	"strings"
	"testing"
	"time"
)

func d(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func dp(s string) *time.Time {
	t := d(s)
	return &t
}

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

// monthly is a recurring service billed monthly in advance from start, at
// quantity × amount.
func monthly(key, start string, quantity int64, amount string) Service {
	return Service{
		Key:             key,
		StartsAt:        d(start),
		BillingStartsAt: d(start),
		Terms:           []Terms{{From: d(start), Quantity: quantity, UnitAmount: rat(amount), IntervalMonths: 1}},
	}
}

// show renders a line as "Source Kind key first..last amount[-discount]",
// with the period's inclusive dates as an invoice shows them.
func show(l Line) string {
	last := l.Period.End.AddDate(0, 0, -1)
	s := string(l.Source) + " " + string(l.Kind) + " " + l.Key + " " +
		l.Period.Start.Format("2 Jan 2006") + ".." + last.Format("2 Jan 2006") + " " + l.Amount.FloatString(2)
	if l.Discount.Sign() != 0 {
		s += "-" + l.Discount.FloatString(2)
	}
	return s
}

// account runs invoices in order, keeping what each billed.
type account struct {
	t          *testing.T
	invoiceDay int
	services   []Service
	billed     []BilledLine
}

// runQuiet runs date, keeps what it billed, and returns its lines.
func (a *account) runQuiet(date string) []string {
	a.t.Helper()
	lines, err := Lines(Input{Date: d(date), InvoiceDay: a.invoiceDay, Services: a.services, Billed: a.billed})
	if err != nil {
		a.t.Fatalf("run %s: %v", date, err)
	}
	var out []string
	for _, l := range lines {
		out = append(out, show(l))
		a.billed = append(a.billed, BilledLine{Key: l.Key, Period: l.Period, Amount: l.Amount, Discount: l.Discount})
	}
	return out
}

// expect runs date and checks its lines.
func (a *account) expect(date string, want ...string) {
	a.t.Helper()
	a.expectWithUsage(date, nil, want...)
}

func (a *account) expectWithUsage(date string, usage []PricedUsage, want ...string) {
	a.t.Helper()
	lines, err := Lines(Input{Date: d(date), InvoiceDay: a.invoiceDay, Services: a.services, Usage: usage, Billed: a.billed})
	if err != nil {
		a.t.Fatalf("run %s: %v", date, err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, show(l))
		a.billed = append(a.billed, BilledLine{
			Usage: l.Source == SourceUsage, Key: l.Key, Period: l.Period,
			Amount: l.Amount, Discount: l.Discount,
		})
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		a.t.Errorf("invoice %s:\n%s\nwant:\n%s", date, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The design doc's example: an account invoiced on the 15th. Service 1
// starts on 15 December, service 2 on 26 December, both monthly in
// advance. On 15 January service 2 bills two periods, because the second
// starts before the next invoice date.
func TestServicesInAdvance(t *testing.T) {
	a := &account{t: t, invoiceDay: 15, services: []Service{monthly("service-1", "2026-12-15", 1, "100")}}
	a.expect("2026-12-15",
		"Service Period service-1 15 Dec 2026..14 Jan 2027 100.00")
	// Service 2 is added when it's delivered, after the 15 December invoice.
	a.services = append(a.services, monthly("service-2", "2026-12-26", 1, "50"))
	a.expect("2027-01-15",
		"Service Period service-1 15 Jan 2027..14 Feb 2027 100.00",
		"Service Period service-2 26 Dec 2026..25 Jan 2027 50.00",
		"Service Period service-2 26 Jan 2027..25 Feb 2027 50.00")
	a.expect("2027-02-15",
		"Service Period service-1 15 Feb 2027..14 Mar 2027 100.00",
		"Service Period service-2 26 Feb 2027..25 Mar 2027 50.00")
	// Run again: nothing new.
	a.expect("2027-02-15")
}

// A service activated on the 30th starts billing on the 1st: its first
// invoice bills the two stub days at the daily rate, the month's amount
// over the days of the month before, plus its first whole month.
func TestStartOnThe30th(t *testing.T) {
	svc := monthly("rack", "2027-01-30", 1, "310")
	svc.BillingStartsAt = d("2027-02-01")
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.expect("2027-02-01",
		"Service Stub rack 30 Jan 2027..31 Jan 2027 20.00",
		"Service Period rack 1 Feb 2027..28 Feb 2027 310.00")
	a.expect("2027-03-01",
		"Service Period rack 1 Mar 2027..31 Mar 2027 310.00")
}

// Lined up with the account: a stub to the invoice date, at the daily
// rate of the period before it, then it renews with the account.
func TestAlignedToTheInvoiceDate(t *testing.T) {
	svc := monthly("cross-connect", "2026-12-10", 1, "300")
	svc.AlignToInvoiceDate = true
	a := &account{t: t, invoiceDay: 15, services: []Service{svc}}
	// 15 November to 15 December has 30 days: 5 of them at $10.
	a.expect("2026-12-15",
		"Service Stub cross-connect 10 Dec 2026..14 Dec 2026 50.00",
		"Service Period cross-connect 15 Dec 2026..14 Jan 2027 300.00")
}

// A quarterly fee on a monthly account appears on every third invoice, and
// an annual one once a year.
func TestQuarterlyAndAnnual(t *testing.T) {
	power := monthly("power", "2027-01-01", 1, "900")
	power.Terms[0].IntervalMonths = 3
	support := monthly("support", "2027-02-01", 1, "1200")
	support.Terms[0].IntervalMonths = 12
	a := &account{t: t, invoiceDay: 1, services: []Service{power, support}}
	a.expect("2027-01-01", "Service Period power 1 Jan 2027..31 Mar 2027 900.00")
	a.expect("2027-02-01", "Service Period support 1 Feb 2027..31 Jan 2028 1200.00")
	a.expect("2027-03-01")
	a.expect("2027-04-01", "Service Period power 1 Apr 2027..30 Jun 2027 900.00")
}

// In arrears, a period bills once it has ended.
func TestInArrears(t *testing.T) {
	svc := monthly("support", "2027-01-01", 1, "500")
	svc.Terms[0].InArrears = true
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.expect("2027-01-01")
	a.expect("2027-02-01", "Service Period support 1 Jan 2027..31 Jan 2027 500.00")
}

// A backdated service bills every period never billed, however far back.
func TestBackdated(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{monthly("rack", "2026-10-01", 1, "100")}}
	a.expect("2027-01-01",
		"Service Period rack 1 Oct 2026..31 Oct 2026 100.00",
		"Service Period rack 1 Nov 2026..30 Nov 2026 100.00",
		"Service Period rack 1 Dec 2026..31 Dec 2026 100.00",
		"Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
}

// Invoicing one service now: a period billed on a separate invoice is
// skipped by the next account invoice.
func TestInvoicedNow(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{monthly("rack", "2027-01-01", 1, "100")}}
	a.billed = append(a.billed, BilledLine{Key: "rack", Period: Period{d("2027-01-01"), d("2027-02-01")}, Amount: rat("100")})
	a.expect("2027-01-01")
	a.expect("2027-02-01", "Service Period rack 1 Feb 2027..28 Feb 2027 100.00")
}

// A third rack taken on the 10th is a new service with its own start date:
// billed in full from the 10th and renewing on the 10th, with nothing
// prorated and the first two racks untouched.
func TestThirdRackIsANewService(t *testing.T) {
	a := &account{t: t, invoiceDay: 1, services: []Service{monthly("racks", "2027-01-01", 2, "310")}}
	a.expect("2027-01-01", "Service Period racks 1 Jan 2027..31 Jan 2027 620.00")
	a.services = append(a.services, monthly("rack-3", "2027-01-10", 1, "310"))
	a.expect("2027-02-01",
		"Service Period rack-3 10 Jan 2027..9 Feb 2027 310.00",
		"Service Period rack-3 10 Feb 2027..9 Mar 2027 310.00",
		"Service Period racks 1 Feb 2027..28 Feb 2027 620.00")
	a.expect("2027-02-01")
}

// A change of quantity or amount takes effect from the next renewal, never
// part way through a period, in advance or in arrears.
func TestChangeFromTheNextRenewal(t *testing.T) {
	for _, tt := range []struct {
		name      string
		inArrears bool
		quantity  int64
		want      []string
	}{
		{"an increase, in advance", false, 3, []string{
			"Service Period rack 1 Feb 2027..28 Feb 2027 930.00"}},
		{"a decrease, in advance", false, 1, []string{
			"Service Period rack 1 Feb 2027..28 Feb 2027 310.00"}},
		{"an increase, in arrears", true, 3, []string{
			"Service Period rack 1 Jan 2027..31 Jan 2027 620.00"}},
		{"a decrease, in arrears", true, 1, []string{
			"Service Period rack 1 Jan 2027..31 Jan 2027 620.00"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := monthly("rack", "2027-01-01", 2, "310")
			svc.Terms[0].InArrears = tt.inArrears
			svc.Terms = append(svc.Terms, Terms{From: d("2027-01-10"), Quantity: tt.quantity, UnitAmount: rat("310"),
				IntervalMonths: 1, InArrears: tt.inArrears})
			a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
			if !tt.inArrears {
				a.billed = []BilledLine{{Key: "rack", Period: Period{d("2027-01-01"), d("2027-02-01")}, Amount: rat("620")}}
			}
			a.expect("2027-02-01", tt.want...)
			a.expect("2027-02-01")
		})
	}
}

// A change for a renewal that's already invoiced, because it renews before
// the next invoice date, applies to that whole period when it's made before
// the period starts: the next invoice bills or credits the difference. Made
// after the period has started, it waits for the renewal after.
func TestChangeOnARenewalAlreadyInvoiced(t *testing.T) {
	at := func(s string) time.Time {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			panic(err)
		}
		return t
	}
	for _, tt := range []struct {
		name     string
		quantity int64
		from     time.Time
		madeAt   time.Time
		want     []string
	}{
		{"a decrease made before the renewal", 1, d("2027-01-26"), d("2027-01-20"), []string{
			"Service Period rack 26 Feb 2027..25 Mar 2027 310.00",
			"Credit Change rack 26 Jan 2027..25 Feb 2027 -310.00"}},
		{"an increase made before the renewal", 3, d("2027-01-26"), d("2027-01-20"), []string{
			"Service Change rack 26 Jan 2027..25 Feb 2027 310.00",
			"Service Period rack 26 Feb 2027..25 Mar 2027 930.00"}},
		{"dated the renewal day, after midnight", 1, at("2027-01-26T14:00:00Z"), at("2027-01-26T14:00:00Z"), []string{
			"Service Period rack 26 Feb 2027..25 Mar 2027 310.00",
			"Credit Change rack 26 Jan 2027..25 Feb 2027 -310.00"}},
		{"a decrease made after the renewal, backdated to it", 1, d("2027-01-26"), d("2027-01-30"), []string{
			"Service Period rack 26 Feb 2027..25 Mar 2027 310.00"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &account{t: t, invoiceDay: 15, services: []Service{monthly("rack", "2026-12-26", 2, "310")}}
			a.expect("2027-01-15",
				"Service Period rack 26 Dec 2026..25 Jan 2027 620.00",
				"Service Period rack 26 Jan 2027..25 Feb 2027 620.00")
			a.services[0].Terms = append(a.services[0].Terms,
				Terms{From: tt.from, MadeAt: tt.madeAt, Quantity: tt.quantity, UnitAmount: rat("310"), IntervalMonths: 1})
			a.expect("2027-02-15", tt.want...)
			a.expect("2027-02-15")
		})
	}
}

// A period billed in advance that the service ended before is credited in
// full on the next invoice.
func TestEndedBeforeAnInvoicedPeriod(t *testing.T) {
	a := &account{t: t, invoiceDay: 15, services: []Service{monthly("rack", "2026-12-26", 1, "100")}}
	a.expect("2027-01-15",
		"Service Period rack 26 Dec 2026..25 Jan 2027 100.00",
		"Service Period rack 26 Jan 2027..25 Feb 2027 100.00")
	// Notice given on 20 January: it ends at the end of its paid period,
	// 26 January, before the second period starts.
	a.services[0].EndsAt = dp("2027-01-26")
	a.expect("2027-02-15",
		"Credit Ended rack 26 Jan 2027..25 Feb 2027 -100.00")
	a.expect("2027-02-15")
}

// A notice mid-period gives nothing back for the period it falls in.
func TestEndedMidPeriod(t *testing.T) {
	svc := monthly("rack", "2027-01-01", 1, "100")
	svc.EndsAt = dp("2027-01-20")
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.expect("2027-01-01", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00")
	a.expect("2027-02-01")
}

func TestOneTimeFee(t *testing.T) {
	setup := Service{Key: "setup", OneTime: true, StartsAt: d("2027-01-20"),
		Terms: []Terms{{From: d("2027-01-20"), Quantity: 1, UnitAmount: rat("250")}}}
	a := &account{t: t, invoiceDay: 1, services: []Service{setup}}
	// It goes on the first invoice after its date.
	a.expect("2027-01-01")
	a.expect("2027-02-01", "Service Once setup 20 Jan 2027..20 Jan 2027 250.00")
	a.expect("2027-03-01")
}

func TestDiscount(t *testing.T) {
	svc := monthly("rack", "2027-01-01", 1, "100")
	svc.Terms[0].DiscountPercent = 15
	a := &account{t: t, invoiceDay: 1, services: []Service{svc}}
	a.expect("2027-01-01", "Service Period rack 1 Jan 2027..31 Jan 2027 100.00-15.00")
}

func usage(key, from, to, amount string) PricedUsage {
	return PricedUsage{Key: key, Period: Period{d(from), d(to)}, Quantity: "1", AmountBeforeDiscounts: rat(amount), Discount: new(big.Rat)}
}

// The design doc's late usage example: usage that arrives after December
// was invoiced goes on the next invoice, as a line for December, once.
func TestLateUsage(t *testing.T) {
	a := &account{t: t, invoiceDay: 1}
	a.expectWithUsage("2027-01-01", []PricedUsage{usage("cpu", "2026-12-01", "2027-01-01", "100")},
		"Usage Usage cpu 1 Dec 2026..31 Dec 2026 100.00")
	a.expectWithUsage("2027-02-01", []PricedUsage{
		usage("cpu", "2026-12-01", "2027-01-01", "112"),
		usage("cpu", "2027-01-01", "2027-02-01", "90"),
	},
		"Usage LateUsage cpu 1 Dec 2026..31 Dec 2026 12.00",
		"Usage Usage cpu 1 Jan 2027..31 Jan 2027 90.00")
	// Run again: nothing new.
	a.expectWithUsage("2027-02-01", []PricedUsage{
		usage("cpu", "2026-12-01", "2027-01-01", "112"),
		usage("cpu", "2027-01-01", "2027-02-01", "90"),
	})
	// Lower usage for an earlier period isn't credited: that's a manual
	// credit.
	a.expectWithUsage("2027-03-01", []PricedUsage{
		usage("cpu", "2027-01-01", "2027-02-01", "85"),
		usage("cpu", "2027-02-01", "2027-03-01", "70"),
	},
		"Usage Usage cpu 1 Feb 2027..28 Feb 2027 70.00")
}

func TestUsagePeriods(t *testing.T) {
	tests := []struct {
		name, date, startsAt string
		want                 []string
	}{
		{"the first invoice", "2026-12-15", "2026-12-15", nil},
		{"usage from mid-period", "2027-01-15", "2026-12-20", []string{"2026-12-20/2027-01-15"}},
		{"a month still open to late usage", "2027-02-01", "2026-01-01",
			[]string{"2026-12-01/2027-01-01", "2027-01-01/2027-02-01"}},
		// January ended on 1 February, and late events for it can arrive
		// until 3 March, after the 1 March run, so 1 April prices it again.
		{"January's last late events", "2027-04-01", "2026-01-01",
			[]string{"2027-01-01/2027-02-01", "2027-02-01/2027-03-01", "2027-03-01/2027-04-01"}},
		{"December closed by 1 March", "2027-03-01", "2026-01-01",
			[]string{"2027-01-01/2027-02-01", "2027-02-01/2027-03-01"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			// Invoiced monthly until then.
			invoiced := []time.Time{d(tt.date).AddDate(0, -1, 0), d(tt.date).AddDate(0, -2, 0), d(tt.date).AddDate(0, -3, 0)}
			for _, p := range UsagePeriods(d(tt.date), d(tt.startsAt), invoiced, nil) {
				got = append(got, p.String())
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Errorf("UsagePeriods(%s) = %v, want %v", tt.date, got, tt.want)
			}
		})
	}
}

func TestNotAnInvoiceDate(t *testing.T) {
	if _, err := Lines(Input{Date: d("2027-01-02").Add(time.Hour), InvoiceDay: 1}); err == nil {
		t.Error("a run at 01:00: no error")
	}
}

func TestRoundCents(t *testing.T) {
	for in, want := range map[string]string{"1.005": "1.01", "1.004": "1.00", "-1.005": "-1.01", "20": "20.00"} {
		if got := roundCents(rat(in)).FloatString(2); got != want {
			t.Errorf("roundCents(%s) = %s, want %s", in, got, want)
		}
	}
}

// Three monthly cycles of one account, worked out by hand: a rack and a
// quarterly power fee from the start, a second rack added mid-cycle, usage
// in arrears each month, and the first rack cancelled after its next period
// was invoiced. Each invoice bills only what the ones before it didn't, and
// running one again bills nothing.
func TestThreeCycles(t *testing.T) {
	power := monthly("power", "2026-12-15", 1, "900")
	power.Terms[0].IntervalMonths = 3
	a := &account{t: t, invoiceDay: 15, services: []Service{monthly("rack-1", "2026-12-15", 1, "100"), power}}
	a.expect("2026-12-15",
		"Service Period power 15 Dec 2026..14 Mar 2027 900.00",
		"Service Period rack-1 15 Dec 2026..14 Jan 2027 100.00")

	// A second rack is delivered on 26 December.
	a.services = append(a.services, monthly("rack-2", "2026-12-26", 1, "50"))
	a.expectWithUsage("2027-01-15", []PricedUsage{usage("cpu", "2026-12-15", "2027-01-15", "40")},
		"Service Period rack-1 15 Jan 2027..14 Feb 2027 100.00",
		"Service Period rack-2 26 Dec 2026..25 Jan 2027 50.00",
		"Service Period rack-2 26 Jan 2027..25 Feb 2027 50.00",
		"Usage Usage cpu 15 Dec 2026..14 Jan 2027 40.00")

	a.expectWithUsage("2027-02-15", []PricedUsage{usage("cpu", "2027-01-15", "2027-02-15", "55")},
		"Service Period rack-1 15 Feb 2027..14 Mar 2027 100.00",
		"Service Period rack-2 26 Feb 2027..25 Mar 2027 50.00",
		"Usage Usage cpu 15 Jan 2027..14 Feb 2027 55.00")

	// Notice on the first rack, given after the 15 February invoice billed
	// its next period: it ends on 15 February, so that period is credited.
	a.services[0].EndsAt = dp("2027-02-15")
	thirdUsage := []PricedUsage{usage("cpu", "2027-02-15", "2027-03-15", "60")}
	a.expectWithUsage("2027-03-15", thirdUsage,
		"Service Period power 15 Mar 2027..14 Jun 2027 900.00",
		"Service Period rack-2 26 Mar 2027..25 Apr 2027 50.00",
		"Usage Usage cpu 15 Feb 2027..14 Mar 2027 60.00",
		"Credit Ended rack-1 15 Feb 2027..14 Mar 2027 -100.00")
	// Run again: nothing new.
	a.expectWithUsage("2027-03-15", thirdUsage)
}
