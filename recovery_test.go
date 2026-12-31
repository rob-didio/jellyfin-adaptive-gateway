package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"
)

func TestPreparedUpgradeUsesOriginalBounds(t *testing.T) {
	r, _ := http.NewRequest("GET", "http://127.0.0.1:8096/Videos/a/hls1/main/174.ts?MaxWidth=1920&MaxHeight=1080&VideoBitRate=19616000&PlaySessionId=demo&runtimeTicks=5225220000&actualSegmentLengthTicks=30030000", nil)
	r = r.WithContext(context.WithValue(r.Context(), originalQuery{}, r.URL.RawQuery))
	q := r.URL.Query()
	setSegmentRate(q, 3500000)
	r.URL.RawQuery = q.Encode()
	warm := nextRequest(r, 174, 6500000)
	if warm == nil || num(warm.URL.Query(), "MaxWidth") != 1920 || num(warm.URL.Query(), "MaxHeight") != 1080 || num(r.URL.Query(), "MaxWidth") != 1280 {
		t.Fatal("720p cap leaked into the prepared 1080p segment")
	}
}

func TestRecoverFromBusyStart(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	const top = 19616000
	c := withMedia(now, 40000000) // Isolate the load cap on a proven link.
	seen := map[int]bool{}
	// Recover within 720p until a seek gives the player a new timeline.
	for n := 0; n < 130; n++ {
		cpu := 30
		if n < 25 {
			cpu = 92
		}
		if err := os.WriteFile("pressure.json", []byte(fmt.Sprintf(`{"cpu":%d,"time":%d}`, cpu, now.Unix())), 0600); err != nil {
			t.Fatal(err)
		}
		buffered(c, n, now)
		rate := c.choose("movie", n, top, 256000, 3*time.Second, now)
		if rate > top || c.top != top || n < 35 && rate != 3500000 {
			t.Fatal(n, rate, c.top)
		}
		seen[rate] = true
		c.last = delivery{n, now, 4375000}
		now = now.Add(time.Second)
	}
	if !seen[3500000] || !seen[5000000] || len(seen) != 2 {
		t.Fatal("unnecessary switches", seen)
	}
	if c.choose("movie", 200, top, 256000, 3*time.Second, now) != top {
		t.Fatal("stuck at", c.rate)
	}
}

func TestNetworkBudgetOnlySeedsStart(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	const top = 7616001
	c := withMedia(now, 6600000)
	for n := 0; n < 65; n++ {
		buffered(c, n, now)
		rate := c.choose("movie", n, top, 256000, 3*time.Second, now)
		if n == 0 && rate != 3500000 || rate > top {
			t.Fatal(n, rate)
		}
		c.last = delivery{n, now, 1800000}
		now = now.Add(time.Second)
	}
	if c.rate != 5000000 || c.choose("movie", 200, top, 256000, 3*time.Second, now) != top {
		t.Fatal("network estimate became a hard limit")
	}
}

func TestRecoveryDimensions(t *testing.T) {
	source := "PlaySessionId=abc&VideoCodec=h264,hevc&VideoBitRate=19616000&MaxWidth=1920&MaxHeight=1080"
	for _, tc := range []struct{ rate, w, h int }{{1250000, 960, 540}, {3500000, 1280, 720}, {6500000, 1920, 1080}, {19616000, 1920, 1080}} {
		q, _ := url.ParseQuery(source)
		if !adaptiveMaster(q) {
			t.Fatal("compatible playlist was capped")
		}
		setSegmentRate(q, tc.rate)
		if num(q, "MaxWidth") != tc.w || num(q, "MaxHeight") != tc.h || num(q, "VideoBitrate") != tc.rate {
			t.Fatal(q)
		}
	}
	for _, suffix := range []string{"&SegmentLength=6", "&LiveStreamId=a", "&SegmentContainer=mp4"} {
		q, _ := url.ParseQuery(source + suffix)
		if adaptiveMaster(q) {
			t.Fatal("unsupported playlist", suffix)
		}
	}
}
