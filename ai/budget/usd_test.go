package budget

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first inputs of both tables are those of the gateway's
// TestRatesAndUSD: the two packages read money alike.
func TestParseUSD(t *testing.T) {
	for in, want := range map[string]int64{
		"": 0, "0": 0, "4": 4_000_000, "0.20": 200_000, "0.000001": 1, "12.5": 12_500_000,
		" 20.000 ": 20_000_000, "  ": 0, "0.00": 0, "007": 7_000_000,
		"999999999.999999": 999_999_999_999_999,
	} {
		got, err := ParseUSD(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{
		"-1", "1e3", "0.0000001", "abc", "1.", ".5",
		"+1", "1,5", "$5", "1 000", "0x10", "NaN", "1.2.3", "1234567890", "5\n5",
	} {
		_, err := ParseUSD(bad)
		assert.Error(t, err, bad)
	}
}

func TestFormatUSD(t *testing.T) {
	for micros, want := range map[int64]string{
		4_000_000: "4", 125: "0.000125", 100_000: "0.1",
		0: "0", 1: "0.000001", 5_000_000: "5", 500_000: "0.5", 12_340_000: "12.34", -1_500_000: "-1.5",
	} {
		assert.Equal(t, want, FormatUSD(micros))
		if micros >= 0 {
			back, err := ParseUSD(want)
			require.NoError(t, err)
			assert.Equal(t, micros, back)
		}
	}
}
