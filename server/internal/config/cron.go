package config

import (
	"strconv"
	"strings"

	"github.com/robfig/cron/v3"
)

// CronParser parses the expressions ValidCron accepts: five fields, no
// seconds and no @ descriptors.
var CronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ValidCron mirrors cron-validator's isValidCron with its default options
// (no seconds, no month/weekday names, no "?", weekdays 0-6).
func ValidCron(expr string) bool {
	fields := strings.FieldsFunc(expr, isJSSpace)
	if len(fields) != 5 {
		return false
	}
	limits := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}
	for i, f := range fields {
		if !validForRange(f, limits[i][0], limits[i][1]) {
			return false
		}
	}
	return true
}

// isJSSpace matches JavaScript's \s.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func validForRange(value string, start, stop int) bool {
	for _, r := range value {
		if !(r >= '0' && r <= '9') && r != '-' && r != ',' && r != '/' && r != '*' {
			return false
		}
	}
	for _, cond := range strings.Split(value, ",") {
		if strings.HasSuffix(cond, "/") {
			return false
		}
		parts := strings.Split(cond, "/")
		if len(parts) > 2 {
			return false
		}
		if !validRange(parts[0], start, stop) {
			return false
		}
		if len(parts) == 2 && !validStep(parts[1]) {
			return false
		}
	}
	return true
}

func validRange(value string, start, stop int) bool {
	sides := strings.Split(value, "-")
	switch len(sides) {
	case 1:
		if value == "*" {
			return true
		}
		n, ok := parseInt(value)
		return ok && n >= start && n <= stop
	case 2:
		small, ok1 := parseInt(sides[0])
		big, ok2 := parseInt(sides[1])
		return ok1 && ok2 && small <= big && small >= start && small <= stop && big >= start && big <= stop
	}
	return false
}

// validStep accepts digits only with a value above zero, however large.
func validStep(s string) bool {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return false
	}
	return strings.Trim(s, "0") != ""
}

// parseInt accepts only ASCII digits; values too large for an int are
// reported as not ok, which every caller treats as out of range.
func parseInt(s string) (int, bool) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}
