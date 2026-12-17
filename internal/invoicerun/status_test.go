// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"strings"
	"testing"
	"time"
)

// statusText is a status as "key since 2027-01-01, billed 2027-01-01/2027-02-01, renews 2027-02-01, ends 2027-06-01".
func statusText(s ServiceStatus) string {
	out := s.Key + " since " + s.StartsAt.Format(time.DateOnly)
	if s.LastBilled != nil {
		out += ", billed " + s.LastBilled.String()
	}
	if !s.NextRenewal.IsZero() {
		out += ", renews " + s.NextRenewal.Format(time.DateOnly)
	}
	if !s.EndsAt.IsZero() {
		out += ", ends " + s.EndsAt.Format(time.DateOnly)
	}
	return out
}

func TestServiceStatuses(t *testing.T) {
	now := time.Date(2027, time.March, 10, 9, 0, 0, 0, time.UTC)
	ending := func(svc Service, at string) Service {
		svc.EndsAt = dp(at)
		return svc
	}
	every := func(svc Service, months int) Service {
		svc.Terms[0].IntervalMonths = months
		return svc
	}
	aligned := monthly("aligned", "2027-02-20", 1, "310")
	aligned.AlignToInvoiceDate = true
	madeAnnual := monthly("made-annual", "2027-01-20", 1, "100")
	madeAnnual.Terms = append(madeAnnual.Terms, Terms{From: d("2027-03-01"), Quantity: 1, UnitAmount: rat("1000"), IntervalMonths: 12})
	setup := monthly("setup", "2027-01-01", 1, "500")
	setup.OneTime = true

	in := Input{
		InvoiceDay: 15,
		Services: []Service{
			monthly("rack", "2027-01-26", 1, "100"),
			monthly("later", "2027-09-05", 1, "100"),
			every(monthly("annual", "2026-06-01", 1, "1200"), 12),
			// Notice on 1 March: it's billed to the end of its period.
			ending(monthly("ending", "2027-01-20", 1, "100"), "2027-03-01"),
			ending(monthly("ended", "2026-01-01", 1, "100"), "2026-06-01"),
			ending(monthly("long-gone", "2025-01-01", 1, "100"), "2025-06-01"),
			aligned, madeAnnual, setup,
			// Ended, and back as a new service.
			ending(monthly("back", "2026-12-01", 1, "100"), "2027-01-01"),
			monthly("back", "2027-03-01", 1, "100"),
		},
		Billed: []BilledLine{
			{Key: "rack", Period: Period{d("2027-01-26"), d("2027-02-26")}, Amount: rat("100")},
			{Key: "rack", Period: Period{d("2027-02-26"), d("2027-03-26")}, Amount: rat("100")},
			// Billed ahead, then given back.
			{Key: "rack", Period: Period{d("2027-03-26"), d("2027-04-26")}, Amount: rat("100")},
			{Key: "rack", Period: Period{d("2027-03-26"), d("2027-04-26")}, Amount: rat("-100")},
		},
	}
	var got []string
	for _, s := range ServiceStatuses(in, now) {
		got = append(got, statusText(s))
	}
	want := []string{
		"aligned since 2027-02-20, renews 2027-03-15",
		"annual since 2026-06-01, renews 2027-06-01",
		"back since 2027-03-01, renews 2027-04-01",
		"ended since 2026-01-01, ends 2026-06-01",
		"ending since 2027-01-20, ends 2027-03-20",
		"later since 2027-09-05, renews 2027-09-05",
		"made-annual since 2027-01-20, renews 2027-03-20",
		"rack since 2027-01-26, billed 2027-02-26/2027-03-26, renews 2027-03-26",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("services:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
