//go:build !windows && !linux

package main

func counters() (uint64, uint64) { return 0, 0 }
