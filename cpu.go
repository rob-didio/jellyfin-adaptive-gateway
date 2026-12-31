package main

import (
	"sync"
	"time"
)

var systemCPU struct {
	sync.Mutex
	idle, total uint64
	latest      pressure
}

func localPressure(now time.Time) pressure {
	if stateDir == "" {
		return pressure{}
	}
	s := &systemCPU
	s.Lock()
	defer s.Unlock()
	if now.Unix()-s.latest.Time < 4 {
		return s.latest
	}
	idle, total := counters()
	if total == 0 {
		return pressure{}
	}
	var cpu float64
	if s.total > 0 && total > s.total && idle >= s.idle {
		cpu = 100 * (1 - min(1, float64(idle-s.idle)/float64(total-s.total)))
	}
	s.idle, s.total = idle, total
	s.latest = pressure{Time: now.Unix(), CPU: cpu}
	return s.latest
}
