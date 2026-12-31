package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// A full player buffer can make even fast connections request one segment
// per segment duration. Track actual playback progress independently.
type playClock struct {
	position   time.Duration
	at, steady time.Time
}

func (c *controller) progress(r *http.Request, now time.Time) {
	if r.Method != http.MethodPost || r.Body == nil || r.ContentLength <= 0 || r.ContentLength > 128<<10 || r.Header.Get("Content-Encoding") != "" {
		return
	}
	b, err := io.ReadAll(r.Body)
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(b))
	var p struct {
		ItemId, PlaySessionId string
		PositionTicks         *int64
		IsPaused              bool
	}
	if err != nil || json.Unmarshal(b, &p) != nil || p.PositionTicks == nil || *p.PositionTicks < 0 || *p.PositionTicks > 1e13 {
		return
	}
	c.Lock()
	defer c.Unlock()
	dir, id, ok := strings.Cut(c.key, "|")
	item := strings.ReplaceAll(strings.ToLower(p.ItemId), "-", "")
	if !ok || item == "" || !strings.HasPrefix(strings.ReplaceAll(strings.ToLower(dir), "-", ""), "/videos/"+item+"/hls") ||
		p.PlaySessionId != "" && p.PlaySessionId != id {
		return
	}
	if c.paused && !p.IsPaused {
		// Discard the interval straddling the pause, retaining the
		// requirement to validate the new rate after playback resumes.
		c.last = delivery{}
		c.recovery.resetWindow()
	}
	c.paused = p.IsPaused
	if p.IsPaused {
		c.recovery.resetWindow()
		c.recovery.delivered, c.recovery.debt, c.recovery.startLead, c.trialSlow = 0, 0, 0, 0
		c.recovery.settled, c.recovery.settleDebt = 0, 0
		c.drain = drainWindow{}
		c.clock = playClock{}
		return
	}
	pos := time.Duration(*p.PositionTicks) * 100
	gap := now.Sub(c.clock.at)
	advance := pos - c.clock.position
	if c.clock.at.IsZero() || gap > 22*time.Second || advance < gap*3/4 || advance > gap*5/4 {
		c.recovery.resetWindow()
		c.clock.steady = now
	}
	c.clock.position, c.clock.at = pos, now
}

// Only trust a recent moving playhead. The prior segment's start is a
// conservative lower bound on the downloaded position. Use Jellyfin's
// timeline when available so fractional segment lengths do not accumulate.
func (c *controller) lead(n int, now time.Time, duration time.Duration) time.Duration {
	age := now.Sub(c.clock.at)
	if age < 0 || age > 15*time.Second || c.clock.steady.IsZero() || now.Sub(c.clock.steady) < 12*time.Second || n < 1 || n > 1000000 {
		return 0
	}
	pos := c.timeline
	if pos <= 0 {
		pos = time.Duration(n-1) * duration
	}
	ahead := pos - c.clock.position - age
	if ahead < 0 || ahead > 150*time.Second {
		return 0
	}
	return ahead
}

type restartSample struct {
	at    time.Time
	delay time.Duration
}

// Ordinary sequential requests and sub-second cache hits cannot establish
// how quickly Jellyfin can start an encoder. Keep the last four launches.
func (c *controller) recordRestart(now time.Time, delay time.Duration) {
	if delay < time.Second {
		return
	}
	copy(c.restarts[1:], c.restarts[:len(c.restarts)-1])
	c.restarts[0] = restartSample{now, delay}
	log.Printf("encoder first_headers_ms=%d", delay.Milliseconds())
}

// Reserve time for a switch and a possible rollback plus two segments.
// A missing load sample or unknown encoder speed never lowers the old
// minimum. A measured slow launch can raise it even without telemetry.
func (c *controller) requiredLead(now time.Time, p pressure) time.Duration {
	var worst time.Duration
	for _, s := range c.restarts {
		if age := now.Sub(s.at); age >= 0 && age <= memoryWindow {
			worst = max(worst, s.delay)
		}
	}
	need := max(18*time.Second, 2*worst+6*time.Second)
	if worst == 0 || p.Time == 0 || p.Encoders != 1 || p.Speed < 1.25 || p.busy() {
		return max(36*time.Second, need)
	}
	if p.CPU >= 70 || p.Speed < 1.6 || p.Writes > 16<<20 || p.Unpack > 0 || p.Subtitles > 0 {
		need += 6 * time.Second
	}
	return need
}

// Give an armed upgrade four seconds of scheduling tolerance without
// crossing the hard minimum or relaxing stale/overloaded protection.
func (c *controller) commitLead(now time.Time, p pressure) time.Duration {
	need := c.requiredLead(now, p)
	if p.Time == 0 || p.Encoders != 1 || p.Speed < 1.25 || p.busy() || need >= 36*time.Second {
		return need
	}
	return max(18*time.Second, need-4*time.Second)
}

// Project ten more segments at the latest delivery pace and reserve 30 s
// for a restart. Unknown or stale progress never delays a necessary drop.
func (c *controller) canWait(n int, now time.Time, duration, elapsed time.Duration) bool {
	if elapsed <= 0 || elapsed > 5*duration {
		return false
	}
	return c.lead(n, now, duration) > 30*time.Second+10*max(0, elapsed-duration)
}

func (c *controller) checkTrial(n int, now time.Time, dt, duration, cadence time.Duration) bool {
	if c.trialFrom == 0 {
		return false
	}
	if dt > duration*11/10 {
		c.trialSlow++
	} else {
		c.trialSlow = 0
	}
	if c.probeLosing(n, now, dt, duration, cadence) || dt >= duration*2 ||
		c.trialSlow >= 2 && !c.trialHasReserve(n, now, duration) {
		c.rollback(n, now)
		return true
	}
	if now.Sub(c.switched) >= 30*time.Second && c.trialSlow == 0 {
		if c.recovery.active {
			unsettled := c.recovery.debt > duration && c.recovery.settled < 12
			if c.recovery.delivered < 12 || unsettled || cadence > duration*11/10 || !c.trialHasReserve(n, now, duration) {
				return false
			}
			log.Printf("buffer trial held n=%d video=%d lead_ms=%d", n, c.rate, c.lead(n, now, duration).Milliseconds())
			c.recovery = bufferRecovery{}
		} else {
			log.Printf("measured trial held n=%d video=%d", n, c.rate)
		}
		c.trialFrom = 0
	}
	return false
}

func (c *controller) rollback(n int, now time.Time) {
	if c.recovery.active {
		lead := c.lead(n, now, 3*time.Second)
		log.Printf("buffer trial failed n=%d delivered=%d debt_ms=%d lead_ms=%d start_ms=%d limit_ms=%d", n, c.recovery.delivered,
			c.recovery.debt.Milliseconds(), lead.Milliseconds(), c.recovery.startLead.Milliseconds(), probeLossLimit(lead, 3*time.Second).Milliseconds())
		c.nextProbe = now.Add(memoryWindow)
		c.blockedProbe = c.rate
	}
	log.Printf("adapt n=%d from=%d to=%d reason=trial-rollback", n, c.rate, c.trialFrom)
	c.failed(now, c.rate, c.trialFrom)
	c.rate = c.trialFrom
	c.resetAfterDrop(now)
}
