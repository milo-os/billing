// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func TestInvoiceChecksLimits(t *testing.T) {
	var defaults InvoiceChecksConfig
	SetDefaults_InvoiceChecksConfig(&defaults)
	limits, err := defaults.Limits()
	if err != nil {
		t.Fatal(err)
	}
	if limits.UsageChangePercent != 30 || limits.UsageChangeAmount.FloatString(2) != "100.00" ||
		limits.LateUsage.FloatString(2) != "100.00" || limits.FirstInvoice.FloatString(2) != "5000.00" {
		t.Errorf("default limits = %+v", limits)
	}

	for _, tc := range []struct {
		change  func(*InvoiceChecksConfig)
		wantErr string
	}{
		{func(c *InvoiceChecksConfig) { c.Disabled = []string{"LateUsage"} }, ""},
		{func(c *InvoiceChecksConfig) { c.LateUsageAmount = "0" }, ""},
		{func(c *InvoiceChecksConfig) { c.Disabled = []string{"Usage"} }, `"Usage" isn't a check`},
		{func(c *InvoiceChecksConfig) { c.UsageChangePercent = -1 }, "can't be negative"},
		{func(c *InvoiceChecksConfig) { c.LateUsageAmount = "$100" }, "invoiceChecks.lateUsageAmount"},
		{func(c *InvoiceChecksConfig) { c.FirstInvoiceAmount = "-1" }, "invoiceChecks.firstInvoiceAmount"},
	} {
		c := defaults
		tc.change(&c)
		_, err := c.Limits()
		if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%+v: err = %v, want %q", c, err, tc.wantErr)
		}
	}
}
