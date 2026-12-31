package main

import (
	"fmt"
	"os"
)

func counters() (uint64, uint64) {
	f, e := os.Open("/proc/stat")
	if e != nil {
		return 0, 0
	}
	defer f.Close()
	var user, nice, system, idle, wait, irq, soft, steal uint64
	if _, e = fmt.Fscanf(f, "cpu %d %d %d %d %d %d %d %d", &user, &nice, &system, &idle, &wait, &irq, &soft, &steal); e != nil {
		return 0, 0
	}
	return idle + wait, user + nice + system + idle + wait + irq + soft + steal
}
