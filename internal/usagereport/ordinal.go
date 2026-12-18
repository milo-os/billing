// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import "fmt"

// Ordinal writes a day of the month as "1st", "22nd" or "18th".
func Ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}
