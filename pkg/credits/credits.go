// SPDX-License-Identifier: AGPL-3.0-only

// Package credits is the rule for how credit pays for an invoice. Billing
// says which credits an invoice may use (Invoice spec.credits), and the
// invoicing provider, which knows the tax, applies them with Apply.
package credits

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Line is what one of an invoice's lines comes to: its amount after its
// discount, plus its tax, in cents.
type Line struct {
	// Service is the line's service key, "" for a line without one.
	Service string
	Amount  int64
}

// Credit is credit an invoice may use, in cents.
type Credit struct {
	Name   string
	Amount int64
	// Services limits it to these services' lines. Empty is any line.
	Services []string
}

// Applied is how much of a credit an invoice used, in cents.
type Applied struct {
	Name   string
	Amount int64
}

// Apply works out how much of each credit an invoice uses, leaving out
// those it uses none of. payable is what there is to pay: the invoice's
// total with tax.
//
// Credit is applied after tax, like a payment. Credits are used in the order
// given, and each pays the lines it covers in order, as far as it goes: an
// invoice with $125.00 to pay and $100.00 of credit has $100.00 applied and
// $25.00 left. Credit never pays more than payable, so a line that takes
// money off the invoice lowers what credit is used for.
func Apply(payable int64, lines []Line, credits []Credit) []Applied {
	left := make([]int64, len(lines))
	for i, l := range lines {
		left[i] = max(l.Amount, 0)
	}
	var out []Applied
	for _, c := range credits {
		var used int64
		for i, l := range lines {
			if len(c.Services) > 0 && !slices.Contains(c.Services, l.Service) {
				continue
			}
			pay := min(c.Amount-used, left[i], payable)
			if pay <= 0 {
				continue
			}
			left[i] -= pay
			payable -= pay
			used += pay
		}
		if len(c.Services) == 0 {
			// Tax rounded on the invoice rather than each line can leave a
			// cent that's on no line.
			if pay := min(c.Amount-used, payable); pay > 0 {
				payable -= pay
				used += pay
			}
		}
		if used > 0 {
			out = append(out, Applied{Name: c.Name, Amount: used})
		}
	}
	return out
}

// Total adds up what was applied.
func Total(applied []Applied) int64 {
	var total int64
	for _, a := range applied {
		total += a.Amount
	}
	return total
}

// Cents reads a decimal amount with up to two decimal places, such as
// "125.5".
func Cents(amount string) (int64, error) {
	whole, frac, _ := strings.Cut(strings.TrimPrefix(amount, "-"), ".")
	if len(frac) > 2 || whole == "" {
		return 0, fmt.Errorf("%q isn't an amount in dollars and cents", amount)
	}
	n, err := strconv.ParseUint(whole+(frac + "00")[:2], 10, 63)
	if err != nil {
		return 0, fmt.Errorf("%q isn't an amount in dollars and cents", amount)
	}
	if strings.HasPrefix(amount, "-") {
		return -int64(n), nil
	}
	return int64(n), nil
}

// Format writes cents as a decimal amount, such as "125.50".
func Format(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}
