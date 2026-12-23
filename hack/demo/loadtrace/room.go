// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
)

// roomFleet is the site and the fleet the command "room" works with: a
// limit, what the servers draw for everything that is not a GPU, and
// GPUs that each accept a limit from minW to maxW.
type roomFleet struct {
	limitW, baseW float64
	gpus          int
	minW, maxW    float64
}

func (f roomFleet) check() error {
	switch {
	case f.limitW <= 0:
		return errors.New("-limit-w: the site's limit in watts is required")
	case f.baseW < 0:
		return errors.New("-base-w: must not be negative")
	case f.gpus <= 0:
		return errors.New("-gpus: the number of GPUs is required")
	case f.minW <= 0 || f.maxW < f.minW:
		return errors.New("-min-w and -max-w: the lowest and the highest limit of a GPU are required, the lowest first")
	}
	return nil
}

// lowestW and fullW are what the servers and their GPUs draw together
// with every GPU at its lowest limit, and at its highest.
func (f roomFleet) lowestW() float64 { return f.baseW + float64(f.gpus)*f.minW }
func (f roomFleet) fullW() float64   { return f.baseW + float64(f.gpus)*f.maxW }

// roomResult is what the recording leaves for a fleet on a limit.
type roomResult struct {
	// readings is every reading of the source, with no day left out, and
	// hours the time they cover.
	readings int
	hours    float64
	// overFullHours is the time the load and the fleet at full power are
	// together above the limit, and overLowestHours the same with the
	// fleet at its lowest.
	overFullHours, overLowestHours float64
	// share is the energy the GPUs can take as a share of full power.
	share float64
	// capW is the fixed cap for each GPU that fits at the recorded peak,
	// in whole watts, and capShare its share of full power. fits is false
	// when not even the lowest limit fits there.
	capW, capShare float64
	fits           bool
}

// room works out what every reading of the recording leaves for the
// fleet. A reading's room for the GPUs is the limit less the load less
// the base, never under what the GPUs draw at their lowest and never over
// what they draw at full power.
func (r *recording) room(f roomFleet) roomResult {
	var res roomResult
	step := float64(r.stepSeconds) / 3600
	gpuLowW, gpuFullW := float64(f.gpus)*f.minW, float64(f.gpus)*f.maxW
	var taken float64
	for _, d := range r.days {
		for _, w := range d.watts {
			res.readings++
			if w+f.fullW() > f.limitW {
				res.overFullHours += step
			}
			if w+f.lowestW() > f.limitW {
				res.overLowestHours += step
			}
			taken += min(max(f.limitW-w-f.baseW, gpuLowW), gpuFullW)
		}
	}
	res.hours = float64(res.readings) * step
	if res.readings > 0 {
		res.share = taken / (float64(res.readings) * gpuFullW)
	}
	each := math.Floor((f.limitW-r.peakW-f.baseW)/float64(f.gpus) + 1e-9)
	if each >= f.minW {
		res.capW, res.fits = min(each, f.maxW), true
		res.capShare = res.capW / f.maxW
	}
	return res
}

// printRoom prints the command's lines.
func (r *recording) printRoom(out io.Writer, f roomFleet) error {
	if err := f.check(); err != nil {
		return err
	}
	res := r.room(f)
	hours := func(h float64) string { return strconv.FormatFloat(math.Round(h*10)/10, 'f', -1, 64) }
	var err error
	p := func(format string, args ...any) {
		if err == nil {
			_, err = fmt.Fprintf(out, format, args...)
		}
	}
	p("%s: %s hours with a reading, one every %s, on a limit of %s W with %d GPUs of %s to %s W and %s W of servers\n",
		r.file, hours(res.hours), stepText(r.stepSeconds), wattsText(f.limitW), f.gpus, wattsText(f.minW), wattsText(f.maxW), wattsText(f.baseW))
	p("above the limit with the fleet at full power, %s W: %s hours\n", wattsText(f.fullW()), hours(res.overFullHours))
	p("above the limit with the fleet at its lowest, %s W: %s hours\n", wattsText(f.lowestW()), hours(res.overLowestHours))
	p("energy the GPUs can take: %.1f%% of full power\n", res.share*100)
	if res.fits {
		p("fixed cap that fits at the recorded peak of %s W: %s W for each GPU, %.0f%% of full power\n", wattsText(r.peakW), wattsText(res.capW), res.capShare*100)
	} else {
		p("no fixed cap fits at the recorded peak of %s W: the GPUs at their lowest are above the limit there\n", wattsText(r.peakW))
	}
	return err
}
