// Package schedule parses cron-style schedules and runs work on them
// (docs/AGENT_PAIRING_AND_SECRETS.md, "Schedules").
//
// A spec is five fields separated by spaces,
//
//	minute        0-59
//	hour          0-23
//	day of month  1-31
//	month         1-12 or jan-dec
//	day of week   0-7 or sun-sat (0 and 7 are Sunday)
//
// each a comma-separated list of `*`, a value, a range `a-b`, or either
// with a step (`*/15`, `1-30/2`, `5/10` for 5 to the field's end every
// 10). Names are case-insensitive. When both day fields are restricted
// (neither starts with `*`) a day matching either runs, as cron does.
//
// A spec may also be `@every DURATION` (at least one minute, counted from
// the previous run), `@hourly` (0 * * * *), `@daily` (0 0 * * *) or
// `@weekly` (0 0 * * 0).
//
// Times are read in the schedule's location, UTC when none is given. Across
// a daylight saving change a local time that does not exist is skipped and
// one that occurs twice runs once, at its first occurrence.
package schedule

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// horizon is how far Next looks before it gives up.
const horizon = 5 * 366 * 24 * time.Hour

// MinEvery is the shortest @every interval.
const MinEvery = time.Minute

// Schedule is a parsed spec. The zero Schedule never runs.
type Schedule struct {
	spec  string
	loc   *time.Location
	every time.Duration

	// The cron form: one bit per allowed value.
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
	set                           bool
}

// String is the spec the schedule was parsed from.
func (s Schedule) String() string { return s.spec }

// Location is the location the schedule's times are read in.
func (s Schedule) Location() *time.Location {
	if s.loc == nil {
		return time.UTC
	}
	return s.loc
}

type field struct {
	name     string
	min, max int
	names    map[string]int
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dayNames   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

	fields = [5]field{
		{name: "minute", min: 0, max: 59},
		{name: "hour", min: 0, max: 23},
		{name: "day of month", min: 1, max: 31},
		{name: "month", min: 1, max: 12, names: monthNames},
		{name: "day of week", min: 0, max: 7, names: dayNames},
	}

	shorthands = map[string]string{
		"@hourly": "0 * * * *",
		"@daily":  "0 0 * * *",
		"@weekly": "0 0 * * 0",
	}
)

// Parse reads a spec; a nil loc is UTC.
func Parse(spec string, loc *time.Location) (Schedule, error) {
	if loc == nil {
		loc = time.UTC
	}
	trimmed := strings.TrimSpace(spec)
	s := Schedule{spec: trimmed, loc: loc, set: true}
	if strings.HasPrefix(trimmed, "@") {
		word, rest, _ := strings.Cut(trimmed, " ")
		word = strings.ToLower(word)
		if word == "@every" {
			d, err := time.ParseDuration(strings.TrimSpace(rest))
			if err != nil {
				return Schedule{}, fmt.Errorf("schedule: @every needs a duration such as 15m")
			}
			if d < MinEvery {
				return Schedule{}, fmt.Errorf("schedule: @every is at least %s", MinEvery)
			}
			s.every = d
			return s, nil
		}
		expanded, ok := shorthands[word]
		if !ok || strings.TrimSpace(rest) != "" {
			return Schedule{}, fmt.Errorf("schedule: %q is not @every, @hourly, @daily or @weekly", word)
		}
		trimmed = expanded
	}
	parts := strings.Fields(trimmed)
	if len(parts) != 5 {
		return Schedule{}, fmt.Errorf("schedule: a spec has 5 fields, not %d", len(parts))
	}
	var bits [5]uint64
	for i, p := range parts {
		b, err := parseField(p, fields[i])
		if err != nil {
			return Schedule{}, err
		}
		bits[i] = b
	}
	// Day of week 7 is Sunday.
	if bits[4]&(1<<7) != 0 {
		bits[4] = bits[4]&^(1<<7) | 1
	}
	s.minute, s.hour, s.dom, s.month, s.dow = bits[0], bits[1], bits[2], bits[3], bits[4]
	s.domStar = strings.HasPrefix(parts[2], "*")
	s.dowStar = strings.HasPrefix(parts[4], "*")
	if !s.domStar && s.dowStar && !s.daysOccur() {
		return Schedule{}, errors.New("schedule: the days of month never occur in the months")
	}
	return s, nil
}

// daysOccur reports whether some allowed day of month exists in some
// allowed month (February counted with 29 days).
func (s Schedule) daysOccur() bool {
	lengths := [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	for m := 1; m <= 12; m++ {
		if s.month&(1<<m) == 0 {
			continue
		}
		for d := 1; d <= lengths[m]; d++ {
			if s.dom&(1<<d) != 0 {
				return true
			}
		}
	}
	return false
}

func parseField(text string, f field) (uint64, error) {
	if text == "" {
		return 0, fmt.Errorf("schedule: the %s field is empty", f.name)
	}
	var bits uint64
	for _, item := range strings.Split(text, ",") {
		b, err := parseItem(item, f)
		if err != nil {
			return 0, err
		}
		bits |= b
	}
	return bits, nil
}

func parseItem(item string, f field) (uint64, error) {
	bad := func(why string) error {
		return fmt.Errorf("schedule: %s field %q: %s", f.name, item, why)
	}
	rng, stepText, hasStep := strings.Cut(item, "/")
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepText)
		if err != nil || n < 1 {
			return 0, bad("the step is a positive number")
		}
		step = n
	}
	lo, hi := f.min, f.max
	if f.name == "day of week" {
		// `*` is 0-6; 7 is only an alias.
		hi = 6
	}
	switch {
	case rng == "*":
	case rng == "":
		return 0, bad("a value is missing")
	default:
		a, b, isRange := strings.Cut(rng, "-")
		var err error
		if lo, err = value(a, f); err != nil {
			return 0, bad(err.Error())
		}
		switch {
		case isRange:
			if hi, err = value(b, f); err != nil {
				return 0, bad(err.Error())
			}
			if hi < lo {
				return 0, bad("a range runs from low to high")
			}
		case hasStep:
			// `5/10` is 5 to the field's end.
			hi = f.max
			if f.name == "day of week" {
				hi = 6
			}
		default:
			hi = lo
		}
	}
	var bits uint64
	for v := lo; v <= hi; v += step {
		bits |= 1 << v
	}
	return bits, nil
}

func value(text string, f field) (int, error) {
	if n, ok := f.names[strings.ToLower(text)]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", text)
	}
	if n < f.min || n > f.max {
		return 0, fmt.Errorf("%d is outside %d-%d", n, f.min, f.max)
	}
	return n, nil
}

// Next is the first instant strictly after after at which the schedule
// runs, in the schedule's location; zero when there is none within five
// years. For @every it is after plus the interval.
func (s Schedule) Next(after time.Time) time.Time {
	if !s.set {
		return time.Time{}
	}
	if s.every > 0 {
		return after.Add(s.every)
	}
	loc := s.Location()
	start := after.In(loc)
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	// A wall-clock time more than a clock change before after's own is
	// never after it.
	floor := time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), start.Minute(), 0, 0, time.UTC).Add(-3 * time.Hour)
	end := day.Add(horizon)
	minutes := bitsOf(s.minute, 59)
	hours := bitsOf(s.hour, 23)
	for ; day.Before(end); day = day.AddDate(0, 0, 1) {
		if !s.dayMatches(day) {
			continue
		}
		for _, h := range hours {
			for _, m := range minutes {
				civil := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
				if civil.Before(floor) {
					continue
				}
				t, ok := firstInstant(civil, loc)
				if ok && t.After(after) {
					return t
				}
			}
		}
	}
	return time.Time{}
}

// dayMatches applies the day fields to a date (held in UTC as a civil
// date).
func (s Schedule) dayMatches(day time.Time) bool {
	if s.month&(1<<int(day.Month())) == 0 {
		return false
	}
	domOK := s.dom&(1<<day.Day()) != 0
	dowOK := s.dow&(1<<int(day.Weekday())) != 0
	switch {
	case s.domStar && s.dowStar:
		return true
	case s.domStar:
		return dowOK
	case s.dowStar:
		return domOK
	default:
		return domOK || dowOK
	}
}

// firstInstant is the earliest instant whose wall clock in loc reads the
// civil time (a time in UTC standing for wall-clock fields); ok is false
// when no instant does (the hour a clock skips).
func firstInstant(civil time.Time, loc *time.Location) (time.Time, bool) {
	var best time.Time
	seen := map[int]bool{}
	for _, probe := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		_, off := civil.Add(probe).In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		t := civil.Add(-time.Duration(off) * time.Second).In(loc)
		if !sameWallClock(t, civil) {
			continue
		}
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	return best, !best.IsZero()
}

func sameWallClock(t, civil time.Time) bool {
	y, mo, d := t.Date()
	cy, cmo, cd := civil.Date()
	return y == cy && mo == cmo && d == cd && t.Hour() == civil.Hour() && t.Minute() == civil.Minute()
}

func bitsOf(bits uint64, max int) []int {
	var out []int
	for v := 0; v <= max; v++ {
		if bits&(1<<v) != 0 {
			out = append(out, v)
		}
	}
	return out
}
