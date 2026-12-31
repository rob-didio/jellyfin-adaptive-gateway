package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func withMedia(now time.Time, bps int) *controller {
	c := new(controller)
	for i := 0; i < 12; i++ {
		c.media.add(linkSample{now, bps, 1300000})
	}
	return c
}

func TestMeasuredStart(t *testing.T) {
	t.Chdir(t.TempDir())
	const key = "/videos/ab/hls1/main|session"
	const top = 19616000
	now := time.Now()
	for _, tc := range []struct{ ms, want int }{
		{200, 2500000}, {400, 2500000}, {750, 2500000}, {1200, 2500000}, {3000, 1250000},
	} {
		c := new(controller)
		req, _ := http.NewRequest("GET", "http://localhost/Videos/a-b/main.m3u8?PlaySessionId=session", nil)
		body := bytes.Repeat([]byte("x"), 1_000_000)
		r := &http.Response{Request: req, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), StatusCode: 200}
		c.measurePlaylist(r, req.URL.Query(), now)
		out, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(out, body) {
			t.Fatal("changed the playlist")
		}
		got := c.choose(key, 0, top, 256000, 3*time.Second, now.Add(time.Duration(tc.ms)*time.Millisecond))
		if got != tc.want || c.top != top || c.playlist.size != 0 {
			t.Fatalf("%dms got %d ceiling %d", tc.ms, got, c.top)
		}
	}
}

func TestInvalidStartupSamples(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	for _, p := range []playlistTransfer{
		{"/videos/wrong", "s", now, 1000000},
		{"/videos/a", "wrong", now, 1000000},
		{"/videos/a", "s", now, 32000},
		{"/videos/a", "s", now.Add(-time.Minute), 1000000},
		{"/videos/a", "s", now.Add(time.Second), 1000000},
	} {
		c := &controller{playlist: p}
		if got := c.choose("/videos/a/hls1/main|s", 0, 19616000, 256000, 3*time.Second, now.Add(100*time.Millisecond)); got != 2500000 {
			t.Fatal("unexpected cold start", got)
		}
	}
	c := new(controller)
	req, _ := http.NewRequest("GET", "http://localhost/Videos/a/main.m3u8?PlaySessionId=s", nil)
	r := &http.Response{Request: req, Body: io.NopCloser(bytes.NewReader(make([]byte, 200000))), ContentLength: 350000, StatusCode: 200}
	c.measurePlaylist(r, req.URL.Query(), now)
	io.Copy(io.Discard, r.Body)
	if c.playlist.size != 0 {
		t.Fatal("incomplete playlist counted")
	}
}

func TestCellularColdStart(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	// Observed playlist bursts, before the first media segment.
	for _, burst := range []int{17832353, 20306079, 19496271, 8236168} {
		for _, p := range []pressure{{}, {CPU: 92}} {
			c := new(controller)
			if got := c.startRate(19616000, 384000, burst, p, now); got != 2500000 {
				t.Fatal(burst, p, got)
			}
		}
	}
	c := new(controller)
	for _, tc := range []struct{ top, want int }{
		{19616000, 2500000}, {7616000, 2500000}, {3616000, 2500000},
		{2500000, 2500000}, {2100000, 2100000},
	} {
		if got := c.startRate(tc.top, 384000, 0, pressure{}, now); got != tc.want {
			t.Fatal(tc, got)
		}
		ladder := rates(tc.top)
		for i := 1; i < len(ladder); i++ {
			if ladder[i] >= ladder[i-1] {
				t.Fatal(ladder)
			}
		}
	}
	if got := c.startRate(19616000, 384000, 0, pressure{RecentSlow: true, CPU: 95}, now); got != 1250000 {
		t.Fatal("severe load", got)
	}
	if got := withMedia(now, 40000000).startRate(19616000, 384000, 0, pressure{}, now); got != 19616000 {
		t.Fatal("proven link capped", got)
	}
}

func TestPhoneResolutionBounds(t *testing.T) {
	q, _ := url.ParseQuery("VideoCodec=hevc,h264&VideoBitRate=19616000&MaxWidth=2560&Height=1440&SegmentContainer=ts")
	limitHD(q)
	if num(q, "MaxWidth") != 1920 || num(q, "Height") != 1080 {
		t.Fatal(q)
	}
	set(q, "MaxWidth", "2560")
	setSegmentRate(q, 19616000)
	if num(q, "MaxWidth") != 1920 {
		t.Fatal("segment exceeded HD")
	}
}
