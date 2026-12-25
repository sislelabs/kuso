// Package cronsched computes fire times for the standard 5-field cron
// schedules kuso accepts (Normalize), with the same
// semantics as the robfig/cron parser the kube CronJob controller uses:
// month/day-of-week names, the @hourly..@yearly macros, and OR-matching
// of day-of-month and day-of-week when both are restricted.
package cronsched

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrInvalid is returned for a schedule this package can't parse.
var ErrInvalid = errors.New("invalid cron schedule")

// Schedule is a parsed 5-field cron expression.
type Schedule struct {
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
}

var macros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var names = [5]map[string]int{
	3: {"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12},
	4: {"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6},
}

var fieldNames = [5]string{"minute", "hour", "day-of-month", "month", "day-of-week"}

var bounds = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// Parse parses a 5-field expression or one of the @ macros.
func Parse(spec string) (*Schedule, error) {
	spec = strings.TrimSpace(spec)
	if m, ok := macros[strings.ToLower(spec)]; ok {
		spec = m
	}
	if strings.HasPrefix(spec, "@") {
		return nil, fmt.Errorf("%w: %q is not a supported macro (@yearly, @monthly, @weekly, @daily, @hourly); or use the 5-field form, e.g. `0 * * * *`", ErrInvalid, spec)
	}
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: %q is not a 5-field cron expression, e.g. `*/15 * * * *`", ErrInvalid, spec)
	}
	var bits [5]uint64
	var star [5]bool
	for i, f := range fields {
		b, s, err := parseField(strings.ToLower(f), i)
		if err != nil {
			return nil, fmt.Errorf("%w: %q is not a valid 5-field cron expression: %v", ErrInvalid, spec, err)
		}
		bits[i], star[i] = b, s
	}
	// 7 is Sunday too.
	if bits[4]&(1<<7) != 0 {
		bits[4] |= 1
	}
	return &Schedule{minute: bits[0], hour: bits[1], dom: bits[2], month: bits[3], dow: bits[4], domStar: star[2], dowStar: star[4]}, nil
}

// Normalize is the form of spec Kubernetes takes, or an error for one it
// would refuse: single spaces, lower-case macros, and Sunday as 0. Crontab
// also calls Sunday 7, but a CronJob with a 7 is invalid. Every schedule a
// user can set goes through here before it is stored.
func Normalize(spec string) (string, error) {
	if _, err := Parse(spec); err != nil {
		return "", err
	}
	fields := strings.Fields(spec)
	if len(fields) == 1 {
		return strings.ToLower(fields[0]), nil
	}
	for i := range fields {
		fields[i] = strings.ReplaceAll(fields[i], "?", "*")
	}
	fields[4] = sundayAsZero(fields[4])
	return strings.Join(fields, " "), nil
}

// sundayAsZero spells out the parts of a valid day-of-week field that name
// day 7. The others stay as written.
func sundayAsZero(field string) string {
	parts := strings.Split(field, ",")
	for i, part := range parts {
		days, _, _ := strings.Cut(part, "/")
		from, to, _ := strings.Cut(days, "-")
		if from != "7" && to != "7" {
			continue
		}
		bits, _, _ := parseField(strings.ToLower(part), 4)
		var out []string
		for d := range 8 {
			if bits&(1<<d) != 0 && !(d == 7 && bits&1 != 0) {
				out = append(out, strconv.Itoa(d%7))
			}
		}
		parts[i] = strings.Join(out, ",")
	}
	return strings.Join(parts, ",")
}

func parseField(f string, idx int) (uint64, bool, error) {
	lo, hi := bounds[idx][0], bounds[idx][1]
	var out uint64
	star := false
	for _, part := range strings.Split(f, ",") {
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("the step in %q is out of range", part)
			}
			step = n
		}
		var start, end int
		switch {
		case rng == "*" || rng == "?":
			start, end = lo, hi
			if step == 1 {
				star = true
			}
		default:
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if start, err = value(a, idx); err != nil {
				return 0, false, err
			}
			end = start
			if isRange {
				if end, err = value(b, idx); err != nil {
					return 0, false, err
				}
			} else if hasStep && !(idx == 4 && start == 7) {
				end = hi
				if idx == 4 {
					// Kubernetes ends an open day-of-week range at Saturday.
					end = 6
				}
			}
		}
		if start < lo || end > hi {
			return 0, false, fmt.Errorf("%s %q is out of range %d-%d", fieldNames[idx], part, lo, hi)
		}
		if start > end {
			return 0, false, fmt.Errorf("%s %q is a reversed range", fieldNames[idx], part)
		}
		for v := start; v <= end; v += step {
			out |= 1 << uint(v)
		}
	}
	return out, star, nil
}

func value(s string, idx int) (int, error) {
	if n, ok := names[idx][s]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad value %q", s)
	}
	return n, nil
}

// searchLimit bounds Next: a schedule with no fire time in five years
// (e.g. "0 0 30 2 *") never fires.
const searchLimit = 5 * 366 * 24 * time.Hour

// Next returns the first fire time strictly after t, in UTC, or the zero
// time when the schedule never fires. A local zone skips an hour in spring,
// and stepping hour by hour through it never ends.
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(searchLimit)
	for t.Before(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if s.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

func (s *Schedule) dayMatches(t time.Time) bool {
	domMatch := s.dom&(1<<uint(t.Day())) != 0
	dowMatch := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domStar || s.dowStar {
		return domMatch && dowMatch
	}
	return domMatch || dowMatch
}

// Interval is the gap between the next two fire times after t: the
// period a run has before it starts holding up the next one. Zero when
// the schedule fires fewer than twice in the search window.
func (s *Schedule) Interval(t time.Time) time.Duration {
	a := s.Next(t)
	if a.IsZero() {
		return 0
	}
	b := s.Next(a)
	if b.IsZero() {
		return 0
	}
	return b.Sub(a)
}

// maxGapWindow covers a weekly pattern; three gaps cover a monthly one.
const maxGapWindow = 8 * 24 * time.Hour

// MaxGap is the longest wait for a run the schedule has from t on: from t to
// the next one, and between the ones after it. Zero when it never fires.
func (s *Schedule) MaxGap(t time.Time) time.Duration {
	var longest time.Duration
	for at, i := t, 0; i < 3 || at.Sub(t) < maxGapWindow; i++ {
		next := s.Next(at)
		if next.IsZero() {
			break
		}
		longest = max(longest, next.Sub(at))
		at = next
	}
	return longest
}
