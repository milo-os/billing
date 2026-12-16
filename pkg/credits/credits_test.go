// SPDX-License-Identifier: AGPL-3.0-only

package credits

import (
	"fmt"
	"strings"
	"testing"
)

func TestApply(t *testing.T) {
	// $100.00 of racks and $25.00 of compute, with tax.
	lines := []Line{{Service: "rack", Amount: 10000}, {Service: "compute", Amount: 2500}}
	for _, tc := range []struct {
		name    string
		payable int64
		lines   []Line
		credits []Credit
		want    string
	}{
		{"pays part of it", 12500, lines, []Credit{{Name: "a", Amount: 10000}}, "a 100.00"},
		{"pays all of it, and keeps the rest", 12500, lines, []Credit{{Name: "a", Amount: 50000}}, "a 125.00"},
		{"used in order", 12500, lines, []Credit{{Name: "a", Amount: 3000}, {Name: "b", Amount: 50000}, {Name: "c", Amount: 100}}, "a 30.00, b 95.00"},
		{"only its services' lines", 12500, lines, []Credit{{Name: "a", Amount: 10000, Services: []string{"compute"}}}, "a 25.00"},
		{"a line already paid for isn't paid again", 12500, lines,
			[]Credit{{Name: "any", Amount: 11000}, {Name: "compute", Amount: 10000, Services: []string{"compute"}}}, "any 110.00, compute 15.00"},
		{"services the invoice doesn't bill", 12500, lines, []Credit{{Name: "a", Amount: 10000, Services: []string{"storage"}}}, ""},
		{"a line without a service isn't covered by a limited credit", 5000, []Line{{Amount: 5000}}, []Credit{{Name: "a", Amount: 100, Services: []string{"rack"}}}, ""},
		// $100.00 of racks less $40.00 given back leaves $60.00 to pay.
		{"never more than there is to pay", 6000, []Line{{Service: "rack", Amount: 10000}, {Service: "xc", Amount: -4000}}, []Credit{{Name: "a", Amount: 10000}}, "a 60.00"},
		{"a cent of tax that's on no line", 12501, lines, []Credit{{Name: "a", Amount: 20000}}, "a 125.01"},
		{"nothing to pay", 0, []Line{{Service: "rack", Amount: 100}, {Amount: -100}}, []Credit{{Name: "a", Amount: 100}}, ""},
		{"a credit in the customer's favour", -500, []Line{{Amount: -500}}, []Credit{{Name: "a", Amount: 100}}, ""},
		{"no credit", 12500, lines, nil, ""},
	} {
		var got []string
		applied := Apply(tc.payable, tc.lines, tc.credits)
		for _, a := range applied {
			got = append(got, fmt.Sprintf("%s %s", a.Name, Format(a.Amount)))
		}
		if s := strings.Join(got, ", "); s != tc.want {
			t.Errorf("%s: applied %q, want %q", tc.name, s, tc.want)
		}
		if total := Total(applied); total > max(tc.payable, 0) {
			t.Errorf("%s: applied %d, more than the %d to pay", tc.name, total, tc.payable)
		}
	}
}

func TestCents(t *testing.T) {
	for in, want := range map[string]int64{"125.50": 12550, "125.5": 12550, "125": 12500, "0.01": 1, "-3.10": -310, "0": 0} {
		if got, err := Cents(in); err != nil || got != want {
			t.Errorf("Cents(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1.005", "abc", ".5", "1e3", "--1"} {
		if got, err := Cents(in); err == nil {
			t.Errorf("Cents(%q) = %d, want an error", in, got)
		}
	}
	for in, want := range map[int64]string{12550: "125.50", 1: "0.01", 0: "0.00", -310: "-3.10"} {
		if got := Format(in); got != want {
			t.Errorf("Format(%d) = %q, want %q", in, got, want)
		}
	}
}
