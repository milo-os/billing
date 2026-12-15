// SPDX-License-Identifier: AGPL-3.0-only

package validation

import (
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
		Spec: billingv1alpha1.InvoiceDraftSpec{
			Date:  metav1.NewTime(time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC)),
			Lines: lines,
		},
		Status: billingv1alpha1.InvoiceDraftStatus{Phase: phase},
	}
}

func TestValidateInvoiceDraftCreate(t *testing.T) {
	service := draftLine(billingv1alpha1.InvoiceLineSourceService, "1000.00")
	staff := draftLine(billingv1alpha1.InvoiceLineSourceStaff, "250.00")
	billing := InvoiceDraftOptions{CanWriteBillingLines: true}
	tests := []struct {
		name    string
		draft   *billingv1alpha1.InvoiceDraft
		opts    InvoiceDraftOptions
		wantErr string
	}{
		{name: "billing's upcoming invoice", draft: invoiceDraft("", service), opts: billing},
		{name: "staff's separate invoice", draft: invoiceDraft("", staff)},
		{name: "staff adding a billing line", draft: invoiceDraft("", service), wantErr: "only billing writes"},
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
				d := invoiceDraft("", staff)
				d.Spec.Date = metav1.NewTime(d.Spec.Date.Add(time.Hour))
				return d
			}(),
			wantErr: "must be midnight UTC",
		},
		{
			name: "released on create",
			draft: func() *billingv1alpha1.InvoiceDraft {
				d := invoiceDraft("", staff)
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
		{
			name: "releasing a held draft",
			old:  invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service),
			new: func() *billingv1alpha1.InvoiceDraft {
				d := invoiceDraft(billingv1alpha1.InvoiceDraftPhaseHeld, service)
				d.Spec.Release = true
				return d
			}(),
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
