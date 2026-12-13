package report

import (
	"errors"
	"time"
)

// NightLevelMW is the level a run's GPUs were held down to in its night: the
// lowest mean enforced limit of the GPUs at any good reading whose time of
// day at the site is from fromHour or later, or before toHour, such as 20
// and 5. It is rounded down to a multiple of 10 W, and is what the demo
// holds every GPU at in its comparison run.
func NightLevelMW(run *Run, zone *time.Location, fromHour, toHour int) (int64, error) {
	gpus := samplesByGPU(run)
	lowest := int64(-1)
	for _, p := range newTimeline(run) {
		hour := p.site.In(zone).Hour()
		in := hour >= fromHour && hour < toHour
		if fromHour > toHour {
			// The night runs over midnight.
			in = hour >= fromHour || hour < toHour
		}
		if !in {
			continue
		}
		var sum, n int64
		for _, samples := range gpus {
			if sm := sampleAt(samples, p.r.RecordedAt); sm != nil {
				sum += sm.EnforcedLimitMW
				n++
			}
		}
		if n == 0 {
			continue
		}
		if mean := sum / n; lowest < 0 || mean < lowest {
			lowest = mean
		}
	}
	if lowest < 0 {
		return 0, errors.New("the run has no reading with GPU samples in the night")
	}
	return lowest / 10_000 * 10_000, nil
}
