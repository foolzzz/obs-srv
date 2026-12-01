package datefmt

import (
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	// Tuesday, 2026-12-01 15:04:05.678 at UTC+8.
	tue := time.Date(2026, 12, 1, 15, 4, 5, 678_000_000, time.FixedZone("x", 8*3600))
	// Sunday, 2023-01-01 00:30 UTC: ISO week 52 of 2022; locale week 1.
	sun := time.Date(2023, 1, 1, 0, 30, 0, 0, time.UTC)
	// Wednesday 2020-12-30 12:00 at UTC-5:30.
	wed := time.Date(2020, 12, 30, 12, 0, 0, 0, time.FixedZone("y", -(5*3600+30*60)))
	tests := []struct {
		name   string
		t      time.Time
		layout string
		want   string
	}{
		{"default date", tue, "YYYY-MM-DD", "2026-12-01"},
		{"default time", tue, "HH:mm", "15:04"},
		{"two-digit year", tue, "YY", "26"},
		{"quarter", tue, "[Q]Q", "Q4"},
		{"month names", tue, "M MM MMM MMMM", "12 12 Dec December"},
		{"day forms", tue, "D DD Do", "1 01 1st"},
		{"day of year", tue, "DDD DDDD", "335 335"},
		{"day of year padded", time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), "DDD DDDD", "5 005"},
		{"weekday forms", tue, "d dd ddd dddd", "2 Tu Tue Tuesday"},
		{"sunday weekday", sun, "d dd ddd dddd", "0 Su Sun Sunday"},
		{"hours 24", tue, "H HH k kk", "15 15 15 15"},
		{"hours 12", tue, "h hh A a", "3 03 PM pm"},
		{"midnight", time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC), "H h hh k kk A a", "0 12 12 24 24 AM am"},
		{"noon", time.Date(2026, 1, 1, 12, 5, 0, 0, time.UTC), "h A", "12 PM"},
		{"minutes and seconds", tue, "m mm s ss", "4 04 5 05"},
		{"fractions", tue, "S SS SSS", "6 67 678"},
		{"offset positive", tue, "Z ZZ", "+08:00 +0800"},
		{"offset negative with minutes", wed, "Z ZZ", "-05:30 -0530"},
		{"offset utc", sun, "Z", "+00:00"},
		{"unix seconds and millis", time.Unix(1_700_000_000, 5_000_000).UTC(), "X x", "1700000000 1700000000005"},
		{"iso week", sun, "GGGG-[W]WW W", "2022-W52 52"},
		{"iso week year boundary", wed, "GGGG-WW", "2020-53"},
		{"locale week", sun, "gggg-ww w", "2023-01 1"},
		{"locale week of a saturday that ends the old year", time.Date(2022, 12, 31, 0, 0, 0, 0, time.UTC), "gggg-ww", "2022-53"},
		{"locale week mid year", time.Date(2026, 7, 4, 0, 0, 0, 0, time.UTC), "gggg-ww", "2026-27"},
		{"bracket escapes", tue, "[Today is] dddd [YYYY]", "Today is Tuesday YYYY"},
		{"unclosed bracket is literal", tue, "[YYYY", "[2026"},
		{"separators and slashes", tue, "YYYY/MM/YYYY-MM-DD", "2026/12/2026-12-01"},
		{"non-token letters pass through", tue, "YYYY年MM月DD日 xyz", "2026年12月01日 1796108645678yz"},
		{"empty layout", tue, "", ""},
		{"ordinals", time.Date(2026, 3, 22, 0, 0, 0, 0, time.UTC), "Do", "22nd"},
		{"ordinal teens", time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC), "Do", "12th"},
		{"ordinal 23rd", time.Date(2026, 3, 23, 0, 0, 0, 0, time.UTC), "Do", "23rd"},
		{"ordinal 31st", time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC), "Do", "31st"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Format(tt.t, tt.layout); got != tt.want {
				t.Errorf("Format(%q) = %q, want %q", tt.layout, got, tt.want)
			}
		})
	}
}
