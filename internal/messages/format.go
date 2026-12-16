package messages

import (
	"strings"
	"time"

	"golang.org/x/text/message"
	"golang.org/x/text/number"

	"html/template"
)

// Number formats a quantity with the locale's digit grouping: 1,234 in US
// English. Identifiers such as a version or account number are not
// quantities; pass them as they are.
func Number(loc Locale, n int64) string {
	return message.NewPrinter(loc.tag()).Sprint(n)
}

// Bytes phrases a byte count for someone reading a page or a terminal line,
// such as "5.4 GiB".
//
// Powers of 1024 with the IEC names, because these are files on a disk and
// that is what an operator's `du -h` will say about the same directory. It is
// for reading, never for parsing: the exact figure stays in the API's JSON,
// which is where a caller that needs to compute on it should look. The figure
// takes the locale's decimal separator; the unit symbols are international.
func Bytes[N int | int64 | uint64](loc Locale, n N) string {
	p := message.NewPrinter(loc.tag())
	if n < 0 {
		return p.Sprint("-", Bytes(loc, uint64(-int64(n))))
	}
	const unit = 1024
	if uint64(n) < unit {
		return p.Sprint(number.Decimal(uint64(n)), " B")
	}
	div, exp := uint64(unit), 0
	for m := uint64(n) / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return p.Sprint(number.Decimal(float64(n)/float64(div), number.Scale(1)), " ", string("KMGTPE"[exp]), "iB")
}

// Dollars formats an amount of US dollars given in millionths, rounded to the
// cent, such as "$1,234.50".
func Dollars(loc Locale, micros int64) string {
	cents := (micros + 5_000) / 10_000
	return message.NewPrinter(loc.tag()).Sprint("$", number.Decimal(float64(cents)/100, number.Scale(2)))
}

// List joins items the way the locale separates the members of a list, so a
// message takes the whole list as one value. In US English that is a comma.
func List(loc Locale, items []string) string {
	return strings.Join(items, listSeparator(loc))
}

// ListHTML is List for items that are already markup, such as links.
func ListHTML(loc Locale, items []template.HTML) template.HTML {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = string(item)
	}
	return template.HTML(strings.Join(parts, template.HTMLEscapeString(listSeparator(loc))))
}

func listSeparator(Locale) string { return ", " }

// DateStyle names one way of showing a time. Callers choose a style and never a
// layout, so a locale decides the order of its parts.
type DateStyle int

const (
	// DateTime is a date and time, such as "Jan 2, 2006 15:04".
	DateTime DateStyle = iota
	// DateTimeUTC is DateTime in UTC, naming the zone.
	DateTimeUTC
	// MonthDayTime is a date in the current year and a time.
	MonthDayTime
	// MonthDay is a date in the current year, such as "January 2".
	MonthDay
	// MonthYear is a month, such as "January 2006".
	MonthYear
	// Month is the name of a month alone.
	Month
)

// layouts are Go time layouts per locale. Go spells month names in English
// only, so a translation adds its own names alongside its layouts.
var layouts = map[Locale]map[DateStyle]string{
	EnglishUS: {
		DateTime:     "Jan 2, 2006 15:04",
		DateTimeUTC:  "Jan 2, 2006 · 15:04 UTC",
		MonthDayTime: "Jan 2, 15:04",
		MonthDay:     "January 2",
		MonthYear:    "January 2006",
		Month:        "January",
	},
}

// Date formats a time in one of the locale's date styles. DateTimeUTC converts
// to UTC; the other styles show the time in the zone it carries.
func Date(loc Locale, t time.Time, style DateStyle) string {
	forLocale, ok := layouts[loc]
	if !ok {
		forLocale = layouts[EnglishUS]
	}
	if style == DateTimeUTC {
		t = t.UTC()
	}
	return t.Format(forLocale[style])
}
