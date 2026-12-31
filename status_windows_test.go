package main

import (
	"os"
	"testing"
	"time"
)

func TestWindowsStatusReader(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("status.json", []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open("status.json") // Blocks replacement until closed on Windows.
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() { time.Sleep(60 * time.Millisecond); reader.Close(); close(released) }()
	err = status(new(registry))
	<-released
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("status.json")
	if err != nil || string(b) == "previous" {
		t.Fatal("stale status after transient lock")
	}
}
