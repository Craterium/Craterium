package schedule

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"time"
)

// Expr is a parsed 5-field cron expression: minute hour day-of-month month
// day-of-week. Fields take *, numbers, ranges (1-5), steps (*/15, 0-30/10, 5/10)
// and lists (1,15,30); months and weekdays also take names (jan, mon). Sunday is
// 0 or 7. As in Vixie cron, when both day fields are restricted a day matches
// if either does. @hourly, @daily (@midnight), @weekly, @monthly and @yearly
// (@annually) are accepted too.
type Expr struct {
	minute, hour, dom, month, dow uint64 // bit n set: value n matches
	domStar, dowStar              bool
	text                          string
}

type field struct {
	name     string
	min, max int
	names    map[string]int
}

var (
	fMinute = field{"minute", 0, 59, nil}
	fHour   = field{"hour", 0, 23, nil}
	fDom    = field{"day of month", 1, 31, nil}
	fMonth  = field{"month", 1, 12, map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}}
	fDow = field{"day of week", 0, 7, map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}}
)

var macros = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

// Parse parses a cron expression. Errors are written for the person typing it.
func Parse(text string) (*Expr, error) {
	text = strings.TrimSpace(text)
	src := text
	if m, ok := macros[strings.ToLower(text)]; ok {
		src = m
	} else if strings.HasPrefix(text, "@") {
		return nil, fmt.Errorf("unknown shortcut %q; use @hourly, @daily, @weekly, @monthly or @yearly", text)
	}
	parts := strings.Fields(src)
	if len(parts) != 5 {
		return nil, errors.New("a cron expression has 5 fields: minute hour day-of-month month day-of-week")
	}
	e := &Expr{text: text}
	var err error
	if e.minute, err = parseField(parts[0], fMinute); err != nil {
		return nil, err
	}
	if e.hour, err = parseField(parts[1], fHour); err != nil {
		return nil, err
	}
	if e.dom, err = parseField(parts[2], fDom); err != nil {
		return nil, err
	}
	if e.month, err = parseField(parts[3], fMonth); err != nil {
		return nil, err
	}
	if e.dow, err = parseField(parts[4], fDow); err != nil {
		return nil, err
	}
	if e.dow&(1<<7) != 0 {
		e.dow = e.dow&^(1<<7) | 1 // 7 is Sunday too
	}
	e.domStar = strings.HasPrefix(parts[2], "*")
	e.dowStar = strings.HasPrefix(parts[4], "*")
	// "30 2 31 2 *" would never run
	if e.dowStar && !possibleDay(e.dom, e.month) {
		return nil, errors.New("that day of the month never occurs in the chosen months")
	}
	return e, nil
}

func possibleDay(dom, month uint64) bool {
	days := [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	for m := 1; m <= 12; m++ {
		if month&(1<<m) != 0 && bits.TrailingZeros64(dom) <= days[m] {
			return true
		}
	}
	return false
}

func (f field) value(s string) (int, error) {
	if v, ok := f.names[strings.ToLower(s)]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a number", f.name, s)
	}
	if v < f.min || v > f.max {
		return 0, fmt.Errorf("%s: %d is outside %d-%d", f.name, v, f.min, f.max)
	}
	return v, nil
}

func parseField(s string, f field) (uint64, error) {
	var set uint64
	for part := range strings.SplitSeq(s, ",") {
		if part == "" {
			return 0, fmt.Errorf("%s: empty list item", f.name)
		}
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 || n > f.max {
				return 0, fmt.Errorf("%s: bad step %q", f.name, stepText)
			}
			step = n
		}
		lo, hi := f.min, f.max
		switch {
		case rng == "*":
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if lo, err = f.value(a); err != nil {
				return 0, err
			}
			if hi, err = f.value(b); err != nil {
				return 0, err
			}
			if lo > hi {
				return 0, fmt.Errorf("%s: range %s goes backwards", f.name, rng)
			}
		default:
			v, err := f.value(rng)
			if err != nil {
				return 0, err
			}
			lo = v
			if !hasStep {
				hi = v
			}
		}
		for v := lo; v <= hi; v += step {
			set |= 1 << v
		}
	}
	return set, nil
}

// String returns the expression as it was written.
func (e *Expr) String() string { return e.text }

func (e *Expr) dayMatches(t time.Time) bool {
	dom := e.dom&(1<<t.Day()) != 0
	dow := e.dow&(1<<int(t.Weekday())) != 0
	if e.domStar || e.dowStar {
		return dom && dow
	}
	return dom || dow
}

// Next returns the first matching minute strictly after t, in t's time zone, or
// the zero time if there is none within five years. A time that does not exist on
// a daylight-saving change is skipped; a time that exists twice runs once (the
// first time).
func (e *Expr) Next(t time.Time) time.Time {
	loc := t.Location()
	start := t
	t = t.Truncate(time.Minute).Add(time.Minute)
	limit := start.AddDate(5, 0, 0)
	for t.Before(limit) {
		if e.month&(1<<int(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !e.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if e.hour&(1<<t.Hour()) == 0 {
			// absolute steps: wall-clock arithmetic loops in a repeated hour
			t = t.Add(time.Hour).Add(-time.Duration(t.Minute()) * time.Minute)
			continue
		}
		if e.minute&(1<<t.Minute()) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		// the second pass through a repeated hour (end of daylight saving time)
		if !time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc).Equal(t) {
			t = t.Add(time.Minute)
			continue
		}
		if !t.After(start) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
