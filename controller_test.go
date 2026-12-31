package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestInfuseCodecList(t *testing.T) {
	c := new(controller)
	master, _ := http.NewRequest("GET", "http://localhost/Videos/a-b/master.m3u8?PlaySessionId=session", nil)
	r, _ := http.NewRequest("GET", "http://localhost/videos/ab/hls1/main/6.ts?VideoCodec=h264,hevc&AllowVideoStreamCopy=false&VideoBitrate=7616001&PlaySessionId=session", nil)
	raw := r.URL.RawQuery
	decl := `#EXT-X-STREAM-INF:BANDWIDTH=10000,CODECS="avc1.424029,mp4a.40.2"` + "\n"
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{"", false}, {strings.Repeat(decl, 3), true}, {strings.Repeat(decl, 2) + strings.Replace(decl, "avc1", "hvc1", 1), false},
	} {
		c.rememberMaster(master, []byte(tc.body))
		q := r.URL.Query()
		key, n := c.streamKey(r, q)
		if (key != "" && n == 6) != tc.ok || value(q, "VideoCodec") != "h264,hevc" || r.URL.RawQuery != raw {
			t.Fatal(tc)
		}
		set(q, "PlaySessionId", "another")
		if key, _ := c.streamKey(r, q); key != "" {
			t.Fatal("different session")
		}
	}
}
func TestSlowEncoder(t *testing.T) {
	now := time.Now()
	c := withMedia(now, 40000000)
	const top = 7616001
	c.choose("movie", 0, top, 256000, 3*time.Second, now)
	// The initial encoder launch is not a steady-state delay.
	for i := 1; i <= 4; i++ {
		c.last = delivery{i - 1, now.Add(4 * time.Second), 3000000}
		now = now.Add(4500 * time.Millisecond)
		got := c.choose("movie", i, top, 256000, 3*time.Second, now)
		if (i < 4 && got != top) || (i == 4 && got != 3500000) {
			t.Fatalf("step %d at %d", i, got)
		}
	}
	for i := 5; i <= 25; i++ {
		c.last = delivery{i - 1, now, 1500000}
		now = now.Add(time.Second)
		if c.choose("movie", i, top, 256000, 3*time.Second, now) != 3500000 {
			t.Fatal("premature increase")
		}
	}
}

// Model a buffered client requesting one chunk every three seconds with
// occasional scheduling jitter, then a 2.1 Mbps bottleneck and a fast refill.
func TestPacedPlaybackAndSlowdown(t *testing.T) {
	const top = 3616001
	now := time.Now()
	c := withMedia(now, 8000000)
	n := 0
	c.choose("movie", n, top, 256000, 3*time.Second, now)
	next := func(bytes int64, delay time.Duration, want int) {
		t.Helper()
		c.last = delivery{n, now, bytes}
		now = now.Add(delay)
		n++
		if delay < 3*time.Second {
			buffered(c, n, now)
		} else {
			c.clock = playClock{}
		}
		if got := c.choose("movie", n, top, 256000, 3*time.Second, now); got != want {
			t.Fatalf("segment %d expected %d got %d", n, want, got)
		}
	}
	for _, ms := range []int{3010, 3420, 2890, 2960, 4600, 1800, 3050} {
		next(1450000, time.Duration(ms)*time.Millisecond, top)
	}
	next(1988288, 7600*time.Millisecond, top)
	next(1427860, 5500*time.Millisecond, 904000)
	for i := 0; i < 10; i++ {
		next(450000, 1750*time.Millisecond, 904000)
	}
	for _, target := range []int{1808000, 2500000, top} {
		for i := 0; i < 120 && c.pending == 0; i++ {
			next(460000, 420*time.Millisecond, c.rate)
		}
		if c.pending != target {
			t.Fatal("unexpected next rate", c.pending)
		}
		next(460000, 420*time.Millisecond, target)
	}
	if c.rate != top {
		t.Fatal("missed sustained recovery")
	}
	// A seek and retry don't count as consecutive slow deliveries.
	n += 50
	next(1100000, 6*time.Second, top)
	if got := c.choose("movie", n, top, 256000, 3*time.Second, now); got != top {
		t.Fatal("retry changed rate")
	}
}

func TestRateControl(t *testing.T) {
	now := time.Now()
	c := withMedia(now, 8000000)
	const top = 3616001
	take := func(n int, ms int, size int64, want int) {
		t.Helper()
		c.last = delivery{n - 1, now, size}
		now = now.Add(time.Duration(ms) * time.Millisecond)
		if ms < 3000 {
			buffered(c, n, now)
		} else {
			c.clock = playClock{}
		}
		if got := c.choose("one", n, top, 256000, 3*time.Second, now); got != want {
			t.Fatalf("segment %d expected %d got %d", n, want, got)
		}
	}
	take(0, 0, 0, top)
	take(1, 5500, 1450000, top)
	take(2, 5500, 1450000, 904000)
	if speed, _ := c.media.capacity(now, memoryWindow); speed != 0 || c.fallback != 904000 {
		t.Fatal("fresh sample not applied")
	}
	for i := 3; i <= 10; i++ {
		take(i, 1900, 840000, 904000)
	}
	take(11, 1900, 840000, 1808000)
	for i := 12; i <= 27; i++ {
		take(i, 1900, 1320000, 1808000)
	}
	take(28, 1900, 1320000, 2500000)
	if speed, _ := c.media.capacity(now.Add(11*time.Minute), memoryWindow); speed != 0 {
		t.Fatal("stale cap")
	}
	if c.choose("one", 29, 1808000, 256000, 3*time.Second, now) != 1808000 || !c.native {
		t.Fatal("native switch ignored")
	}
	take(30, 5500, 1450000, top)
	take(31, 5500, 1450000, top)
}

func TestIgnoreUnsuitableStreams(t *testing.T) {
	base := "http://localhost/Videos/a/hls1/main/34.ts?PlaySessionId=s&VideoCodec=h264&VideoBitrate=3616001&SegmentLength=3&AllowVideoStreamCopy=false"
	for _, tc := range []struct {
		suffix, rng string
		ok          bool
	}{
		{"", "bytes=0-", true}, {"", "bytes=100-", false}, {"&LiveStreamId=tv", "", false},
	} {
		r, _ := http.NewRequest("GET", base+tc.suffix, nil)
		r.Header.Set("Range", tc.rng)
		key, n := segmentKey(r, r.URL.Query())
		if (key != "" && n == 34) != tc.ok {
			t.Fatal(tc)
		}
	}
}

func TestRecoveryWithImplicitDurationAndRanges(t *testing.T) {
	now := time.Now()
	c := withMedia(now, 8000000)
	const top = 3616001
	r, _ := http.NewRequest("GET", "http://localhost/Videos/a/hls1/main/0.ts?PlaySessionId=s&VideoCodec=h264&VideoBitrate=3616001&AllowVideoStreamCopy=false", nil)
	r.Header.Set("Range", "bytes=0-")
	q := r.URL.Query()
	key, n := segmentKey(r, q)
	if key == "" || c.selectRate(r, q) != top {
		t.Fatal("unexpected initial rate")
	}
	c.headers(&http.Response{Request: r, ContentLength: 1450000}, q)
	now = c.last.ready
	for i := 1; i <= 2; i++ {
		now = now.Add(6 * time.Second)
		c.choose(key, n+i, top, 256000, 3*time.Second, now)
		c.last = delivery{i, now, 1450000}
	}
	if c.rate != 904000 {
		t.Fatal("failed to reduce rate")
	}
	now = now.Add(12 * time.Second)
	for i := 3; i <= 200; i++ {
		c.last = delivery{i - 1, now, 490000}
		now = now.Add(400 * time.Millisecond)
		buffered(c, i, now)
		c.choose(key, i, top, 256000, 3*time.Second, now)
	}
	if c.rate != top {
		t.Fatal("failed to restore requested rate")
	}
}
