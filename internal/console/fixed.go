// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// A fixed cap: a replay that holds every GPU at one limit for the whole
// day (controller.hold_limit), so that it can be set beside a replay that
// follows the site.

// What a start with a fixed cap refuses. The %s of _fixedNoLimit is what
// the place calls its limit.
const (
	_fixedOrBudget = "A replay holds a fixed cap or follows an external cap, not both. Switch one off."
	_fixedNoLimit  = "No %s is stored, so there is nothing to measure a fixed cap against."
	_fixedNoRange  = "These GPUs accept no limit in common, so one fixed cap cannot be held on all of them."
)

// fixedForm is the Replay page's switch "Fixed cap" and its field as a
// form posted them.
type fixedForm struct {
	On    bool
	Watts string
}

// readFixedForm reads the fixed cap's fields of a posted form.
func readFixedForm(form url.Values) fixedForm {
	return fixedForm{On: form.Get("fixed") == _on, Watts: strings.TrimSpace(form.Get("fixed_w"))}
}

// cap returns the watts a run holds every GPU at, zero when the switch
// is off. st is the site and f the fleet the run starts on. What cannot
// be held is a startError, which the page shows.
func (ff fixedForm) cap(st siteSettings, f fleet) (int, error) {
	if !ff.On {
		return 0, nil
	}
	if st.Grid() && st.ConnectionLimitW <= 0 {
		return 0, &startError{fmt.Sprintf(_fixedNoLimit, st.Place.limitNoun)}
	}
	low, high, ok := f.commonRange()
	if !ok {
		return 0, &startError{_fixedNoRange}
	}
	w, err := strconv.Atoi(ff.Watts)
	if err != nil || w < low || w > high {
		return 0, &startError{fmt.Sprintf("The fixed cap must be a number of watts from %d to %d, the range every GPU here accepts.", low, high)}
	}
	return w, nil
}

// fixedRange is the line under the field: the range every GPU accepts
// and, on a site with a limit, the watts for each GPU that fit under it:
// the limit, less the charger peak on an EV charging site, less the
// servers' base power, shared among the GPUs and rounded down. It is one
// sum from the site's numbers, not a search. Empty with no GPU, and when
// the GPUs share no limit.
func fixedRange(st siteSettings, f fleet) string {
	low, high, ok := f.commonRange()
	if !ok {
		return ""
	}
	line := fmt.Sprintf("These GPUs accept %d to %d W.", low, high)
	if !st.Grid() || st.ConnectionLimitW <= 0 {
		return line
	}
	left, under := st.ConnectionLimitW, "under "+st.Place.limit
	if st.Place.Shared() {
		left -= st.OtherLoadPeakW
		under += " at charger peak"
	}
	fits := int(math.Floor((left - float64(f.BaseMW)/1000) / float64(f.GPUs)))
	if fits < low {
		return line + " No fixed cap fits " + under + "."
	}
	return fmt.Sprintf("%s %d W fits %s.", line, min(fits, high), under)
}

// fixedCap returns the watts a run held every GPU at, and whether it was
// started with a fixed cap: the controller.hold_limit its settings
// stored.
func fixedCap(run *inventoryv1.Run) (float64, bool) {
	for _, c := range run.GetSettingsDuring() {
		if c.GetKey() == _keyHoldLimit {
			w, err := strconv.ParseFloat(c.GetValue(), 64)
			return w, err == nil && w > 0
		}
	}
	return 0, false
}

// fixedTag is the tag of a fixed-cap replay, "Fixed cap 200 W". Empty
// for any other replay.
func fixedTag(run *inventoryv1.Run) string {
	if w, ok := fixedCap(run); ok {
		return "Fixed cap " + trim(w, 0) + " W"
	}
	return ""
}

// fixedDuring puts a fixed cap into the settings a run stores: the hold
// at its watts in place of the empty value, and idle GPUs keeping their
// limit, since a held limit is one limit on every GPU.
func fixedDuring(during []*inventoryv1.SettingChange, w int) {
	if w <= 0 {
		return
	}
	for _, c := range during {
		switch c.GetKey() {
		case _keyHoldLimit:
			c.Value = number(float64(w))
		case _keyIdleRelease:
			c.Value = _off
		}
	}
}
