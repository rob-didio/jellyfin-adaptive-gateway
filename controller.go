package main

import (
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Estimate delivered throughput from response headers to the next sequential
// request. A fast write to the local Tailscale proxy is not a network sample.
// Exclude encoder startup, seeks, parallel fetches, retries and long pauses.
type delivery struct {
	n     int
	ready time.Time
	bytes int64
}
type flow struct {
	// Status follows completed upstream media, independently of the bitrate
	// controller's request and playback-report timestamps.
	mediaAt                  time.Time
	stopped                  bool
	recovery                 bufferRecovery
	blockedProbe, probedRate int
	key                      string
	top, rate                int
	last                     delivery
	lastRequested            int
	slow                     int
	samples                  measurements
	keep720                  bool
	switched                 time.Time
	native                   bool
	requested                time.Time
	late                     int
	behind                   time.Duration
	serverLimited            bool
	clearSince               time.Time
	transport                transportState
	pending                  int
	preparing                bool
	clock                    playClock
	trialFrom, trialSlow     int
	trialPending             bool
	timeline                 time.Duration
	restartAt, preparedAt    time.Time
	lastDecision             time.Time
	drain                    drainWindow
	paused                   bool
	firstSegment             bool
	warm                     *preparation
	generation               uint64
}
type controller struct {
	coldLimit     int
	disableProbes bool
	nextProbe     time.Time
	sync.Mutex
	flow
	linkMemory
	avcSession string
	avcItem    string
	playlist   playlistTransfer
	lastSplice splice
	restarts   [4]restartSample
}

// Infuse may pass a list of acceptable codecs. Use the actual representation
// in Jellyfin's master for this item and session instead of guessing from it.
func (c *controller) rememberMaster(r *http.Request, body []byte) {
	id := value(r.URL.Query(), "PlaySessionId")
	if id == "" || len(id) > 128 {
		return
	}
	item := strings.ReplaceAll(strings.ToLower(path.Dir(r.URL.Path)), "-", "")
	count := 0
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			continue
		}
		if !strings.Contains(strings.ToLower(line), `codecs="avc1.`) {
			count = 0
			break
		}
		count++
	}
	c.Lock()
	defer c.Unlock()
	c.avcItem, c.avcSession = "", ""
	if count == 3 {
		c.avcItem, c.avcSession = item, id
	}
	log.Printf("master confirmed avc=%v", count == 3)
}

func (c *controller) streamKey(r *http.Request, q url.Values) (string, int) {
	key, n := segmentKey(r, q)
	if key != "" || strings.EqualFold(value(q, "VideoCodec"), "h264") {
		return key, n
	}
	c.Lock()
	ok := c.avcSession != "" && c.avcSession == value(q, "PlaySessionId") && strings.HasPrefix(strings.ReplaceAll(strings.ToLower(r.URL.Path), "-", ""), c.avcItem+"/hls")
	c.Unlock()
	if !ok {
		return "", 0
	}
	// Use this value for classification only. Keep Jellyfin's original URL.
	checked := r.URL.Query()
	set(checked, "VideoCodec", "h264")
	return segmentKey(r, checked)
}

func rateSteps(top int) [3]int {
	return [3]int{top, min(top/2, 3500000), min(top/4, 1250000)}
}

// Some Jellyfin 1080p AVC encodes scale down around 6 Mbps.
// Leave headroom for audio and peaks. A large loss can skip several steps.
func lowerRate(top, current, sample, audio int) int {
	steps := rateSteps(top)
	budget := sample*4/5 - audio
	for _, next := range rates(top) {
		if next < current && next >= 6500000 && next <= budget {
			return next
		}
	}
	// A modest dip need not change dimensions if the HD floor still fits.
	if current > 6500000 && sample >= (6500000+audio)*115/100 {
		return 6500000
	}
	if current > 5000000 && budget >= 5000000 {
		return 5000000
	}
	if current > steps[1] && sample > (steps[1]+audio)*12/10 {
		return steps[1]
	}
	if steps[1] > 2500000 && current > 2500000 && budget >= 2500000 {
		return 2500000
	}
	return steps[2]
}

func higherRate(top, current int) int {
	next := top
	for _, r := range rates(top) {
		if r <= current {
			break
		}
		next = r
	}
	return next
}

func (c *controller) start(key string, top, audio int, now time.Time) {
	p := readPressure(now)
	rate := c.startRate(top, audio, c.playlistSpeed(key, now), p, now)
	c.flow = flow{generation: c.generation + 1, key: key, top: top, rate: rate, lastRequested: -1, serverLimited: p.busy(), switched: now}
	// A low bandwidth estimate alone need not force a different frame
	// size. Reserve the 540p cap for a low preset or a struggling server.
	c.keep720 = p.startingRate(top) > 1250000
	if rate == top {
		c.switched = time.Time{}
	}
	log.Printf("stream ceiling=%d starting=%d busy=%v tier=%d", top, rate, p.busy(), c.tier(rate))
}

func (c *controller) canRaise(now time.Time, up int) bool {
	if up <= c.rate || now.Before(c.retryAfter) || now.Before(c.holdTopUntil) && up > 3500000 {
		return false
	}
	p := readPressure(now)
	if p.busy() {
		c.clearSince = time.Time{}
		c.serverLimited = true
		return up <= p.startingRate(c.top)
	}
	if !c.serverLimited {
		return true
	}
	if c.clearSince.IsZero() {
		c.clearSince = now
	}
	if now.Sub(c.clearSince) < 10*time.Second {
		return false
	}
	c.serverLimited = false
	return true
}

func (c *controller) choose(key string, n, top, audio int, duration time.Duration, now time.Time) int {
	c.Lock()
	defer c.Unlock()
	if c.key != key {
		c.start(key, top, audio, now)
	}
	if top != c.top {
		c.native = true
	}
	if c.native {
		return top
	}
	if n == c.lastRequested {
		return c.rate
	}
	if n > 0 && c.lastRequested <= 0 && c.lastSplice.id > 0 {
		item, _, _ := strings.Cut(key, "|")
		if item == c.lastSplice.item && now.Sub(c.lastSplice.at) < memoryWindow {
			log.Printf("resume splice=%d n=%d distance=%d", c.lastSplice.id, n, n-c.lastSplice.n)
		}
	}
	previous := c.lastRequested
	consecutive := n == c.lastRequested+1 && c.lastRequested >= 0
	// Time startup, seeks and encoder changes separately from media
	// delivery. Include any head start given to a committed prefetch.
	before, prepared := c.rate, c.preparedAt
	measuredPreparation := false
	c.preparedAt, c.restartAt = time.Time{}, time.Time{}
	defer func() {
		c.firstSegment = !consecutive || before != c.rate
		if c.firstSegment {
			c.drain = drainWindow{}
			c.recovery.resetWindow()
			if measuredPreparation {
				return
			}
			c.restartAt = now
			if consecutive && !prepared.IsZero() {
				c.restartAt = prepared
			}
		}
	}()
	started := c.requested
	c.requested = now
	c.lastRequested = n
	prev := c.last
	c.last = delivery{}
	dt := now.Sub(prev.ready)
	if !consecutive {
		// A jump from segment zero to the resume position is part of
		// startup. Small gaps/retries do not prove the user sought.
		if previous > 0 && (n > previous+3 || n < previous-3) && c.trialFrom == 0 {
			p := readPressure(now)
			if _, ok := c.media.capacity(now, memoryWindow); ok && !p.busy() && !now.Before(c.retryAfter) {
				next := c.startRate(top, audio, 0, p, now)
				if next > c.rate && c.canRaise(now, next) {
					log.Printf("adapt n=%d from=%d to=%d reason=seek", n, c.rate, next)
					c.rate, c.switched, c.keep720 = next, now, true
				}
			}
		}
		c.slow, c.late, c.behind, c.timeline = 0, 0, 0, 0
		c.preparing = false
		c.generation++
		c.recovery = bufferRecovery{}
		c.warm = nil
		c.samples = nil
		c.pending = 0
		c.transport = transportState{}
		c.clock = playClock{}
		c.trialFrom, c.trialSlow, c.trialPending = 0, 0, false
	}
	if c.warm != nil {
		select {
		case <-c.warm.done:
			if c.warm.ok {
				c.recordRestart(now, c.warm.elapsed)
				measuredPreparation = true
			} else if c.pending > c.rate {
				log.Printf("cancel n=%d reason=preparation-failed", n)
				if c.recovery.pending {
					c.blockedProbe = c.pending
					c.nextProbe = now.Add(memoryWindow)
					c.recovery = bufferRecovery{}
				}
				c.failed(now, c.pending, c.rate)
				c.pending, c.trialPending, c.samples = 0, false, nil
				c.preparing = false
				c.warm = nil
				return c.rate
			}
		default:
			// A downward change can remain urgent while a prefetch runs.
		}
		c.warm = nil
	}
	if c.recovery.pending && !measuredPreparation {
		log.Printf("cancel n=%d reason=buffer-trial-unprepared", n)
		c.cancelProbe(now)
		return c.rate
	}
	if c.pending != 0 && !c.preparing {
		// A launched prefetch already restarted Jellyfin. Only an
		// uncommitted upgrade can still be cancelled here.
		if c.pending > c.rate && (prev.ready.IsZero() || dt > duration*11/10 || !c.canRaise(now, c.pending) || c.lead(n, now, duration) < max(36*time.Second, c.requiredLead(now, readPressure(now)))) {
			log.Printf("cancel n=%d reason=unprepared", n)
			c.pending = 0
			c.trialPending = false
			return c.rate
		}
	}
	if c.pending != 0 {
		log.Printf("adapt n=%d from=%d to=%d reason=prepared tier=%d lead=%ds", n, c.rate, c.pending, c.tier(c.pending), int(c.lead(n, now, duration).Seconds()))
		c.preparing = false
		if c.trialPending {
			if c.recovery.pending {
				c.recovery = bufferRecovery{active: true, startLead: c.lead(n, now, duration)}
				c.probedRate = c.pending
				c.nextProbe = now.Add(2 * time.Minute)
			} else {
				// A real refill has provided new evidence.
				c.probedRate = 0
				if c.pending >= c.blockedProbe {
					c.blockedProbe = 0
				}
			}
			c.trialFrom, c.trialSlow, c.trialPending = c.rate, 0, false
		}
		c.rate, c.pending, c.switched = c.pending, 0, now
		c.slow, c.samples, c.late, c.behind = 0, nil, 0, 0
		if c.rate > 1250000 {
			c.keep720 = true
		}
		return c.rate
	}
	cadence := now.Sub(started)
	if !consecutive || prev.ready.IsZero() || prev.n+1 != n || started.IsZero() || dt < 0 || c.paused {
		c.drain = drainWindow{}
		c.slow, c.late, c.behind = 0, 0, 0
		return c.rate
	}
	// Charge the full request interval to the trial before the idle guard.
	if c.recovery.active && c.checkTrial(n, now, dt, duration, cadence) {
		return c.rate
	}
	// An idle client can leave a large gap while the buffer is full.
	// Never infer spare capacity or a failed trial from that gap alone.
	if dt > duration*5 || dt > duration*2 && c.lead(n, now, duration) >= 30*time.Second {
		c.drain = drainWindow{}
		c.slow, c.late, c.behind, c.trialSlow = 0, 0, 0, 0
		return c.rate
	}
	if !c.recovery.active && c.checkTrial(n, now, dt, duration, cadence) {
		return c.rate
	}
	// Account for a slow encoder even at 5 Mbps. Never count the first
	// encoder launch as a steady-state stall.
	upstream := prev.ready.Sub(started)
	if !c.firstSegment && c.rate >= 5000000 && upstream > duration && cadence > duration*11/10 && dt < duration {
		c.late++
	} else {
		c.late = 0
	}
	if !c.firstSegment && c.rate >= 5000000 && upstream > duration/2 && dt < duration {
		c.behind = max(0, c.behind+cadence-duration)
	} else {
		c.behind = 0
	}
	if !c.firstSegment && upstream > duration && dt < duration {
		log.Printf("encoder wait n=%d video=%d upstream_ms=%d", n, c.rate, upstream.Milliseconds())
	}
	if c.late >= 3 || c.behind >= 2*duration {
		if c.recovery.active {
			c.rollback(n, now)
			return c.rate
		}
		if c.canWait(n, now, duration, cadence) {
			return c.rate
		}
		old := c.rate
		c.rate = rateSteps(c.top)[1]
		c.serverLimited = true
		c.clearSince = time.Time{}
		c.holdTopUntil = now.Add(2 * time.Minute)
		c.resetAfterDrop(now)
		log.Printf("adapt n=%d from=%d to=%d reason=upstream", n, old, c.rate)
		return c.rate
	}
	if prev.bytes < 32*1024 || dt < 50*time.Millisecond {
		c.slow = 0
		c.drain = drainWindow{}
		return c.rate
	}
	sample := int(float64(prev.bytes) * 8 / dt.Seconds())
	if sample < 100000 || sample > 1000000000 {
		return c.rate
	}
	if audio <= 0 {
		audio = 256000
	}
	up := higherRate(c.top, c.rate)
	allowUp := c.trialFrom == 0 && c.canRaise(now, up)
	// The encoder wait for the first segment is unrelated to pacing.
	interval := cadence
	if c.firstSegment && upstream >= time.Second {
		interval = dt
	}
	stats := c.refill(now, sample, prev.bytes, dt, interval, duration)
	target := c.rate
	if interval <= duration*11/10 && dt <= duration*11/10 {
		target = c.upgradeTarget(stats, audio)
	}
	var required time.Duration
	if up > c.rate && (target > c.rate || now.Sub(c.lastDecision) >= 20*time.Second) {
		p := readPressure(now)
		required = c.requiredLead(now, p)
		paced := c.recovery.last.Sub(c.recovery.since)
		log.Printf("upgrade check n=%d lead_ms=%d need_ms=%d samples=%d bytes=%d refill_bps=%d last_bps=%d qualified=%v target=%d server_busy=%v eligible=%v read_Bps=%d read_iops=%d write_Bps=%d upstream_ms=%d cadence_ms=%d paced_ms=%d server_limited=%v cpu=%.1f speed=%.2f audio_bps=%d",
			n, c.lead(n, now, duration).Milliseconds(), required.Milliseconds(), stats.count, stats.size, stats.bps, stats.last,
			stats.qualifies(c.rate), target, p.busy(), allowUp, p.Reads, p.ReadOps, p.Writes, upstream.Milliseconds(), interval.Milliseconds(),
			paced.Milliseconds(), c.serverLimited, p.CPU, p.Speed, audio)
		c.lastDecision = now
	}
	if dt > duration*11/10 && sample < (c.rate+audio)*11/10 {
		c.slow++
	} else {
		c.slow = 0
	}
	old := c.rate
	trend := c.drain.observe(interval, duration, prev.bytes)
	if c.recovery.active && (trend.losing || c.slow >= 2) {
		// checkTrial already enforced the cumulative deficit, playhead
		// loss and stall limits. Do not drop on a short rolling window too.
		if c.trialHasReserve(n, now, duration) {
			lead := c.lead(n, now, duration)
			log.Printf("buffer trial continuing n=%d debt_ms=%d lead_ms=%d limit_ms=%d", n, c.recovery.debt.Milliseconds(),
				lead.Milliseconds(), probeLossLimit(lead, duration).Milliseconds())
			return old
		}
		c.rollback(n, now)
		return c.rate
	}
	if trend.losing || c.slow >= 2 || c.slow == 1 && dt >= 3*duration && old > 8500000 {
		next := lowerRate(c.top, old, sample, audio)
		if trend.losing {
			next = drainRate(c.top, old, trend.bps, audio)
			log.Printf("drain n=%d deficit_ms=%d delivered=%d lead_ms=%d target=%d audio_bps=%d", n, trend.deficit.Milliseconds(), trend.bps, c.lead(n, now, duration).Milliseconds(), next, audio)
		}
		if next >= old || c.canWait(n, now, duration, max(interval, trend.average)) {
			return old
		}
		c.failedRate, c.failedUntil, c.fallback = old, now.Add(memoryWindow), next
		c.media = nil
		// For a modest slowdown, prepare the following segment while the
		// current one is in transit. Never delay a large or urgent drop.
		if next >= 6500000 && dt < duration*3/2 && !readPressure(now).busy() {
			c.pending = next
			c.preparing = false
			return c.rate
		}
		c.rate = next
	} else if allowUp && target > old && now.Sub(c.switched) >= 5*time.Second {
		if c.serverLimited || now.Before(c.holdTopUntil) {
			target = min(target, 3500000)
		}
		if target > old && c.canRaise(now, target) && required > 0 && c.lead(n, now, duration) >= required {
			log.Printf("sustained n=%d from=%d to=%d lead=%ds", n, old, target, int(c.lead(n, now, duration).Seconds()))
			c.pending, c.preparing, c.trialPending = target, false, true
			return old
		}
	}
	if old == c.rate && target == old && !trend.losing && c.tryBuffered(n, now, duration, interval, up, audio, stats, allowUp) {
		return old
	}
	if old != c.rate {
		c.resetAfterDrop(now)
		log.Printf("adapt n=%d from=%d to=%d observed=%d", n, old, c.rate, sample)
	}
	return c.rate
}

func segmentKey(r *http.Request, q url.Values) (string, int) {
	id := value(q, "PlaySessionId")
	file := path.Base(r.URL.Path)
	if id == "" || len(id) > 128 || r.Method != "GET" || !strings.HasSuffix(file, ".ts") ||
		value(q, "LiveStreamId") != "" || !strings.EqualFold(value(q, "AllowVideoStreamCopy"), "false") ||
		!strings.EqualFold(value(q, "VideoCodec"), "h264") || (value(q, "SegmentLength") != "" && num(q, "SegmentLength") != 3) ||
		num(q, "VideoBitrate") <= 0 || num(q, "VideoBitrate") > 50000000 {
		return "", 0
	}
	if rng := r.Header.Get("Range"); rng != "" && rng != "bytes=0-" {
		return "", 0
	}
	n, err := strconv.Atoi(strings.TrimSuffix(file, ".ts"))
	if err != nil || n < 0 {
		return "", 0
	}
	return path.Dir(r.URL.Path) + "|" + id, n
}

func (c *controller) selectRate(r *http.Request, q url.Values) int {
	top := num(q, "VideoBitrate")
	key, n := c.streamKey(r, q)
	if key == "" {
		if strings.HasSuffix(r.URL.Path, ".ts") {
			log.Printf("pass-through segment h264=%v forced=%v whole=%v", strings.EqualFold(value(q, "VideoCodec"), "h264"), strings.EqualFold(value(q, "AllowVideoStreamCopy"), "false"), r.Header.Get("Range") == "" || r.Header.Get("Range") == "bytes=0-")
		}
		return top
	}
	if top < 2000000 {
		c.Lock()
		if c.key == key {
			c.native = true
		}
		c.Unlock()
		return top
	}
	if !c.awaitPreparation(r.Context(), key, n, top) {
		return top
	}
	return c.choose(key, n, top, num(q, "AudioBitrate"), 3*time.Second, time.Now())
}

func (c *controller) headers(r *http.Response, q url.Values) {
	key, n := c.streamKey(r.Request, q)
	if key == "" {
		return
	}
	c.Lock()
	defer c.Unlock()
	if c.key == key && !c.native && r.Body != nil && r.ContentLength != 0 {
		// Wrap the final body after TS alignment, including chunked segments.
		// A late response from an earlier stream must not revive its status.
		generation := c.generation
		defer func() {
			r.Body = &measuredBody{ReadCloser: r.Body, expected: r.ContentLength, done: func(size int64) {
				if size <= 0 {
					return
				}
				c.Lock()
				defer c.Unlock()
				if c.generation == generation && !c.stopped {
					c.mediaAt = time.Now()
				}
			}}
		}()
	}
	if c.key == key && n == c.lastRequested && r.ContentLength > 0 {
		now := time.Now()
		if !c.native && !c.restartAt.IsZero() {
			c.recordRestart(now, now.Sub(c.restartAt))
			c.restartAt = time.Time{}
		}
		c.last = delivery{n, now, r.ContentLength}
		// The segment whose headers just arrived has not reached the
		// phone. Recheck against the earlier timeline before advancing.
		lead := c.lead(n, now, 3*time.Second)
		c.timeline = 0
		if ticks := num(q, "runtimeTicks"); ticks > 0 && ticks < 1e13 {
			c.timeline = time.Duration(ticks) * 100
		}
		if !c.native && r.Body != nil && r.ContentLength%188 == 0 && r.Header.Get("Content-Encoding") == "" {
			c.alignTransport(r, key, n, num(q, "VideoBitrate"))
			// Starting a different bitrate can stop the current encoder.
			// Wait for the complete current segment to be available first.
			if c.pending != 0 && !c.preparing {
				p := readPressure(now)
				if c.recovery.pending && (!c.probeSafe(now, p, lead) || !c.canRaise(now, c.pending)) {
					c.cancelProbe(now)
					return
				}
				if c.pending > c.rate && (!c.canRaise(now, c.pending) || lead < c.commitLead(now, p)) {
					c.pending, c.trialPending = 0, false
					return
				}
				c.warm = prepareNext(r.Request, n, c.pending)
				c.preparing = c.warm != nil
				if c.preparing {
					c.preparedAt = now
				} else if c.recovery.pending {
					c.cancelProbe(now)
				} else if c.pending > c.rate && lead < 36*time.Second {
					c.pending, c.trialPending = 0, false
				}
			}
		}
	}
}
