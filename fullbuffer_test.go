package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func writeTestLoad(t *testing.T, now time.Time, busy bool) {
	t.Helper()
	p := healthy(now)
	if busy {
		p.Unpack = 1
	}
	writePressure(t, p)
}

func writePressure(t *testing.T, p pressure) {
	t.Helper()
	data, _ := json.Marshal(p)
	if err := os.WriteFile("pressure.json", data, 0600); err != nil {
		t.Fatal(err)
	}
}

// Three-second requests and roughly 83 seconds of lead, as observed on
// the phone. Neither clear interval between spikes lasts 45 seconds.
func TestBufferedRecoveryDuringLoadSpikes(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, scenario := range []string{"writes", "cpu", "sustained", "lost lead", "stale", "slow encoder"} {
		t.Run(scenario, func(t *testing.T) {
			start := time.Now()
			c := &controller{flow: flow{key: "movie", top: 19616000, rate: 1250000,
				keep720: true, switched: start.Add(-3 * time.Minute), lastRequested: 499,
				requested: start.Add(-3 * time.Second)}}
			for sec := 0; sec <= 57; sec += 3 {
				now := start.Add(time.Duration(sec) * time.Second)
				p := healthy(now)
				if sec == 12 || sec == 15 || sec == 39 || sec == 42 || scenario == "sustained" {
					if scenario == "cpu" {
						p.CPU = 91
					} else {
						p.Writes = 58 << 20
					}
				}
				if sec >= 45 {
					switch scenario {
					case "stale":
						p.Time -= 15
					case "slow encoder":
						p.Speed = 1.2
					}
				}
				writePressure(t, p)
				n := 500 + sec/3
				buffered(c, n, now)
				if scenario != "lost lead" || sec != 48 {
					c.clock.position -= 23 * time.Second
				}
				c.last = delivery{n - 1, now.Add(-2200 * time.Millisecond), 600000}
				got := c.choose("movie", n, c.top, 384000, 3*time.Second, now)
				// First clear sample at 45s, then ten seconds to settle.
				want := sec == 57 && (scenario == "writes" || scenario == "cpu")
				if got != 1250000 || c.recovery.pending != want || want && c.pending != 2500000 || !want && c.pending != 0 {
					t.Fatalf("at %ds rate=%d pending=%d want trial=%v", sec, got, c.pending, want)
				}
			}
		})
	}
}

func TestFullBufferRecovery(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name          string
		initial, want int
	}{
		{"refill", 1250000, 2500000}, {"middle", 2500000, 3500000}, {"last720", 3500000, 5000000},
		{"noResize", 5000000, 5000000}, {"hd", 6500000, 8500000},
		{"failed", 1250000, 1250000}, {"irregular", 1250000, 1250000}, {"busy", 1250000, 1250000},
		{"paused", 1250000, 1250000}, {"low", 1250000, 1250000}, {"negative", 1250000, 1250000},
		{"cooldown", 1250000, 1250000}, {"stale", 1250000, 1250000}, {"falling", 1250000, 1250000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			c := &controller{flow: flow{top: 19616000, rate: tc.initial, key: "test", keep720: true,
				lastRequested: 499, requested: now.Add(-3 * time.Second), switched: now.Add(-3 * time.Minute)}}
			if tc.name == "cooldown" {
				c.nextProbe = now.Add(10 * time.Minute)
			}
			for i := 0; i < 35; i++ {
				n := 500 + i
				if i%3 == 0 {
					writeTestLoad(t, now, tc.name == "busy")
				}
				c.last = delivery{n - 1, now.Add(-2200 * time.Millisecond), 600000}
				c.timeline = time.Duration(n-1) * 3 * time.Second
				lead := 83 * time.Second
				if tc.name == "low" {
					lead = 48 * time.Second
				}
				if tc.name == "falling" {
					lead -= time.Duration(i) * time.Second
				}
				c.clock = playClock{c.timeline - lead, now, now.Add(-time.Minute)}
				if tc.name == "paused" {
					c.paused = true
				}
				if tc.name == "stale" {
					c.clock.at = now.Add(-16 * time.Second)
				}
				if tc.name == "negative" {
					c.samples.add(linkSample{now, 2100000, 520000})
				}
				if c.pending != 0 && tc.name != "irregular" {
					if c.pending != higherRate(c.top, c.rate) {
						t.Fatal("jumped a level")
					}
					c.preparing = true
					c.warm = &preparation{ok: tc.name != "failed", elapsed: 7 * time.Second, done: make(chan struct{})}
					close(c.warm.done)
				}
				c.choose("test", n, c.top, 256000, 3*time.Second, now)
				if i < 15 && (c.pending != 0 || c.rate != tc.initial) {
					t.Fatal("early probe", i)
				}
				now = now.Add(3 * time.Second)
			}
			if c.rate != tc.want || c.trialFrom != 0 || c.recovery.active || c.pending != 0 {
				t.Fatalf("rate=%d want=%d trial=%d pending=%d", c.rate, tc.want, c.trialFrom, c.pending)
			}
			if len(c.media) != 0 {
				t.Fatal("paced requests invented bandwidth")
			}
		})
	}
}

func TestProbeDecliningLead(t *testing.T) {
	now := time.Now()
	c := &controller{flow: flow{rate: 2500000, trialFrom: 1250000, switched: now, recovery: bufferRecovery{active: true}}}
	for i := 1; i <= 6; i++ {
		now = now.Add(4 * time.Second)
		buffered(c, 100+i, now)
		// 1 second server time plus 3 seconds transfer appears paced
		// if the gateway only looks at time after headers.
		if c.checkTrial(100+i, now, 3*time.Second, 3*time.Second, 4*time.Second) != (i == 6) {
			t.Fatal(i)
		}
	}
	if c.rate != 1250000 || c.trialFrom != 0 || c.nextProbe.Before(now.Add(9*time.Minute)) {
		t.Fatal("missing rollback/backoff")
	}
}

// Replay the five observed 2.5 Mbps requests at one-second log precision.
// The continuation is synthetic: either delivery recovers or it keeps slipping.
func TestBufferedTrialReplay(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, scenario := range []string{"recover", "sustained", "stale", "low", "falling"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now()
			c := &controller{flow: flow{key: "movie", top: 19616000, rate: 2500000, keep720: true,
				requested: now, switched: now, lastRequested: 1806, firstSegment: true,
				trialFrom: 1250000, probedRate: 2500000, recovery: bufferRecovery{active: true, startLead: 78 * time.Second}}}
			cadence := []int{2, 4, 3, 4, 4}
			sizes := []int64{1045656, 1090964, 1081564, 1204516, 1017644}
			for i := 0; i < 14; i++ {
				n := 1807 + i
				gap, size := 3, int64(1100000)
				if i < len(cadence) {
					gap, size = cadence[i], sizes[i]
				} else if scenario == "sustained" {
					gap = 4
				} else if i == 5 {
					gap = 2
				}
				c.last = delivery{n - 1, now.Add(time.Second), size}
				now = now.Add(time.Duration(gap) * time.Second)
				buffered(c, n, now)
				c.clock.position -= 18 * time.Second
				if i >= 4 {
					switch scenario {
					case "stale":
						c.clock.at = now.Add(-16 * time.Second)
					case "low":
						c.clock.position += 20 * time.Second
					case "falling":
						c.clock.position += 10 * time.Second
					}
				}
				got := c.choose("movie", n, c.top, 384000, 3*time.Second, now)
				if got != 2500000 {
					if scenario == "recover" || i < 4 || scenario == "sustained" && i != 13 || got != 1250000 || c.blockedProbe != 2500000 {
						t.Fatalf("unexpected rollback at n=%d rate=%d", n, got)
					}
					return
				}
				if i < 11 && !c.recovery.active {
					t.Fatal("premature pass", n)
				}
			}
			if scenario != "recover" || c.recovery.active || c.trialFrom != 0 {
				t.Fatal("wrong final trial state")
			}
		})
	}
}

func TestSlowPairDuringTrial(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name       string
		active     bool
		lead, want int
	}{
		{"buffered", true, 78, 2500000}, {"low", true, 56, 1250000},
		{"missing", true, 0, 1250000}, {"measured", false, 78, 1250000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			c := &controller{flow: flow{key: "x", top: 19616000, rate: 2500000, keep720: true,
				requested: now, switched: now, lastRequested: 50, trialFrom: 1250000,
				recovery: bufferRecovery{active: tc.active}}}
			for n := 51; n <= 52; n++ {
				c.last = delivery{n - 1, now.Add(500 * time.Millisecond), 1000000}
				now = now.Add(4 * time.Second)
				if tc.lead > 0 {
					buffered(c, n, now)
					c.clock.position += time.Duration(60-tc.lead) * time.Second
				}
				c.choose("x", n, c.top, 384000, 3*time.Second, now)
			}
			if c.rate != tc.want {
				t.Fatalf("rate=%d want=%d", c.rate, tc.want)
			}
		})
	}
}

func TestProportionalLossLimit(t *testing.T) {
	for _, tc := range []struct{ lead, want int }{
		{0, 6}, {45, 6}, {60, 6}, {66, 8}, {72, 10}, {78, 12}, {110, 12},
	} {
		if got := probeLossLimit(time.Duration(tc.lead)*time.Second, 3*time.Second); got != time.Duration(tc.want)*time.Second {
			t.Fatal(tc, got)
		}
	}
}

func TestHighReserveAtRollback(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, scenario := range []string{"steady", "refill", "draining", "stale", "stall"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now()
			// Recorded state just before the tenth delivery. The old controller
			// rolled back at 6041 ms of debt with 72869 ms of lead.
			c := &controller{flow: flow{key: "movie", top: 19616000, rate: 2500000, keep720: true,
				lastRequested: 2160, requested: now, switched: now.Add(-30 * time.Second),
				trialFrom: 1250000, probedRate: 2500000, recovery: bufferRecovery{active: true,
					startLead: 77409 * time.Millisecond, delivered: 9, debt: 5323 * time.Millisecond}}}
			step := func(n, interval, lead int) int {
				c.last = delivery{n - 1, now.Add(time.Second), 1031556}
				now = now.Add(time.Duration(interval) * time.Millisecond)
				buffered(c, n, now)
				c.clock.position += 60*time.Second - time.Duration(lead)*time.Millisecond
				if scenario == "stale" {
					c.clock.at = now.Add(-16 * time.Second)
				}
				return c.choose("movie", n, c.top, 384000, 3*time.Second, now)
			}
			got := step(2161, 3718, 72869)
			if scenario == "stale" {
				if got != 1250000 {
					t.Fatal("trusted stale lead")
				}
				return
			}
			if got != 2500000 || !c.recovery.active || c.recovery.debt != 6041*time.Millisecond {
				t.Fatal("early rollback", got)
			}
			// Only the first step above uses the live decision point.
			switch scenario {
			case "steady":
				for i := 1; i <= 12; i++ {
					if step(2161+i, 3000, 72869) != 2500000 || c.recovery.active != (i < 12) {
						t.Fatal("settling", i)
					}
				}
			case "refill":
				for i := 1; i <= 4; i++ {
					step(2161+i, 2000, 72869+i*1000)
				}
				if c.rate != 2500000 || c.recovery.active {
					t.Fatal("did not accept refill")
				}
			case "draining":
				for i := 1; i <= 4; i++ {
					if (step(2161+i, 4000, 72869-i*1000) == 1250000) != (i == 4) {
						t.Fatal("declining reserve", i)
					}
				}
			case "stall":
				if step(2162, 7000, 72869) != 1250000 {
					t.Fatal("ignored six-second stall")
				}
			}
		})
	}
}

func TestBufferGapAndCooldown(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	for _, wait := range []time.Duration{6500 * time.Millisecond, 16 * time.Second} {
		c := &controller{flow: flow{key: "a", top: 19616000, rate: 2500000, trialFrom: 1250000,
			lastRequested: 399, requested: now, switched: now.Add(-time.Minute),
			recovery: bufferRecovery{active: true, delivered: 13}, last: delivery{399, now, 1000000}}}
		buffered(c, 400, now.Add(wait))
		if c.choose("a", 400, c.top, 256000, 3*time.Second, now.Add(wait)) != 1250000 || c.blockedProbe != 2500000 {
			t.Fatal("idle guard masked failure", wait)
		}
		later := now.Add(12 * time.Minute)
		writeTestLoad(t, later, false)
		for i := 0; i < 25; i++ {
			at := later.Add(time.Duration(i) * 3 * time.Second)
			if i%3 == 0 {
				writeTestLoad(t, at, false)
			}
			buffered(c, 401+i, at)
			c.clock.position -= 22 * time.Second
			if c.tryBuffered(401+i, at, 3*time.Second, 3*time.Second, 2500000, 256000, refillStats{}, true) {
				t.Fatal("repeat probe")
			}
		}
	}
}

func TestRecoveryAcrossSteps(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := &controller{flow: flow{key: "a", top: 19616000, rate: 1250000, keep720: true, requested: now.Add(-3 * time.Second), lastRequested: 250, switched: now.Add(-time.Hour)}}
	seen := map[int]int{}
	for i := 1; i <= 205; i++ {
		n := 250 + i
		if i%3 == 1 {
			writeTestLoad(t, now, false)
		}
		if c.pending > 0 {
			c.preparing = true
			c.warm = &preparation{done: make(chan struct{}), ok: true, elapsed: 5 * time.Second}
			close(c.warm.done)
		}
		buffered(c, n, now)
		c.clock.position -= 22 * time.Second
		c.last = delivery{n - 1, now.Add(-2200 * time.Millisecond), int64(c.rate * 3 / 8)}
		got := c.choose("a", n, c.top, 256000, 3*time.Second, now)
		if got > 5000000 {
			t.Fatal("unexpected tier change")
		}
		seen[got]++
		now = now.Add(3 * time.Second)
	}
	if c.rate != 5000000 || seen[2500000] < 40 || seen[3500000] < 40 || c.trialFrom != 0 {
		t.Fatal(seen)
	}
}
