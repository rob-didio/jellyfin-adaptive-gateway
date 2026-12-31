package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestTwentyMbpsSwitch(t *testing.T) {
	t.Chdir(t.TempDir())
	const top = 19616000
	now := time.Now()
	c := withMedia(now, 40000000)
	n := 171
	c.choose("a", n, top, 256000, 3*time.Second, now)
	take := func(size int64, delay time.Duration, want int) {
		t.Helper()
		c.last = delivery{n, now, size}
		n++
		now = now.Add(delay)
		if delay <= 3*time.Second {
			buffered(c, n, now)
		} else {
			c.clock = playClock{}
		}
		if got := c.choose("a", n, top, 256000, 3*time.Second, now); got != want {
			t.Fatalf("segment %d got %d want %d", n, got, want)
		}
	}
	take(7523384, time.Second, top)
	take(7730748, 3750*time.Millisecond, top)
	take(7447996, 3750*time.Millisecond, top)
	if c.pending != 12000000 {
		t.Fatal("missing intermediate rate", c.pending)
	}
	take(7758572, 3750*time.Millisecond, 12000000)
	for i := 0; i < 5; i++ {
		take(4600000, 3*time.Second, 12000000)
	}
	for i := 0; i < 12; i++ {
		take(4600000, time.Second, 12000000)
	}
	if c.pending != 16000000 {
		t.Fatal("expected one step to 16 Mbps", c.pending)
	}
	take(4600000, time.Second, 16000000)
	for i := 0; i < 30; i++ {
		take(6000000, time.Second, 16000000)
	}
	if c.pending != top {
		t.Fatal("missed final upgrade", c.pending)
	}
	take(6000000, time.Second, top)
	if lowerRate(top, top, 4100000, 256000) != 2500000 || lowerRate(top, 12000000, 11000000, 256000) != 8500000 {
		t.Fatal("incorrect bandwidth fallback")
	}
}

func TestPrepareTimeAndSession(t *testing.T) {
	r, _ := http.NewRequest("GET", "http://127.0.0.1:8096/Videos/a/hls1/main/174.ts?VideoBitRate=19616000&PlaySessionId=demo&runtimeTicks=5225220000&actualSegmentLengthTicks=30030000", nil)
	r.Header.Set("User-Agent", "Infuse JellyfinRate/19616000")
	warm := nextRequest(r, 174, 12000000)
	if warm == nil || warm.URL.Path != "/Videos/a/hls1/main/175.ts" || warm.UserAgent() != "Infuse JellyfinRate/12000000" ||
		num(warm.URL.Query(), "runtimeTicks") != 5255250000 || num(warm.URL.Query(), "VideoBitrate") != 12000000 ||
		value(warm.URL.Query(), "PlaySessionId") != "demo" || num(r.URL.Query(), "runtimeTicks") != 5225220000 {
		t.Fatal("bad prepared request")
	}
	r.URL.Host = "example.invalid"
	if nextRequest(r, 174, 12000000) != nil {
		t.Fatal("external target")
	}
	r.URL.Host = "127.0.0.1:8096"
	r.URL.RawQuery = "runtimeTicks=5220000000&actualSegmentLengthTicks=30030000"
	if nextRequest(r, 174, 12000000) != nil {
		t.Fatal("irregular timeline")
	}
	q, _ := url.ParseQuery("VideoCodec=h264,hevc&VideoBitRate=19616000&MaxHeight=900")
	limitHD(q)
	if num(q, "MaxWidth") != 1920 || num(q, "MaxHeight") != 900 {
		t.Fatal(q)
	}
}

func TestCounterContinuity(t *testing.T) {
	c := new(controller)
	c.key = "abc"
	for n, tc := range []struct {
		rate          int
		before, after []byte
	}{
		{19616000, []byte{14, 15, 7}, []byte{14, 15, 7}},
		{12000000, []byte{0, 1, 0}, []byte{0, 1, 8}},
		{12000000, []byte{2, 3, 1}, []byte{2, 3, 9}},
		{6500000, []byte{0, 1, 0}, []byte{4, 5, 10}},
	} {
		c.lastRequested = n
		raw := bytes.Repeat([]byte{0xdd}, 188*3)
		for i, cc := range tc.before {
			copy(raw[188*i:], []byte{0x47, 1, byte(i / 2), 0x10 | cc})
		}
		r := &http.Response{Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw))}
		c.alignTransport(r, "abc", n, tc.rate)
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		for i, cc := range tc.after {
			raw[188*i+3] = 0x10 | cc
		}
		if !bytes.Equal(got, raw) {
			t.Fatal("packet mismatch", n)
		}
	}
}
