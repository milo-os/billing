// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

func priceListItem(name, metric string) billingv1alpha1.PriceListItem {
	return billingv1alpha1.PriceListItem{
		Name: name, Kind: billingv1alpha1.PriceListItemKindPriced, Title: name,
		Price: &billingv1alpha1.PriceListPriceRef{
			PriceListPriceSelector: billingv1alpha1.PriceListPriceSelector{Metric: metric},
		},
	}
}

func testPriceList(items ...billingv1alpha1.PriceListItem) *billingv1alpha1.PriceList {
	return &billingv1alpha1.PriceList{
		ObjectMeta: metav1.ObjectMeta{Name: billingv1alpha1.PublicPriceListName},
		Spec: billingv1alpha1.PriceListSpec{
			Sections: []billingv1alpha1.PriceListSection{{Name: "vpc", Title: "VPC", Items: items}},
		},
	}
}

func TestPriceListWebhook(t *testing.T) {
	duplicate := testPriceList(priceListItem("egress", "a/egress"), priceListItem("egress", "a/other"))
	hidden := testPriceList(priceListItem("egress", "a/egress"))
	hidden.Spec.HiddenPrices = []billingv1alpha1.PriceListPriceSelector{{Metric: "a/egress"}}

	tests := []struct {
		name    string
		obj     *billingv1alpha1.PriceList
		wantErr bool
	}{
		{"valid list", testPriceList(priceListItem("egress", "a/egress"), priceListItem("vcpu", "a/vcpu")), false},
		{"empty list", testPriceList(), false},
		{"item name repeated", duplicate, true},
		{"item shows a hidden price", hidden, true},
	}
	w := &priceListWebhook{}
	ctx := context.Background()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checks := map[string]func() (any, error){
				"create": func() (any, error) { return w.ValidateCreate(ctx, tt.obj) },
				"update": func() (any, error) { return w.ValidateUpdate(ctx, testPriceList(), tt.obj) },
			}
			for op, call := range checks {
				_, err := call()
				if tt.wantErr != (err != nil) {
					t.Errorf("%s: err = %v, wantErr %v", op, err, tt.wantErr)
				}
				if err != nil && !apierrors.IsInvalid(err) {
					t.Errorf("%s: err = %v, want an Invalid status error", op, err)
				}
			}
		})
	}
}

func TestPriceListWebhookUpdateChecksNewObjectOnly(t *testing.T) {
	// An already-invalid old object must not block an update that fixes it.
	bad := testPriceList(priceListItem("egress", "a/egress"), priceListItem("egress", "a/other"))
	good := testPriceList(priceListItem("egress", "a/egress"))
	if _, err := (&priceListWebhook{}).ValidateUpdate(context.Background(), bad, good); err != nil {
		t.Errorf("update fixing a list was refused: %v", err)
	}
}

func TestPriceListWebhookDeleteAlwaysAllowed(t *testing.T) {
	bad := testPriceList(priceListItem("egress", "a/egress"), priceListItem("egress", "a/other"))
	warnings, err := (&priceListWebhook{}).ValidateDelete(context.Background(), bad)
	if err != nil || len(warnings) != 0 {
		t.Errorf("delete = %v, %v; want allowed with no warnings", warnings, err)
	}
}

func TestPriceListWebhookErrorNamesTheList(t *testing.T) {
	_, err := (&priceListWebhook{}).ValidateCreate(context.Background(),
		testPriceList(priceListItem("egress", "a/egress"), priceListItem("egress", "a/other")))
	status, ok := err.(apierrors.APIStatus)
	if !ok {
		t.Fatalf("err %T is not an API status", err)
	}
	d := status.Status().Details
	if d == nil || d.Name != billingv1alpha1.PublicPriceListName || d.Group != billingv1alpha1.GroupVersion.Group || d.Kind != "PriceList" {
		t.Errorf("details = %+v", d)
	}
}
