package domain

import (
	"fmt"
	"strconv"
	"strings"
)

// Cents is money as an integer. Money never passes through float64.
type Cents int64

// maxHundredths keeps later multiplications far away from int64 overflow.
const maxHundredths = 1_000_000_000

// maxGross bounds price times quantity, so that LineTotal cannot overflow.
const maxGross = 900_000_000_000_000

// LineTotal applies the discount to the whole line and rounds half up once.
// Rounding the unit price first would multiply the rounding error by qty.
// 1850 x 10 at 1000 basis points (10%) = 16650.
func LineTotal(unit Cents, qty, discountBps int64) Cents {
	return Cents((int64(unit)*qty*(10_000-discountBps) + 5_000) / 10_000)
}

// Percent returns bps basis points of amount, rounded half up.
func Percent(amount Cents, bps int64) Cents {
	return Cents((int64(amount)*bps + 5_000) / 10_000)
}

// parseHundredths turns a non-negative decimal with at most two
// significant places into
// an integer number of hundredths: "18.5" -> 1850.
func parseHundredths(s string) (int64, error) {
	whole, frac, hasDot := strings.Cut(s, ".")
	if !digits(whole) || (hasDot && !digits(frac)) {
		return 0, fmt.Errorf("%q is not a plain non-negative number", s)
	}
	if len(frac) > 2 { // "18.5000" is exact, and what a wider database column holds
		frac = frac[:2] + strings.TrimRight(frac[2:], "0")
	}
	if len(frac) > 2 {
		return 0, fmt.Errorf("%q has more than two decimal places", s)
	}
	n, err := strconv.ParseInt(whole+(frac + "00")[:2], 10, 64)
	if err != nil || n > maxHundredths {
		return 0, fmt.Errorf("%q is too large", s)
	}
	return n, nil
}

// digits reports whether s is non-empty ASCII digits. It rejects signs and
// exponents, which strconv and JSON would otherwise let through.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ParseCents parses a price such as "18.50".
func ParseCents(s string) (Cents, error) {
	n, err := parseHundredths(s)
	return Cents(n), err
}

// ParseDiscount parses a percentage into basis points: "10" -> 1000.
// An empty string means no discount.
func ParseDiscount(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	bps, err := parseHundredths(s)
	if err != nil {
		return 0, err
	}
	if bps > 100_00 {
		return 0, fmt.Errorf("discount %q is above 100 percent", s)
	}
	return bps, nil
}
