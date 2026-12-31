package main

import "time"

// A single fast response need not cancel a developing slowdown. Measure
// time lost across up to five complete request intervals, including work
// done by the server, separately from the bandwidth used for upgrades.
type drainInterval struct {
	elapsed time.Duration
	bytes   int64
}
type drainWindow struct {
	recent [5]drainInterval
	count  int
}
type drainTrend struct {
	losing           bool
	deficit, average time.Duration
	bps              int
}

func (w *drainWindow) observe(elapsed, duration time.Duration, size int64) drainTrend {
	// A very long gap is ambiguous. The severe-stall guard still sees
	// the individual transfers, but a single pause won't bias the window.
	if elapsed <= 0 || elapsed > duration*2 {
		*w = drainWindow{}
		return drainTrend{}
	}
	copy(w.recent[1:], w.recent[:len(w.recent)-1])
	w.recent[0] = drainInterval{elapsed, size}
	w.count = min(w.count+1, len(w.recent))
	var total time.Duration
	var bytes int64
	late := 0
	for i, v := range w.recent[:w.count] {
		total += v.elapsed
		bytes += v.bytes
		if v.elapsed > duration*11/10 {
			late++
		}
		count := time.Duration(i + 1)
		deficit := total - duration*count
		if i >= 2 && late >= 2 && deficit >= duration*4/5 && elapsed >= duration {
			return drainTrend{true, deficit, total / count, int(float64(bytes) * 8 / total.Seconds())}
		}
	}
	return drainTrend{}
}

func drainRate(top, current, bps, audio int) int {
	// A sustained 3 Mbps path can carry a 2.5 Mbps picture with AAC.
	// Keep the larger safety margin for severe losses and HD changes.
	if current == 3500000 && rateSteps(top)[1] == 3500000 && bps >= (2500000+audio)*107/100 {
		return 2500000
	}
	return lowerRate(top, current, bps, audio)
}

func (c *controller) resetAfterDrop(now time.Time) {
	if c.probedRate != 0 && c.rate < c.probedRate {
		c.blockedProbe = c.probedRate
		c.nextProbe = now.Add(memoryWindow)
	}
	if until := now.Add(2 * time.Minute); c.nextProbe.Before(until) {
		c.nextProbe = until
	}
	c.probedRate = 0
	c.recovery = bufferRecovery{}
	c.switched = now
	c.slow, c.late, c.behind = 0, 0, 0
	c.trialFrom, c.trialSlow, c.trialPending = 0, 0, false
	c.samples = nil
	c.drain = drainWindow{}
}
