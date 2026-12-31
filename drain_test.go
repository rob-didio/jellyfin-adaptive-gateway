package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// Reproduce the observed request/header timing at the first loss of
// buffer, using the one-second precision of the existing server log.
func TestCellularDrainReplay(t *testing.T) {
	t.Chdir(t.TempDir())
	base := time.Now()
	c := withMedia(base, 6000000) // Reproduce the original 3.5 Mbps start.
	for i, v := range []struct {
		request, ready int
		size           int64
	}{
		{25, 32, 1429552}, {33, 34, 1428612}, {34, 35, 1648948}, {36, 37, 1550060},
		{37, 38, 1533328}, {39, 40, 1474296}, {43, 43, 1308856}, {46, 47, 1635976},
		{50, 51, 1502684}, {55, 56, 1540472},
	} {
		n := 873 + i
		at := base.Add(time.Duration(v.request) * time.Second)
		got := c.choose("movie", n, 19616000, 256000, 3*time.Second, at)
		if n < 882 && got != 3500000 || n == 882 && got != 2500000 {
			t.Fatal(n, got)
		}
		c.last = delivery{n, base.Add(time.Duration(v.ready) * time.Second), v.size}
	}
	if c.tier(c.rate) != 720 || c.choose("retry", 0, 19616000, 256000, 3*time.Second, base.Add(time.Minute)) != 2500000 {
		t.Fatal("unsafe restart")
	}
}

func TestGradualLossAndJitter(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name  string
		waits []int
		lead  int
		want  int
	}{
		{"mixed", []int{3900, 3000, 3900, 3000, 3900}, 0, 2500000},
		{"enough lead", []int{3900, 3000, 3900, 3000, 3900}, 65, 3500000},
		{"jitter", []int{3900, 2200, 3700, 2450, 3300}, 0, 3500000},
		{"pause", []int{3000, 12000, 3000, 16000, 3000}, 0, 3500000},
		{"severe", []int{5500, 5500}, 0, 1250000},
	} {
		now := time.Now()
		c := withMedia(now, 6000000)
		c.choose("x", 100, 19616000, 256000, 3*time.Second, now)
		for i, ms := range tc.waits {
			c.last = delivery{100 + i, now.Add(750 * time.Millisecond), 1480000}
			now = now.Add(time.Duration(ms) * time.Millisecond)
			if tc.lead > 0 {
				buffered(c, 101+i, now)
			}
			c.choose("x", 101+i, 19616000, 256000, 3*time.Second, now)
		}
		if c.rate != tc.want {
			t.Fatal(tc.name, c.rate)
		}
	}
}

func TestPacedAfterRefill(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := withMedia(now, 15000000)
	c.flow = flow{key: "x", top: 19616000, rate: 3500000, lastRequested: 100, requested: now}
	c.samples = append(measurements{}, c.media...)
	for i, ms := range []int{3000, 3000, 3000, 12000, 16000, 30, 3000} {
		latency := 900 * time.Millisecond
		if ms == 30 {
			latency = 0
		}
		c.last = delivery{100 + i, now.Add(latency), 1460000}
		now = now.Add(time.Duration(ms) * time.Millisecond)
		c.choose("x", 101+i, 19616000, 256000, 3*time.Second, now)
		if len(c.samples) != 12 || len(c.media) != 12 || c.pending != 0 || c.rate != 3500000 {
			t.Fatal(i, len(c.samples), len(c.media), c.rate)
		}
	}
	buffered(c, 108, now)
	c.last = delivery{107, now.Add(900 * time.Millisecond), 1460000}
	c.choose("x", 108, 19616000, 256000, 3*time.Second, now.Add(3*time.Second))
	if c.pending != 5000000 {
		t.Fatal("fast refill lost")
	}
}

func TestMobileEvidence(t *testing.T) {
	now := time.Now()
	c := &controller{flow: flow{rate: 1250000, top: 19616000, keep720: true}}
	for i := 1; i <= 8; i++ {
		r := c.refill(now, 12000000, 540000, time.Second/3, time.Second, 3*time.Second)
		if (c.upgradeTarget(r, 256000) > 1250000) != (i == 8) {
			t.Fatal(i, r)
		}
	}
	c.keep720 = false
	if c.upgradeTarget(c.samples.stats(now, time.Minute), 256000) != 1250000 {
		t.Fatal("changed 540p mid-run")
	}
	if _, ok := c.media.capacity(now, memoryWindow); ok {
		t.Fatal("premature HD start")
	}
}

func TestPreparedSafety(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, state := range []string{"miss", "failed", "ok", "cold"} {
		now := time.Now()
		c := &controller{flow: flow{key: "x", top: 19616000, rate: 3500000, lastRequested: 10, pending: 5000000, trialPending: true, last: delivery{10, now, 1450000}, requested: now}}
		c.recordRestart(now, 6*time.Second)
		buffered(c, 11, now)
		if state != "cold" {
			c.clock.position += 35 * time.Second
		}
		if state == "failed" || state == "ok" {
			c.warm = &preparation{done: make(chan struct{}), ok: state == "ok", elapsed: 5 * time.Second}
			c.preparing = true
			close(c.warm.done)
			if !c.awaitPreparation(context.Background(), "x", 11, c.top) {
				t.Fatal(state)
			}
		}
		got := c.choose("x", 11, c.top, 256000, 3*time.Second, now.Add(time.Second))
		if (got == 5000000) != (state == "ok" || state == "cold") || c.pending != 0 {
			t.Fatal(state, got, c.pending)
		}
	}
	for _, tc := range []struct {
		code, size int
		complete   bool
	}{
		{200, 188, true}, {206, 188, true}, {206, 187, false}, {500, 188, false}, {200, 0, false},
	} {
		r := &http.Response{StatusCode: tc.code, ContentLength: 188, Header: http.Header{"Content-Range": {"bytes 0-187/188"}}, Body: io.NopCloser(bytes.NewReader(make([]byte, tc.size)))}
		if completeSegment(r) != tc.complete {
			t.Fatal(tc)
		}
	}
}

func TestLateTransportCommit(t *testing.T) {
	c := &controller{flow: flow{key: "a", lastRequested: 10}}
	packet := make([]byte, 188)
	copy(packet, []byte{0x47, 1, 2, 0x16})
	r := &http.Response{Body: io.NopCloser(bytes.NewReader(packet)), ContentLength: 188}
	c.alignTransport(r, "a", 10, 3500000)
	c.lastRequested = 11
	io.Copy(io.Discard, r.Body)
	if c.transport.n != 10 {
		t.Fatal("lost state on overlap")
	}
	packet[3] = 0x10
	r.Body = io.NopCloser(bytes.NewReader(packet))
	c.alignTransport(r, "a", 11, 2500000)
	b, _ := io.ReadAll(r.Body)
	if b[3] != 0x17 {
		t.Fatal("broken counter")
	}
}

func TestCommitMargin(t *testing.T) {
	now := time.Now()
	c := new(controller)
	c.recordRestart(now, 9*time.Second)
	p := healthy(now)
	if c.requiredLead(now, p) != 24*time.Second || c.commitLead(now, p) != 20*time.Second {
		t.Fatal("missing margin")
	}
	if c.commitLead(now, pressure{}) < 36*time.Second {
		t.Fatal("missing pressure")
	}
	p.CPU = 94
	if c.commitLead(now, p) < 36*time.Second {
		t.Fatal("busy server")
	}
}

func TestSevereEncoderDelayAtFiveMbps(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := &controller{flow: flow{key: "x", top: 19616000, rate: 5000000, lastRequested: 30, requested: now,
		last: delivery{30, now.Add(15 * time.Second), 1850000}}}
	if got := c.choose("x", 31, c.top, 256000, 3*time.Second, now.Add(16*time.Second)); got != 3500000 || !c.serverLimited {
		t.Fatal(got)
	}
}
func TestNoColdUpgradeBelowReserve(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := &controller{flow: flow{key: "/Videos/a/hls1/main|s", top: 19616000, rate: 3500000, lastRequested: 55, pending: 5000000, trialPending: true}}
	c.recordRestart(now, 5*time.Second)
	if err := os.WriteFile("pressure.json", []byte(fmt.Sprintf(`{"time":%d,"speed":2,"cpu":30,"encoders":1}`, now.Unix())), 0600); err != nil {
		t.Fatal(err)
	}
	buffered(c, 55, now)
	c.clock.position += 35 * time.Second
	r, _ := http.NewRequest("GET", "http://127.0.0.1:8096/Videos/a/hls1/main/55.ts?PlaySessionId=s&VideoBitrate=3500000&VideoCodec=h264&AllowVideoStreamCopy=false&actualSegmentLengthTicks=30030000&runtimeTicks=1651650001", nil)
	if nextRequest(r, 55, 5000000) != nil {
		t.Fatal("unsafe timeline")
	}
	resp := &http.Response{Request: r, Body: io.NopCloser(bytes.NewReader(make([]byte, 188))), ContentLength: 188}
	c.headers(resp, r.URL.Query())
	if c.pending != 0 || c.preparing {
		t.Fatal("unprepared low-lead upgrade")
	}
}
