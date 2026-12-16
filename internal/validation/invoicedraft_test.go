// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func draftLine(source billingv1alpha1.InvoiceLineSource, amount string) billingv1alpha1.InvoiceLine {
	l := billingv1alpha1.InvoiceLine{Source: source, Description: "Rack, Dallas", Amount: amount}
	if source != billingv1alpha1.InvoiceLineSourceStaff {
		l.Period = &billingv1alpha1.BilledPeriod{
			Start: metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
			End:   metav1.NewTime(time.Date(2027, time.February, 15, 0, 0, 0, 0, time.UTC)),
		}
	}
	return l
}

func invoiceDraft(phase billingv1alpha1.InvoiceDraftPhase, lines ...billingv1alpha1.InvoiceLine) *billingv1alpha1.InvoiceDraft {
	return &billingv1alpha1.InvoiceDraft{
		ObjectMeta: metav1.ObjectMeta{Generation: 1},
		Spec: billingv1alpha1.InvoiceDraftSpec{
			Date:  metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
			Lines: lines,
		},
		Status: billingv1alpha1.InvoiceDraftStatus{Phase: phase, ObservedGeneration: 1},
	}
}

// separate is a draft staff make, sent at send.
func separate(send billingv1alpha1.InvoiceDraftSend, lines ...billingv1alpha1.InvoiceLine) *billingv1alpha1.InvoiceDraft {
	d := invoiceDraft("", lines...)
	d.Name = "acme-x7k2p"
	d.Spec.BillingAccountRef.Name = "acme"
	d.Spec.Send = send
	return d
}

func draftDueIn(days int32, d *billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	d.Spec.DaysUntilDue = &days
	return d
}

func TestValidateInvoiceDraftCreate(t *testing.T) {
	service := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
	staff := draftLine(billingv1alpha1.InvoiceLineSourceStaff, "250.00")
	billing := InvoiceDraftOptions{CanWriteBillingLines: true}
	manual, now := billingv1alpha1.InvoiceDraftSendManual, billingv1alpha1.InvoiceDraftSendNow
	tests := []struct {
		name    string
		draft   *billingv1alpha1.InvoiceDraft
		opts    InvoiceDraftOptions
		wantErr string
	}{
		{name: "billing's upcoming invoice", draft: invoiceDraft("", service), opts: billing},
		{name: "a separate invoice staff prepare", draft: separate(manual)},
		{name: "a separate invoice sent now", draft: separate(now, staff)},
		{name: "a separate invoice sent with nothing on it", draft: separate(now), wantErr: "nothing on the invoice to send"},
		{
			name:    "a separate invoice with more lines than an invoice takes",
			draft:   separate(manual, slices.Repeat([]billingv1alpha1.InvoiceLine{staff}, MaxInvoiceLines+1)...),
			wantErr: "must have at most 250 items",
		},
		{
			name: "a separate invoice named as an upcoming one",
			draft: func() *billingv1alpha1.InvoiceDraft {
				d := separate(manual, staff)
				d.Name = "acme-2027-03-15"
				return d
			}(),
			wantErr: "use another name",
		},
		{name: "a separate invoice with its own due date", draft: draftDueIn(45, separate(manual, staff))},
		{name: "the upcoming invoice with one", draft: draftDueIn(45, invoiceDraft("", service)), opts: billing, wantErr: "only a separate invoice has its own due date"},
		{name: "staff making the upcoming invoice", draft: invoiceDraft("", staff), wantErr: "only billing makes an account's upcoming invoice"},
		{name: "staff adding a billing line", draft: separate(manual, service), wantErr: "only billing writes"},
		{
			name: "a billing line without its period",
			draft: invoiceDraft("", func() billingv1alpha1.InvoiceLine {
				l := service
				l.Period = nil
				return l
			}()),
			opts:    billing,
			wantErr: "names the period it bills",
		},
		{
			name: "not at midnight",
			draft: func() *billingv1alpha1.InvoiceDraft {
				d := separate(manual, staff)
				d.Spec.Date = metav1.NewTime(d.Spec.Date.Add(time.Hour))
				return d
			}(),
			wantErr: "must be midnight UTC",
		},
		{
			name: "released on create",
			draft: func() *billingv1alpha1.InvoiceDraft {
				d := separate(manual, staff)
				d.Spec.Release = true
				return d
			}(),
			wantErr: "only a held draft can be released",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErr(t, ValidateInvoiceDraftCreate(tt.draft, tt.opts), tt.wantErr)
		})
	}
}

func TestValidateInvoiceDraftUpdate(t *testing.T) {
	service := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
	usage := draftLine(billingv1alpha1.InvoiceLineSourceUsage, "42.10")
	staff := draftLine(billingv1alpha1.InvoiceLineSourceStaff, "250.00")
	billing := InvoiceDraftOptions{CanWriteBillingLines: true}
	draft := billingv1alpha1.InvoiceDraftPhaseDraft
	onDate, manual, now := billingv1alpha1.InvoiceDraftSendOnDate, billingv1alpha1.InvoiceDraftSendManual, billingv1alpha1.InvoiceDraftSendNow
	tests := []struct {
		name     string
		old, new *billingv1alpha1.InvoiceDraft
		opts     InvoiceDraftOptions
		wantErr  string
	}{
		{
			name: "staff add a line",
			old:  invoiceDraft(draft, service),
			new:  invoiceDraft(draft, service, staff),
		},
		{
			name: "staff remove their line",
			old:  invoiceDraft(draft, service, staff),
			new:  invoiceDraft(draft, service),
		},
		{
			name: "billing rebuilds its lines, keeping staff's",
			old:  invoiceDraft(draft, service, staff),
			new:  invoiceDraft(draft, service, usage, staff),
			opts: billing,
		},
		{
			name: "billing moves it off midnight",
			old:  invoiceDraft(draft, service),
			new: func() *billingv1alpha1.InvoiceDraft {
				d := invoiceDraft(draft, service)
				d.Spec.Date = metav1.NewTime(d.Spec.Date.Add(time.Hour))
				return d
			}(),
			opts:    billing,
			wantErr: "must be midnight UTC",
		},
		{
			name: "billing moves a separate invoice",
			old:  separate(manual, staff),
			new: func() *billingv1alpha1.InvoiceDraft {
				d := separate(manual, staff)
				d.Spec.Date = metav1.NewTime(d.Spec.Date.AddDate(0, 0, 1))
				return d
			}(),
			opts:    billing,
			wantErr: "an invoice's date can't be changed",
		},
		{
			name:    "staff remove a billing line",
			old:     invoiceDraft(draft, service, staff),
			new:     invoiceDraft(draft, staff),
			wantErr: "only billing writes",
		},
		{
			name: "staff change a billing line",
			old:  invoiceDraft(draft, service),
			new: invoiceDraft(draft, func() billingv1alpha1.InvoiceLine {
				l := service
				l.Amount = "1.00"
				return l
			}()),
			wantErr: "only billing writes",
		},
		{
			name:    "staff add a credit",
			old:     invoiceDraft(draft, service),
			new:     invoiceDraft(draft, service, draftLine(billingv1alpha1.InvoiceLineSourceCredit, "-50.00")),
			wantErr: "only billing writes",
		},
		{
			name:    "a frozen draft's lines",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseFrozen, service),
			new:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseFrozen, service, staff),
			opts:    billing,
			wantErr: "can't change once it's Frozen",
		},
		{
			name:    "a sent draft's lines",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseSent, service),
			new:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseSent),
			opts:    billing,
			wantErr: "can't change once it's Sent",
		},
		{
			name:    "a skipped draft's lines",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseSkipped),
			new:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseSkipped, staff),
			wantErr: "can't change once it's Skipped",
		},
		{name: "sending a separate invoice", old: separate(manual, staff), new: separate(now, staff)},
		{name: "sending an empty one", old: separate(manual, staff), new: separate(now), wantErr: "nothing on the invoice to send"},
		{name: "taking a send back", old: separate(now, staff), new: separate(manual, staff), wantErr: "can't change from Now to Manual"},
		{name: "changing one being sent", old: separate(now, staff), new: separate(now, staff, staff), wantErr: "being sent"},
		{name: "making one the upcoming invoice", old: separate(manual, staff), new: separate(onDate, staff), wantErr: "can't change from Manual to OnDate"},
		{name: "sending the upcoming invoice early", old: separate("", staff), new: separate(now, staff), wantErr: "can't change from OnDate to Now"},
		{name: "changing when one is due", old: separate(manual, staff), new: draftDueIn(45, separate(now, staff))},
		{name: "changing when one being sent is due", old: separate(now, staff), new: draftDueIn(45, separate(now, staff)), wantErr: "can have its due date changed"},
		{name: "spelling out the default", old: separate("", staff), new: separate(onDate, staff)},
		{
			name: "releasing a held draft",
			old:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new:  released(invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)),
		},
		{
			// Billing put the usage right after staff opened the invoice, and
			// the release doesn't say what it was read at.
			name:    "releasing a held draft without its generation",
			old:     atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service)),
			new:     releasedAt(0, atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service))),
			wantErr: "names the metadata.generation",
		},
		{
			name:    "releasing a held draft billing has changed since staff looked",
			old:     atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service)),
			new:     releasedAt(7, atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service))),
			wantErr: "has changed since",
		},
		{
			name:    "releasing a held draft billing hasn't checked yet",
			old:     atGeneration(8, 7, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)),
			new:     releasedAt(8, atGeneration(8, 7, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service))),
			wantErr: "still checking",
		},
		{
			name: "releasing a held draft as staff saw it",
			old:  atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)),
			new:  releasedAt(8, atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service))),
		},
		{
			name:    "changing what was released",
			old:     releasedAt(8, atGeneration(9, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service))),
			new:     releasedAt(9, atGeneration(9, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service))),
			wantErr: "set once",
		},
		{
			name: "a generation without a release",
			old:  atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)),
			new: func() *billingv1alpha1.InvoiceDraft {
				d := releasedAt(8, atGeneration(8, 8, invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)))
				d.Spec.Release = false
				return d
			}(),
			wantErr: "set once",
		},
		{
			name: "a staff line on a held draft",
			old:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, staff),
		},
		{
			name:    "a billing line on a held draft, from staff",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, staff),
			wantErr: "only billing writes",
		},
		{
			name: "a billing line on a held draft, from billing",
			old:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service),
			opts: InvoiceDraftOptions{CanWriteBillingLines: true},
		},
		{
			name:    "a line on a held draft as it's released",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new:     released(invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, staff)),
			wantErr: "once it's released",
		},
		{
			name:    "a line on a draft that's been released, from billing",
			old:     released(invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)),
			new:     released(invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service, service)),
			opts:    InvoiceDraftOptions{CanWriteBillingLines: true},
			wantErr: "once it's released",
		},
		{
			name:    "releasing a draft with too many lines",
			old:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, slices.Repeat([]billingv1alpha1.InvoiceLine{service}, 251)...),
			new:     released(invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, slices.Repeat([]billingv1alpha1.InvoiceLine{service}, 251)...)),
			wantErr: "take lines off it first",
		},
		{
			name: "releasing a draft that isn't held",
			old:  invoiceDraft(draft, service),
			new: func() *billingv1alpha1.InvoiceDraft {
				d := invoiceDraft(draft, service)
				d.Spec.Release = true
				return d
			}(),
			wantErr: "only a held draft can be released",
		},
		{
			name: "taking a release back",
			old: func() *billingv1alpha1.InvoiceDraft {
				d := invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)
				d.Spec.Release = true
				return d
			}(),
			new:     invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			wantErr: "can't be taken back",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErr(t, ValidateInvoiceDraftUpdate(tt.old, tt.new, tt.opts), tt.wantErr)
		})
	}
}

// released is a draft staff released as they saw it.
func released(d *billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	return releasedAt(1, d)
}

func releasedAt(generation int64, d *billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	d.Spec.Release, d.Spec.ReleaseGeneration = true, generation
	return d
}

func atGeneration(generation, observed int64, d *billingv1alpha1.InvoiceDraft) *billingv1alpha1.InvoiceDraft {
	d.Generation, d.Status.ObservedGeneration = generation, observed
	return d
}
