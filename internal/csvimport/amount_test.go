package csvimport

import "testing"

func TestExactAmountOverridesNumericField(t *testing.T) {
	// Exact CSV input takes precedence over a rounded legacy numeric field.
	if got, err := amountUnits(90071992.5474099, 100000000, "90071992.54740991"); err != nil || got != 9007199254740991 {
		t.Fatal(got, err)
	}
}
