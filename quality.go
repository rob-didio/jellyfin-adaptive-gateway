package main

import (
	"net/url"
	"strconv"
	"time"
)

// Descending ladder for the selected ceiling. Include the cold start
// even on smaller presets where half the ceiling is below 2.5 Mbps.
func rates(top int) []int {
	steps := rateSteps(top)
	out := []int{top}
	for _, r := range []int{16000000, 12000000, 8500000, 6500000, 5000000} {
		if r < top*9/10 {
			out = append(out, r)
		}
	}
	if top > 2500000 && steps[1] < 2500000 {
		out = append(out, 2500000)
	}
	out = append(out, steps[1])
	if steps[1] > 2500000 {
		out = append(out, 2500000)
	}
	return append(out, steps[2])
}

func bestWithin(top, budget int) int {
	for _, r := range rates(top) {
		if r <= budget {
			return r
		}
	}
	return rateSteps(top)[2]
}

// Within 720p, require eight real refill samples and at least 24s
// worth of nominal video bytes. HD and startup still need 12 / 15 MB.
func (r refillStats) qualifies(rate int) bool {
	if rate >= 6500000 {
		return r.count >= 12 && r.size >= 15000000
	}
	return r.count >= 8 && r.size >= int64(max(4000000, min(15000000, rate*3)))
}

// Record only a rapid refill. A roughly three-second request cadence
// remains paced even when Jellyfin spent part of it preparing the segment.
// Slow deliveries are tracked separately by the downshift rules.
func (c *controller) refill(now time.Time, sample int, size int64, dt, cadence, duration time.Duration) refillStats {
	if dt < duration*3/4 && cadence < duration*3/4 {
		s := linkSample{now, sample, size}
		c.media.add(s)
		c.samples.add(s)
	}
	return c.samples.stats(now, 90*time.Second)
}

func (c *controller) upgradeTarget(r refillStats, audio int) int {
	if !r.qualifies(c.rate) || c.rate >= c.top {
		return c.rate
	}
	budget := min(r.bps, r.last)*10/14 - audio
	next := higherRate(c.top, c.rate)
	if next <= budget && c.tier(next) == c.tier(c.rate) {
		return next
	}
	return c.rate
}

// Some Jellyfin encodes drop below 1080p around 6 Mbps. Keep the
// same 720p frame size for bitrate drops whenever the encoder can keep up.
func (c *controller) tier(rate int) int {
	if rate >= 6500000 {
		return 1080
	}
	if rate <= 1250000 && !c.keep720 {
		return 540
	}
	return 720
}

// The same low rate can be a 540p cold start or a 720p continuation.
// Keep the segment cache separate for the latter.
func (c *controller) segmentBounds(q url.Values, key string, rate int) string {
	c.Lock()
	continuation := key != "" && c.key == key && c.keep720 && !c.native && rate <= 1250000
	c.Unlock()
	if continuation {
		set(q, "VideoBitrate", strconv.Itoa(rate))
		limitDimensions(q, 1280, 720)
		return "-720"
	}
	setSegmentRate(q, rate)
	return ""
}
