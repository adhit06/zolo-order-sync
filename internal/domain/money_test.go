package domain

import "testing"

func TestParseCents(t *testing.T) {
	for in, want := range map[string]Cents{"18.5": 1850, "18.50": 1850, "12.0": 1200, "0": 0, "0.05": 5, "7": 700} {
		if got, err := ParseCents(in); err != nil || got != want {
			t.Errorf("ParseCents(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "+1", "1.", ".5", "1.005", "1e3", "1,5", "99999999999999999999"} {
		if got, err := ParseCents(in); err == nil {
			t.Errorf("ParseCents(%q) = %d, want error", in, got)
		}
	}
}

func TestParseDiscount(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, "10": 1000, "12.5": 1250, "100": 10000} {
		if got, err := ParseDiscount(in); err != nil || got != want {
			t.Errorf("ParseDiscount(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"100.01", "-5", "abc"} {
		if _, err := ParseDiscount(in); err == nil {
			t.Errorf("ParseDiscount(%q) accepted", in)
		}
	}
}
