// Package datefmt formats times with moment.js format tokens, the syntax
// Obsidian uses for date formats in templates and daily notes. Names are
// English.
package datefmt

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// tokens lists every supported token, longest first within a shared prefix so
// a greedy scan picks the right one.
var tokens = []string{
	"YYYY", "YY", "Q", "MMMM", "MMM", "MM", "M",
	"DDDD", "DDD", "DD", "Do", "D",
	"dddd", "ddd", "dd", "d",
	"HH", "H", "hh", "h", "kk", "k", "mm", "m", "ss", "s",
	"SSSSSSSSS", "SSSSSSSS", "SSSSSSS", "SSSSSS", "SSSSS", "SSSS", "SSS", "SS", "S",
	"A", "a", "ZZ", "Z", "X", "x",
	"WW", "W", "ww", "w", "gggg", "GGGG",
}

// Format renders t according to layout. Text inside [square brackets] is
// copied literally; characters that are not tokens are copied as they are.
func Format(t time.Time, layout string) string {
	var b strings.Builder
	for i := 0; i < len(layout); {
		if layout[i] == '[' {
			if end := strings.IndexByte(layout[i+1:], ']'); end >= 0 {
				b.WriteString(layout[i+1 : i+1+end])
				i += end + 2
				continue
			}
		}
		matched := false
		for _, tok := range tokens {
			if strings.HasPrefix(layout[i:], tok) {
				b.WriteString(render(t, tok))
				i += len(tok)
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(layout[i])
			i++
		}
	}
	return b.String()
}

func pad(n, width int) string { return fmt.Sprintf("%0*d", width, n) }

func render(t time.Time, tok string) string {
	switch tok {
	case "YYYY":
		return pad(t.Year(), 4)
	case "YY":
		return pad(t.Year()%100, 2)
	case "Q":
		return strconv.Itoa((int(t.Month())-1)/3 + 1)
	case "MMMM":
		return t.Month().String()
	case "MMM":
		return t.Month().String()[:3]
	case "MM":
		return pad(int(t.Month()), 2)
	case "M":
		return strconv.Itoa(int(t.Month()))
	case "DDDD":
		return pad(t.YearDay(), 3)
	case "DDD":
		return strconv.Itoa(t.YearDay())
	case "DD":
		return pad(t.Day(), 2)
	case "Do":
		return strconv.Itoa(t.Day()) + ordinal(t.Day())
	case "D":
		return strconv.Itoa(t.Day())
	case "dddd":
		return t.Weekday().String()
	case "ddd":
		return t.Weekday().String()[:3]
	case "dd":
		return t.Weekday().String()[:2]
	case "d":
		return strconv.Itoa(int(t.Weekday()))
	case "HH":
		return pad(t.Hour(), 2)
	case "H":
		return strconv.Itoa(t.Hour())
	case "hh":
		return pad(hour12(t), 2)
	case "h":
		return strconv.Itoa(hour12(t))
	case "kk":
		return pad(hour24(t), 2)
	case "k":
		return strconv.Itoa(hour24(t))
	case "mm":
		return pad(t.Minute(), 2)
	case "m":
		return strconv.Itoa(t.Minute())
	case "ss":
		return pad(t.Second(), 2)
	case "s":
		return strconv.Itoa(t.Second())
	case "A":
		if t.Hour() < 12 {
			return "AM"
		}
		return "PM"
	case "a":
		if t.Hour() < 12 {
			return "am"
		}
		return "pm"
	case "Z", "ZZ":
		_, off := t.Zone()
		sign := '+'
		if off < 0 {
			sign, off = '-', -off
		}
		h, m := off/3600, off%3600/60
		if tok == "Z" {
			return fmt.Sprintf("%c%02d:%02d", sign, h, m)
		}
		return fmt.Sprintf("%c%02d%02d", sign, h, m)
	case "X":
		return strconv.FormatInt(t.Unix(), 10)
	case "x":
		return strconv.FormatInt(t.UnixMilli(), 10)
	case "W", "WW":
		_, w := t.ISOWeek()
		if tok == "WW" {
			return pad(w, 2)
		}
		return strconv.Itoa(w)
	case "GGGG":
		y, _ := t.ISOWeek()
		return pad(y, 4)
	case "w", "ww":
		_, w := localeWeek(t)
		if tok == "ww" {
			return pad(w, 2)
		}
		return strconv.Itoa(w)
	case "gggg":
		y, _ := localeWeek(t)
		return pad(y, 4)
	}
	if tok[0] == 'S' { // fractional seconds, truncated to len(tok) digits
		return fmt.Sprintf("%09d", t.Nanosecond())[:len(tok)]
	}
	return tok
}

func hour12(t time.Time) int {
	if h := t.Hour() % 12; h != 0 {
		return h
	}
	return 12
}

func hour24(t time.Time) int {
	if h := t.Hour(); h != 0 {
		return h
	}
	return 24
}

func ordinal(n int) string {
	if n%100 >= 11 && n%100 <= 13 {
		return "th"
	}
	switch n % 10 {
	case 1:
		return "st"
	case 2:
		return "nd"
	case 3:
		return "rd"
	}
	return "th"
}

// localeWeek returns the week-year and week number under the English locale
// rules: weeks start on Sunday and week 1 is the week containing January 1.
// The week belongs to the year of its Saturday.
func localeWeek(t time.Time) (year, week int) {
	sat := t.AddDate(0, 0, 6-int(t.Weekday()))
	return sat.Year(), (sat.YearDay()-1)/7 + 1
}
