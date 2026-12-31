package main

import (
	"testing"
	"time"
)

// Use a nonzero timeline origin for short simulations of resumed playback.
func buffered(c *controller, n int, now time.Time) {
	c.timeline = time.Duration(3*(n-1)+120) * time.Second
	c.clock = playClock{c.timeline - 60*time.Second, now, now.Add(-time.Minute)}
}

func TestPhoneStartupReplay(t *testing.T) {
	t.Chdir(t.TempDir())
	const top = 19616000
	now := time.Now()
	for _, tc := range []struct{ ms, media, want int }{
		{851, 6774968, 3500000}, {823, 6012858, 3500000},
		{823, 0, 2500000}, {823, 15000000, 8500000}, {823, 35000000, 12000000},
		{350, 35000000, top}, {3608, 35000000, 2500000},
	} {
		c := new(controller)
		if tc.media != 0 {
			c = withMedia(now, tc.media)
		}
		c.playlist = playlistTransfer{"/videos/a", "new", now.Add(-time.Duration(tc.ms) * time.Millisecond), 1920779}
		got := c.choose("/videos/a/hls1/main|new", 0, top, 256000, 3*time.Second, now)
		if got != tc.want {
			t.Fatalf("case %+v got %d", tc, got)
		}
		if speed, _ := c.media.capacity(now, memoryWindow); speed != tc.media {
			t.Fatal("playlist contaminated history")
		}
		if c.choose("another", 0, top, 256000, 3*time.Second, now.Add(11*time.Minute)) != 2500000 {
			t.Fatal("expired measurements reused")
		}
	}
}

func TestCooldownAcrossReload(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := withMedia(now, 35000000)
	c.rate, c.trialFrom = 6500000, 3500000
	if !c.checkTrial(743, now, 7*time.Second, 3*time.Second, 7*time.Second) {
		t.Fatal("missing rollback")
	}
	c.holdTopUntil = now.Add(2 * time.Minute)
	for i := 0; i < 12; i++ {
		c.media.add(linkSample{now, 40000000, 1500000})
	}
	now = now.Add(73 * time.Second)
	c.playlist = playlistTransfer{"/videos/a", "retry", now.Add(-823 * time.Millisecond), 1920779}
	if c.choose("/videos/a/hls1/main|retry", 0, 19616000, 256000, 3*time.Second, now) != 3500000 ||
		c.canRaise(now, 5000000) || !c.holdTopUntil.After(now) || c.failedRate != 6500000 {
		t.Fatal("lost cooldown")
	}
	if c.choose("another", 0, 19616000, 256000, 3*time.Second, now.Add(30*time.Second)) != 3500000 {
		t.Fatal("repeat reload")
	}
	if c.choose("another2", 0, 19616000, 256000, 3*time.Second, now.Add(3*time.Minute)) != 19616000 {
		t.Fatal("stuck after recovery")
	}
}

func TestRefillWithPacingAndOutlier(t *testing.T) {
	now := time.Now()
	c := &controller{flow: flow{top: 19616000, rate: 3500000, keep720: true}}
	for i := 0; i < 16; i++ {
		ms := 800
		if i == 4 || i == 5 {
			ms = 3000
		}
		if i == 7 {
			ms = 4000
		}
		bps := 1500000 * 8000 / ms
		dt := time.Duration(ms) * time.Millisecond
		got := c.upgradeTarget(c.refill(now, bps, 1500000, dt, dt, 3*time.Second), 256000)
		if i < 10 && got != 3500000 || i >= 10 && got != 5000000 {
			t.Fatal(i, got)
		}
		now = now.Add(time.Second)
	}
	if c.startRate(c.top, 256000, 0, pressure{}, now) != 8500000 {
		t.Fatal("next start missed proven HD")
	}
}

func TestCommittedSwitch(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	for _, committed := range []bool{true, false} {
		c := &controller{flow: flow{key: "a", top: 19616000, rate: 3500000, lastRequested: 10,
			pending: 5000000, preparing: committed, trialPending: true, last: delivery{10, now, 1500000}}}
		buffered(c, 11, now)
		got := c.choose("a", 11, c.top, 256000, 3*time.Second, now.Add(4*time.Second))
		if (got == 5000000) != committed || c.pending != 0 || c.preparing {
			t.Fatal(committed, got)
		}
	}
}

func TestUpgradeWaitsForLead(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Now()
	c := new(controller)
	const top = 19616000
	for i := 100; i <= 115; i++ {
		c.choose("test", i, top, 256000, 3*time.Second, now)
		if c.pending != 0 || c.rate != 2500000 {
			t.Fatal("no playhead evidence", i)
		}
		c.last = delivery{i, now, 1500000}
		now = now.Add(time.Second)
	}
	buffered(c, 116, now)
	now = now.Add(2 * time.Second)
	c.choose("test", 116, top, 256000, 3*time.Second, now)
	if c.pending != 3500000 {
		t.Fatal("missed an evidenced upgrade after pacing")
	}
}

func TestPacketSPS(t *testing.T) {
	packet := make([]byte, 188)
	copy(packet, []byte{0x47, 0, 1, 0x10, 0, 0, 1, 0x67, 1, 2, 3, 4, 0, 0, 1, 0x68})
	if packetSPS(packet) == 0 {
		t.Fatal("missed SPS")
	}
	packet[3], packet[4] = 0x30, 255
	if packetSPS(packet) != 0 {
		t.Fatal("invalid adaptation field")
	}
}

func TestBufferedDip(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, lead := range []int{0, 20, 78} {
		now := time.Now()
		c := &controller{flow: flow{key: "a", top: 19616000, rate: 8500000, lastRequested: 100, slow: 1,
			requested: now, last: delivery{100, now, 2000000}}}
		if lead != 0 {
			c.clock = playClock{time.Duration(300-lead) * time.Second, now, now.Add(-time.Minute)}
		}
		got := c.choose("a", 101, c.top, 256000, 3*time.Second, now.Add(4*time.Second))
		if (lead == 78) != (got == 8500000) {
			t.Fatal(lead, got)
		}
	}
}
