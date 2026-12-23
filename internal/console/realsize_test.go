// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import "testing"

func TestTheLineUnderADaysChart(t *testing.T) {
	recorded := day{Kind: "recorded", PeakW: 24_000}
	other := day{Kind: "typical", PeakW: 900}
	sun := day{Kind: "recorded", PeakW: 116_200_000}
	mine := day{Kind: "recorded", Use: _savedUse, PeakW: 24_000}
	mySun := day{Kind: "recorded", Region: _savedRegion, PeakW: 10_000}
	for _, tt := range []struct {
		name   string
		d      day
		shownW float64
		solar  bool
		want   string
	}{
		{"a recorded day made smaller", recorded, 3500, false,
			"The recorded site peaks at 24 kW. This site's chargers peak at 3.5 kW, so the day is shown 6.9 times smaller. Only the size is changed."},
		{"a recorded day at its real size", recorded, 24_000, false,
			"The recorded site peaks at 24 kW, the same as this site. Shown at its real size."},
		{"5% apart is the same size", recorded, 25_200, false,
			"The recorded site peaks at 24 kW, the same as this site. Shown at its real size."},
		{"6% apart is not", recorded, 25_500, false,
			"The recorded site peaks at 24 kW. This site's chargers peak at 25.5 kW, so the day is shown 1.1 times larger. Only the size is changed."},
		{"no .0 at the end", recorded, 12_000, false,
			"The recorded site peaks at 24 kW. This site's chargers peak at 12 kW, so the day is shown 2 times smaller. Only the size is changed."},
		{"a day of another kind made larger", other, 10_000, true,
			"The source's peak is 0.9 kW. This site has 10 kW of solar, so the day is shown 11 times larger. Only the size is changed."},
		{"a whole number from 10", recorded, 1_500, false,
			"The recorded site peaks at 24 kW. This site's chargers peak at 1.5 kW, so the day is shown 16 times smaller. Only the size is changed."},
		{"from 100 times, smaller", sun, 10_000, true,
			"The recorded site peaks at 116.2 MW. This site has 10 kW of solar, so the day is shown at that size. Only the size is changed."},
		{"from 100 times, larger", other, 120_000, true,
			"The source's peak is 0.9 kW. This site has 120 kW of solar, so the day is shown at that size. Only the size is changed."},
		{"just under 100 times", day{Kind: "recorded", PeakW: 99_000}, 1000, false,
			"The recorded site peaks at 99 kW. This site's chargers peak at 1 kW, so the day is shown 99 times smaller. Only the size is changed."},
		{"the person's own charger file", mine, 24_000, false, "Your file. Shown at its real size."},
		{"their file after the charger peak changed", mine, 36_000, false,
			"Your file was saved at a 24 kW charger peak. This site's chargers peak at 36 kW, so the day is shown 1.5 times larger. Only the size is changed."},
		{"their own solar file", mySun, 10_000, true, "Your file. Shown at its real size."},
		{"their solar file after the solar size changed", mySun, 5_000, true,
			"Your file was saved at 10 kW of solar. This site has 5 kW of solar, so the day is shown 2 times smaller. Only the size is changed."},
		{"a day with no peak", day{Kind: "recorded"}, 3500, false, ""},
		{"a site with no size", recorded, 0, false, ""},
	} {
		if got := realSize(tt.d, tt.shownW, tt.solar); got != tt.want {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}

	// The last line of Results and of Compare keeps its short form.
	if got, want := shortSize(recorded, 3500), "Recorded peak 24 kW, shown at 3.5 kW."; got != want {
		t.Errorf("the short form: %q, want %q", got, want)
	}
	if got, want := shortSize(recorded, 24_000), "Recorded peak 24 kW, shown at its real size."; got != want {
		t.Errorf("the short form at the real size: %q, want %q", got, want)
	}
}
