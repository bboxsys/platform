package budget

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The rules for money are the model gateway's (ai/gateway/config.go).
// They are written again here because this package cannot import the
// gateway, whose tests import ai/instance, which imports this package.
// Change both together; usd_test.go holds the same inputs as the
// gateway's test.

// usdPattern is a non-negative decimal amount of US dollars with at most
// six decimals: the precision of a millionth.
var usdPattern = regexp.MustCompile(`^[0-9]{1,9}(\.[0-9]{1,6})?$`)

var errAmount = errors.New("must be a decimal amount of US dollars with at most six decimals")

// ParseUSD reads a budget amount, a decimal string of at most six
// decimals and zero or more, as millionths of a US dollar; "" is zero.
func ParseUSD(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if !usdPattern.MatchString(s) {
		return 0, errAmount
	}
	whole, frac, _ := strings.Cut(s, ".")
	frac += strings.Repeat("0", 6-len(frac))
	// Neither can fail: the pattern bounds both to a few digits.
	w, _ := strconv.ParseInt(whole, 10, 64)
	f, _ := strconv.ParseInt(frac, 10, 64)
	return w*1_000_000 + f, nil
}

// FormatUSD writes millionths of a US dollar as ParseUSD reads them,
// without trailing zeros: 5000000 is "5", 500000 is "0.5".
func FormatUSD(micros int64) string {
	neg := micros < 0
	if neg {
		micros = -micros
	}
	s := strconv.FormatInt(micros/1_000_000, 10)
	if f := micros % 1_000_000; f != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%06d", f), "0")
	}
	if neg {
		s = "-" + s
	}
	return s
}

// micros is the budget in millionths of a US dollar; 0 is no limit.
func (b Budget) micros() (daily, monthly int64, err error) {
	if daily, err = ParseUSD(b.DailyUSD); err != nil {
		return 0, 0, fmt.Errorf("daily_usd %w", err)
	}
	if monthly, err = ParseUSD(b.MonthlyUSD); err != nil {
		return 0, 0, fmt.Errorf("monthly_usd %w", err)
	}
	return daily, monthly, nil
}

// normal is the budget with its amounts in FormatUSD's form; an empty
// amount stays empty.
func (b Budget) normal() (Budget, error) {
	daily, monthly, err := b.micros()
	if err != nil {
		return Budget{}, err
	}
	var out Budget
	if strings.TrimSpace(b.DailyUSD) != "" {
		out.DailyUSD = FormatUSD(daily)
	}
	if strings.TrimSpace(b.MonthlyUSD) != "" {
		out.MonthlyUSD = FormatUSD(monthly)
	}
	return out, nil
}
