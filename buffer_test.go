package main

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

func healthy(now time.Time) pressure {
	return pressure{Time: now.Unix(), CPU: 40, Encoders: 1, Speed: 2.5}
}

func TestAdaptiveLead(t *testing.T) {
	now := time.Now()
	c := new(controller)
	p := healthy(now)
	check := func(want int) {
		t.Helper()
		if got := c.requiredLead(now, p); got != time.Duration(want)*time.Second {
			t.Fatalf("need %s want %ds", got, want)
		}
	}
	check(36)
	c.recordRestart(now, 200*time.Millisecond)
	check(36)
	c.recordRestart(now, 4*time.Second)
	check(18)
	c.recordRestart(now, 7*time.Second)
	check(20)
	p.CPU = 75
	check(26)
	p.CPU = 90
	check(36)
	p = pressure{}
	check(36)
	c.recordRestart(now, 23*time.Second)
	check(52)
	p = healthy(now)
	c.recordRestart(now, 2*time.Second)
	check(52)
	now = now.Add(11 * time.Minute)
	check(36)
}

func TestAdaptiveUpgrade(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		delay, lead, cpu int
		want             bool
	}{
		{7, 21, 40, true}, {7, 19, 40, false}, {7, 21, 72, false}, {7, 27, 72, true},
		{7, 65, 92, false}, {23, 40, 40, false}, {23, 55, 40, true}, {0, 25, 40, false},
	} {
		now := time.Now()
		if err := os.WriteFile("pressure.json", []byte(fmt.Sprintf(`{"time":%d,"speed":2,"cpu":%d,"encoders":1}`, now.Unix(), tc.cpu)), 0600); err != nil {
			t.Fatal(err)
		}
		c := withMedia(now.Add(-time.Minute), 6000000) // Test the 3.5 to 5 Mbps load gate.
		c.recordRestart(now.Add(-time.Minute), time.Duration(tc.delay)*time.Second)
		for n := 100; n <= 108; n++ {
			at := now.Add(time.Duration(n-108) * time.Second)
			c.clock = playClock{time.Duration((n-1)*3-tc.lead) * time.Second, at, at.Add(-time.Minute)}
			c.choose("test", n, 19616000, 256000, 3*time.Second, at)
			c.last = delivery{n, at, 1500000}
		}
		if (c.pending == 5000000) != tc.want {
			t.Fatal(tc, c.pending)
		}
	}
}

func TestMeasureOnlyLaunches(t *testing.T) {
	t.Chdir(t.TempDir())
	c := new(controller)
	for _, n := range []int{0, 780, 781, 782} {
		r, _ := http.NewRequest("GET", fmt.Sprintf("http://localhost/Videos/a/hls1/main/%d.ts?PlaySessionId=s&VideoCodec=h264&VideoBitrate=19616000&AllowVideoStreamCopy=false", n), nil)
		q := r.URL.Query()
		key, _ := segmentKey(r, q)
		at := time.Now().Add(-4 * time.Second)
		if n == 782 {
			c.pending, c.preparing, c.trialPending = 5000000, true, true
			c.preparedAt = at.Add(-3 * time.Second)
		}
		c.choose(key, n, 19616000, 256000, 3*time.Second, at)
		c.headers(&http.Response{Request: r, ContentLength: 1400000}, q)
	}
	if c.restarts[0].delay < 7*time.Second || c.restarts[2].delay < 4*time.Second || !c.restarts[3].at.IsZero() {
		t.Fatal("incorrect launch timing", c.restarts)
	}
}
