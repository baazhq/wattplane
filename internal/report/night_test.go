package report

import "testing"

func TestNightLevelIsTheLowestMeanLimitOfTheNight(t *testing.T) {
	// The hand-worked run's readings are at 18:00 to 23:00. Each GPU's
	// limit at each reading, in watts:
	//
	//	       18:00 19:00 20:00 21:00 22:00 23:00
	//	GPU-A   350   100   300   283   285   290
	//	GPU-B   350   100   100   100   100   100
	//	GPU-C   350   350     -     -     -     -
	//
	// 19:00 has the lowest mean, 183 W, but is before the night. GPU-C's agent
	// stops after 19:00; its last sample still counts at 20:00, the reading
	// 20 seconds later, and not after. So from 20:00 the means are 250,
	// 191.5, 192.5 and 195 W: the lowest, rounded down to 10 W, is 190 W.
	run := handWorked()
	limits := map[string][]int64{
		"GPU-A": {350, 100, 300, 283, 285, 290},
		"GPU-B": {350, 100, 100, 100, 100, 100},
		"GPU-C": {350, 350},
	}
	seen := map[string]int{}
	for i := range run.Samples {
		gpu := run.Samples[i].GPU
		run.Samples[i].EnforcedLimitMW = limits[gpu][seen[gpu]] * 1000
		seen[gpu]++
	}
	got, err := NightLevelMW(run, _zone, 20, 5)
	if err != nil || got != 190_000 {
		t.Errorf("got %d mW, %v; want 190000", got, err)
	}

	// A run that never reaches the night has no level.
	if _, err := NightLevelMW(run, _zone, 2, 5); err == nil {
		t.Error("a run with no reading in the night gave no error")
	}
}
