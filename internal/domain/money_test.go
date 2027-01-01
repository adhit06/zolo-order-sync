package domain

import "testing"

func TestParseCents(t *testing.T) {
	for in, want := range map[string]Cents{"18.5": 1850, "1.15": 115, "0.29": 29, "18.50": 1850, "18.5000": 1850, "12.0": 1200, "0": 0, "0.05": 5, "7": 700} {
		if got, err := ParseCents(in); err != nil || got != want {
			t.Errorf("ParseCents(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "+1", "1.", ".5", "1.005", "1.0050", "1e3", "1,5", "99999999999999999999"} {
		if got, err := ParseCents(in); err == nil {
			t.Errorf("ParseCents(%q) = %d, want error", in, got)
		}
	}
}

func TestParseDiscount(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, "10": 1000, "12.5": 1250, "12.500": 1250, "100": 10000} {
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

func TestLineTotalAndPercent(t *testing.T) {
	if got := LineTotal(1850, 10, 1000); got != 16650 {
		t.Errorf("exercise example = %d, want 16650", got)
	}
	// 5 cents less 10% is 4.5 per unit: rounding per unit would give 50.
	if got := LineTotal(5, 10, 1000); got != 45 {
		t.Errorf("line rounding = %d, want 45", got)
	}
	if got := LineTotal(5, 1, 1000); got != 5 {
		t.Errorf("half up = %d, want 5", got)
	}
	// 31.5 exactly; float arithmetic lands just below and gives 31.
	if got := LineTotal(45, 1, 3000); got != 32 {
		t.Errorf("exact half = %d, want 32", got)
	}
	if got := Percent(19, 800); got != 2 { // 1.52
		t.Errorf("SST rounding = %d, want 2", got)
	}
	if got := Percent(22650, 800); got != 1812 {
		t.Errorf("8%% SST = %d, want 1812", got)
	}
}
