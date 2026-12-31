package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPacedRecovery(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, scenario := range []string{"steady", "paused", "short", "stale", "busy", "wrong"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now()
			const key = "/videos/ab/hls1/main|s"
			const top = 19616000
			c := withMedia(now, 2700000)
			if c.choose(key, 539, top, 256000, 3*time.Second, now) != 1250000 {
				t.Fatal("unexpected start")
			}
			for n := 540; n <= 569; n++ {
				c.last = delivery{n - 1, now, 596400}
				now = now.Add(3 * time.Second)
				cpu := 60
				if scenario == "busy" {
					cpu = 95
				}
				if err := os.WriteFile("pressure.json", []byte(fmt.Sprintf(`{"cpu":%d,"time":%d,"speed":3.3,"encoders":1}`, cpu, now.Unix())), 0600); err != nil {
					t.Fatal(err)
				}
				if n%3 == 0 && (scenario != "stale" || n < 552) {
					item := "a-b"
					if scenario == "wrong" {
						item = "other"
					}
					lead := 84
					if scenario == "short" {
						lead = 10
					}
					body := fmt.Sprintf(`{"ItemId":"%s","PlaySessionId":"s","PositionTicks":%d,"IsPaused":%t}`, item, (n*3-lead)*10000000, scenario == "paused")
					r, _ := http.NewRequest("POST", "http://localhost/Sessions/Playing/Progress", strings.NewReader(body))
					c.progress(r, now)
					out, _ := io.ReadAll(r.Body)
					if string(out) != body {
						t.Fatal("progress payload changed")
					}
				}
				rate := c.choose(key, n, top, 256000, 3*time.Second, now)
				if rate != 1250000 || c.pending != 0 {
					t.Fatal("speculative upgrade", n)
				}
			}
			lead := c.lead(570, now, 3*time.Second)
			if scenario == "steady" && lead < 70*time.Second {
				t.Fatal("missed steady progress", lead)
			}
			if (scenario == "paused" || scenario == "wrong" || scenario == "stale") && lead != 0 {
				t.Fatal("untrusted progress", lead)
			}
		})
	}
}
