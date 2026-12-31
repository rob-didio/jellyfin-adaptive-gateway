package main

import (
	"log"
	"time"
)

// Once Infuse's read-ahead buffer is full, its regular requests cannot
// reveal spare bandwidth. Use the buffer to test one adjacent bitrate,
// never to manufacture a throughput sample or force a resolution change.
type bufferRecovery struct {
	since, last         time.Time
	baseline, startLead time.Duration
	pending, active     bool
	debt                time.Duration
	delivered           int
	settleDebt          time.Duration
	settled             int
}

func (b *bufferRecovery) resetWindow() {
	b.since, b.last, b.baseline = time.Time{}, time.Time{}, 0
}

func (c *controller) probeSafe(now time.Time, p pressure, lead time.Duration) bool {
	return !c.paused && !c.native && p.Time > 0 && now.Unix()-p.Time <= 10 &&
		p.Encoders <= 1 && (p.Speed == 0 || p.Speed >= 1.5) && !p.busy() && !c.serverLimited && p.Unpack == 0 && p.Subtitles == 0 &&
		!c.clock.steady.IsZero() && now.Sub(c.clock.steady) >= 45*time.Second &&
		lead >= max(65*time.Second, c.requiredLead(now, p)+15*time.Second)
}

// Require multiple matching progress reports and a stable high-water mark.
// A fresh negative refill or a failed prior attempt takes precedence.
func (c *controller) tryBuffered(n int, now time.Time, duration, interval time.Duration, up, audio int, stats refillStats, allow bool) bool {
	b := &c.recovery
	if c.disableProbes || up <= c.rate || c.tier(up) != c.tier(c.rate) ||
		c.trialFrom != 0 || b.active || b.pending || c.slow > 1 || c.blockedProbe > 0 && up >= c.blockedProbe ||
		now.Before(c.nextProbe) || now.Before(c.retryAfter) || now.Before(c.holdTopUntil) ||
		now.Sub(c.switched) < 90*time.Second || interval < duration*3/4 || interval > duration*6/5 ||
		(stats.count > 0 && min(stats.bps, stats.last) < (up+audio)*14/10) {
		b.resetWindow()
		return false
	}
	lead := c.lead(n, now, duration)
	if lead < 65*time.Second || c.paused || c.native {
		b.resetWindow()
		return false
	}
	if b.since.IsZero() || now.Sub(b.last) > 2*duration || lead+duration < b.baseline {
		b.since, b.baseline = now, lead
	}
	b.last = now
	b.baseline = max(lead, b.baseline)
	// A load spike and the following ten-second settling period delay
	// preparation. They do not invalidate steady, well-buffered playback.
	if !allow || now.Sub(b.since) < 45*time.Second || c.slow != 0 || c.late != 0 || c.behind > 0 || interval > duration*11/10 ||
		!c.probeSafe(now, readPressure(now), lead) {
		return false
	}
	recent := c.media.stats(now, 2*time.Minute)
	if recent.count > 0 && min(recent.bps, recent.last) < (up+audio)*14/10 {
		return false
	}
	b.resetWindow()
	b.pending = true
	c.pending, c.trialPending, c.preparing = up, true, false
	log.Printf("buffer trial n=%d from=%d to=%d lead_ms=%d", n, c.rate, up, lead.Milliseconds())
	return true
}

func (c *controller) cancelProbe(now time.Time) {
	c.recovery = bufferRecovery{}
	c.pending, c.trialPending, c.preparing = 0, false, false
	c.nextProbe = now.Add(time.Minute)
}

// Only a full-buffer probe can defer a short slowdown. Missing or
// stale progress produces zero lead and keeps the normal rollback rules.
func (c *controller) trialHasReserve(n int, now time.Time, duration time.Duration) bool {
	return c.recovery.active && c.lead(n, now, duration) >= 60*time.Second
}

// Spend at most a third of the current lead above the 60s reserve.
// Stale progress returns zero lead, removing the extra allowance.
func probeLossLimit(lead, duration time.Duration) time.Duration {
	extra := max(0, lead-60*time.Second) / 3
	return 2*duration + min(2*duration, extra)
}

// Count actual delivery deficits, including server time, but exclude
// the one-off cost of switching encoders. Infuse can pace while full.
func (c *controller) probeLosing(n int, now time.Time, dt, duration, cadence time.Duration) bool {
	b := &c.recovery
	if !b.active {
		return false
	}

	if c.firstSegment || cadence <= 0 {
		cadence = dt
	}
	b.delivered++
	b.debt = max(0, b.debt+cadence-duration)
	lead := c.lead(n, now, duration)
	if lead > 0 && b.startLead == 0 {
		b.startLead = lead
	}
	// A paced player can settle at a slightly lower lead without ever
	// refilling the original deficit. Require twelve more steady segments
	// before accepting this, and never forgive debt in the safety checks.
	if b.debt <= duration || lead < 60*time.Second || b.debt > b.settleDebt+500*time.Millisecond {
		b.settled = 0
		b.settleDebt = b.debt
	} else {
		b.settled++
		b.settleDebt = min(b.settleDebt, b.debt)
	}
	// Either signal can end the trial. A stale playhead must never hide
	// accumulating delivery debt, even when the encoder itself is fast.
	limit := probeLossLimit(lead, duration)
	return b.debt >= limit || lead > 0 && (lead < 40*time.Second || b.startLead-lead >= limit)
}
