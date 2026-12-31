package main

import (
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// Infuse requests a VOD media playlist before requesting the first .ts
// segment. Time through that next request, since writing to the loopback
// Tailscale proxy alone measures neither the tailnet nor the cellular link.
type playlistTransfer struct {
	item, session string
	ready         time.Time
	size          int64
}

type measuredBody struct {
	io.ReadCloser
	total, expected int64
	done            func(int64)
}

func (b *measuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.total += int64(n)
	if b.done != nil && (err == nil || err == io.EOF) &&
		(b.total == b.expected || b.expected < 0 && err == io.EOF) {
		b.done(b.total)
		b.done = nil
	}
	return n, err
}

func (c *controller) measurePlaylist(r *http.Response, q url.Values, now time.Time) {
	id := value(q, "PlaySessionId")
	if r.Request.Method != "GET" || r.StatusCode != http.StatusOK || r.Body == nil || r.Uncompressed ||
		id == "" || len(id) > 128 || value(q, "LiveStreamId") != "" || r.Request.Header.Get("Range") != "" {
		return
	}
	item := strings.ReplaceAll(strings.ToLower(path.Dir(r.Request.URL.Path)), "-", "")
	if !strings.HasPrefix(item, "/videos/") {
		return
	}
	r.Body = &measuredBody{ReadCloser: r.Body, expected: r.ContentLength, done: func(size int64) {
		c.Lock()
		defer c.Unlock()
		if now.After(c.playlist.ready) {
			c.playlist = playlistTransfer{item, id, now, size}
		}
	}}
}

// The playlist measures a single burst. Never let it overwrite delivered
// media history, which is private to this controller and outlives a session.
func (c *controller) playlistSpeed(key string, now time.Time) int {
	s := c.playlist
	dir, id, ok := strings.Cut(key, "|")
	dir = strings.ReplaceAll(strings.ToLower(dir), "-", "")
	if !ok || id != s.session || !strings.HasPrefix(dir, s.item+"/hls") {
		return 0
	}
	c.playlist = playlistTransfer{}
	elapsed := now.Sub(s.ready)
	if s.size < 128<<10 || s.size > 32<<20 || elapsed < 25*time.Millisecond || elapsed > 45*time.Second {
		return 0
	}
	sample := int(float64(s.size) * 8 / elapsed.Seconds())
	if sample <= 0 || sample > 1000000000 {
		return 0
	}
	log.Printf("startup playlist bytes=%d ms=%d estimated=%d", s.size, elapsed.Milliseconds(), sample)
	return sample
}

type linkSample struct {
	at   time.Time
	bps  int
	size int64
}
type measurements []linkSample

func (m *measurements) add(s linkSample) {
	if len(*m) >= 48 {
		*m = (*m)[1:]
	}
	*m = append(*m, s)
}

// A refill can finish in seconds. Require enough independent requests and
// bytes, rather than forcing the player to refill for a fixed duration.
func (m measurements) capacity(now time.Time, window time.Duration) (bps int, qualified bool) {
	r := m.stats(now, window)
	return r.bps, r.count >= 12 && r.size >= 15000000
}

type refillStats struct {
	bps, count, last int
	size             int64
}

func (m measurements) stats(now time.Time, window time.Duration) (r refillStats) {
	var rates []int
	for i := len(m) - 1; i >= 0; i-- {
		s := m[i]
		if age := now.Sub(s.at); age < 0 || age > window {
			continue
		}
		r.size += s.size
		if r.count == 0 {
			r.last = s.bps
		}
		r.count++
		rates = append(rates, s.bps)
		// Favor recent evidence on a restart. A single quick transfer
		// cannot lift the lower quintile above a string of slower ones.
		if window == memoryWindow && r.count <= 6 {
			rates = append(rates, s.bps)
		}
	}
	if r.count > 0 {
		slices.Sort(rates)
		r.bps = rates[len(rates)/5]
	}
	return r
}

const memoryWindow = 10 * time.Minute

// A failed trial should survive a playlist reload even when Infuse
// replaces the play session ID. A new preset still limits every decision.
type linkMemory struct {
	media                                 measurements
	retryAfter, holdTopUntil, failedUntil time.Time
	failedRate, fallback                  int
}

func (c *controller) failed(now time.Time, rate, fallback int) {
	c.failedRate, c.fallback = rate, fallback
	c.failedUntil = now.Add(memoryWindow)
	c.retryAfter = now.Add(3 * time.Minute)
	c.media = nil
}

func (c *controller) startRate(top, audio, playlist int, p pressure, now time.Time) int {
	speed, proven := c.media.capacity(now, memoryWindow)
	limit := p.startingRate(top)
	if !proven {
		cold := c.coldLimit
		if cold == 0 {
			cold = 2500000
		}
		limit = min(limit, cold)
	}
	if now.Before(c.holdTopUntil) {
		limit = min(limit, 3500000)
	}
	if now.Before(c.failedUntil) && (now.Before(c.retryAfter) || !proven) {
		limit = min(limit, c.fallback)
	}
	if playlist > 0 && (speed == 0 || playlist < speed) {
		speed = playlist
	}
	if audio <= 0 {
		audio = 256000
	}
	if speed > 0 {
		limit = min(limit, speed*10/14-audio)
	}
	rate := bestWithin(top, limit)
	log.Printf("startup effective=%d proven=%v failed=%d cooldown=%v budget=%d", speed, proven, c.failedRate, now.Before(c.retryAfter), limit)
	return rate
}
