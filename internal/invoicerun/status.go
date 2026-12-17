// SPDX-License-Identifier: AGPL-3.0-only

package invoicerun

import (
	"cmp"
	"slices"
	"time"
)

// endedFor is how long a service that has ended is still reported.
const endedFor = 365 * 24 * time.Hour

// ServiceStatus is where billing has got to with a recurring service.
type ServiceStatus struct {
	Key      string
	StartsAt time.Time
	// EndsAt is when the last period it's billed for ends. Zero while it has
	// no end.
	EndsAt time.Time
	// LastBilled is the last period billed for it, if any.
	LastBilled *Period
	// NextRenewal is when its next period starts after now. Zero when it
	// has no more.
	NextRenewal time.Time
}

// ServiceStatuses is where billing has got to with each recurring service
// at now, by key, from everything in.Billed. A key that has named more than
// one service, because its line ended and came back, is the latest.
func ServiceStatuses(in Input, now time.Time) []ServiceStatus {
	latest := map[string]Service{}
	for _, svc := range in.Services {
		if svc.OneTime || svc.check() != nil {
			continue
		}
		latest[svc.Key] = svc
	}
	billed := newLedger(in.Billed)

	var out []ServiceStatus
	for key, svc := range latest {
		s := ServiceStatus{Key: key, StartsAt: svc.StartsAt.UTC()}
		day := in.alignDay(svc)
		if svc.EndsAt != nil {
			s.EndsAt = svc.EndsAt.UTC()
			if ps := periods(svc, day, *svc.EndsAt); len(ps) > 0 {
				s.EndsAt = ps[len(ps)-1].End
			}
			if s.EndsAt.Before(now.Add(-endedFor)) {
				continue
			}
		}
		for _, p := range periods(svc, day, nextStartWithin(svc, now)) {
			if p.Start.After(now) {
				s.NextRenewal = p.Start
				break
			}
		}
		for _, p := range billed.periodsBilled(false, key) {
			if m, _ := billed.billed(false, key, p); m.isZero() || (s.LastBilled != nil && !p.Start.After(s.LastBilled.Start)) {
				continue
			}
			s.LastBilled = &p
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b ServiceStatus) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// nextStartWithin is a date that a period of the service starts before and
// after now, if it has any more: one still to start, or one at its longest
// interval.
func nextStartWithin(svc Service, now time.Time) time.Time {
	until, months := now, 0
	for _, t := range []time.Time{svc.StartsAt, svc.BillingStartsAt} {
		if t.After(until) {
			until = t
		}
	}
	for _, t := range svc.Terms {
		months = max(months, t.IntervalMonths)
	}
	return until.AddDate(0, months+1, 0)
}
