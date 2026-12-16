// SPDX-License-Identifier: AGPL-3.0-only

package controller

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/billing/internal/validation"
)

func TestInvoiceLineActivity(t *testing.T) {
	cl := switched(t)
	draft := separateInvoice(billingv1alpha1.InvoiceDraftSendManual)
	draft.Annotations = map[string]string{
		"kept": "yes",
		validation.StaffLineChangesAnnotation: `[
			{"reason":"InvoiceLineAdded","by":"sam@example.com","description":"Remote hands","amount":"150.00"},
			{"reason":"InvoiceLineRemoved","by":"alex@example.com","description":"Cable","amount":"12.00"}]`,
	}
	if err := cl.Create(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	recorder := record.NewFakeRecorder(10)
	r := &InvoiceLineActivityReconciler{client: cl, recorder: recorder}
	for range 2 {
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: runNS, Name: draft.Name}}); err != nil {
			t.Fatal(err)
		}
	}
	close(recorder.Events)
	var events []string
	for e := range recorder.Events {
		events = append(events, e)
	}
	if len(events) != 2 {
		t.Fatalf("recorded %d events, want each change once: %v", len(events), events)
	}
	for i, want := range [][]string{
		{"InvoiceLineAdded", "Remote hands", "sam@example.com", "150.00"},
		{"InvoiceLineRemoved", "Cable", "alex@example.com", "12.00"},
	} {
		for _, w := range want {
			if !strings.Contains(events[i], w) {
				t.Errorf("event %d = %q, want %q in it", i, events[i], w)
			}
		}
		// Scoped to the organization, customers would see it.
		if strings.Contains(events[i], "scope") {
			t.Errorf("event %d = %q is scoped to the organization", i, events[i])
		}
	}
	if got := getDraft(t, cl, draft.Name).Annotations; got[validation.StaffLineChangesAnnotation] != "" || got["kept"] != "yes" {
		t.Errorf("annotations = %v", got)
	}
}
