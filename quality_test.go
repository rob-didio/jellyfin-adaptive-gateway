package main

import (
	"net/url"
	"os"
	"testing"
	"time"
)

func TestAdjacentUpgradeAndStability(t *testing.T) {
	t.Chdir(t.TempDir())
	const top = 19616000
	for _, tc := range []struct{ from, link, want int }{
		{3500000, 18000000, 5000000},
		{1250000, 18000000, 2500000},
		{2500000, 8325875, 3500000},
		{3500000, 31000000, 5000000},
		{6500000, 18000000, 8500000},
		{6500000, 8500000, 6500000},
	} {
		now := time.Now()
		c := &controller{flow: flow{key: "a", top: top, rate: tc.from, keep720: true, lastRequested: 0, switched: now}}
		for n := 1; n <= 55; n++ {
			// Use 500 ms delivery samples on a one-second request cadence.
			c.last = delivery{n - 1, now.Add(500 * time.Millisecond), int64(tc.link / 16)}
			now = now.Add(time.Second)
			buffered(c, n, now)
			r := c.choose("a", n, top, 256000, 3*time.Second, now)
			if r != tc.from && r != tc.want {
				t.Fatal("skipped a rate", tc, r)
			}
			if r != tc.from && (tc.from >= 6500000 && n <= 12 || n <= 8) {
				t.Fatal("early upgrade", tc, n)
			}
			if r != tc.from && c.trialFrom == 0 {
				break // Next segment may commit the following step.
			}
		}
		if c.rate != tc.want {
			t.Fatal(tc, c.rate)
		}
	}
}

func TestUnsteadyLinkAndResolution(t *testing.T) {
	c := &controller{flow: flow{key: "movie", keep720: true, top: 19616000, rate: 3500000}}
	for n := 0; n < 80; n++ {
		speed := 30000000
		if n%3 == 0 {
			speed = 4000000
		}
		if c.upgradeTarget(c.refill(time.Unix(int64(n), 0), speed, 1500000, time.Second, time.Second, 3*time.Second), 256000) != 3500000 {
			t.Fatal("fluctuating link promoted")
		}
	}
	q := url.Values{}
	if c.segmentBounds(q, "movie", 1250000) != "-720" || num(q, "MaxWidth") != 1280 {
		t.Fatal(q)
	}
	if c.segmentBounds(q, "other", 1250000) != "" || num(q, "MaxWidth") != 960 {
		t.Fatal(q)
	}
	if lowerRate(19616000, 12000000, 7900000, 256000) != 6500000 {
		t.Fatal("dropped HD unnecessarily")
	}
	if lowerRate(19616000, 12000000, 4500000, 256000) != 2500000 {
		t.Fatal("unsafe floor")
	}
}

func TestPacingCannotChangeResolution(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Unix(1000, 0)
	c := &controller{flow: flow{top: 19616000, rate: 3500000, keep720: true,
		clock: playClock{position: 2140 * time.Second, at: now, steady: now.Add(-time.Minute)}}}
	if err := os.WriteFile("pressure.json", []byte(`{"time":1000,"speed":3.1,"encoders":1,"cpu":55}`), 0600); err != nil {
		t.Fatal(err)
	}
	next := higherRate(c.top, c.rate)
	if next != 5000000 || c.lead(740, now, 3*time.Second) != 77*time.Second {
		t.Fatal("expected same-size option")
	}
	q := url.Values{}
	setSegmentRate(q, next)
	if num(q, "MaxWidth") != 1280 {
		t.Fatal("incorrect frame bounds", q)
	}
	for _, rate := range []int{3500000, 5000000} {
		c.rate = rate
		if c.upgradeTarget(c.refill(now, 30000000, 4000000, 3*time.Second, 3*time.Second, 3*time.Second), 256000) != rate {
			t.Fatal("unmeasured move to HD")
		}
	}
}
