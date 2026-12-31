package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const segmentPath = "/Videos/item/hls1/main/0.ts?VideoCodec=h264&VideoBitrate=19616000&AllowVideoStreamCopy=false&PlaySessionId="

func testGateway(t *testing.T) (http.Handler, *registry) {
	t.Helper()
	t.Chdir(t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/Me" {
			if r.Header.Get("Authorization") != `MediaBrowser Token="test-value"` {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, "{\"Id\":\"user-1\"}")
			return
		}
		w.Header().Set("X-Test-Forward", r.Header.Get("X-Forwarded-For"))
		w.Header().Set("X-Test-Query", r.URL.RawQuery)
		if r.Method == "POST" {
			io.Copy(w, r.Body)
			return
		}
		if kind(r.URL.Path) == "segment" {
			w.Header().Set("Content-Length", "188")
			w.Write(make([]byte, 188))
			return
		}
		io.WriteString(w, "original")
	}))
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	reg := new(registry)
	return gateway(u, reg, netip.Addr{}), reg
}
func send(h http.Handler, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.2")
	r.Header.Set("X-Real-IP", "203.0.113.2")
	r.Header.Set("User-Agent", "Infuse/1.0")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestProxyIsolationAndPolicy(t *testing.T) {
	h, reg := testGateway(t)
	if err := os.WriteFile("policy.json", []byte("{\"users\":[\"user-1\"],\"devices\":[\"device\"],\"clients\":[\"Infuse\"],\"coldKbps\":1250,\"probe\":false}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"a&DeviceId=device&api_key=test-value", 1250000},
		{"b&DeviceId=device&api_key=wrong", 19616000},
		{"c&DeviceId=other&api_key=test-value", 19616000},
	} {
		w := send(h, segmentPath+tc.query)
		q, _ := url.ParseQuery(w.Header().Get("X-Test-Query"))
		if w.Code != 200 || num(q, "VideoBitrate") != tc.want || w.Header().Get("X-Test-Forward") == "203.0.113.2" {
			t.Fatal(w.Code, tc.want)
		}
	}
	if len(reg.active) != 1 || !reg.active["a"].c.disableProbes {
		t.Fatal("policy mismatch")
	}
	if err := os.WriteFile("policy.json", []byte("{\"enabled\":false}"), 0600); err != nil {
		t.Fatal(err)
	}
	send(h, segmentPath+"d")
	if len(reg.active) != 1 {
		t.Fatal("new session adapted while disabled")
	}
	if err := status(reg); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile("status.json")
	if !json.Valid(b) || bytes.Contains(b, []byte("test-value")) || bytes.Contains(b, []byte("device")) || bytes.Contains(b, []byte("PlaySessionId")) {
		t.Fatal("unsafe status")
	}
}
func TestProxyBypass(t *testing.T) {
	h, reg := testGateway(t)
	for _, path := range []string{"/Videos/item/stream?Static=true", "/Items/item/Download?x=y", "/Videos/item/master.m3u8?VideoCodec=hevc&VideoBitrate=9000000&PlaySessionId=foo", segmentPath + "live&LiveStreamId=x", segmentPath + "fmp4&SegmentContainer=mp4"} {
		w := send(h, path)
		if w.Code != 200 || w.Header().Get("X-Test-Query") != strings.SplitN(path, "?", 2)[1] {
			t.Fatal("unexpected rewrite", path)
		}
	}
	if len(reg.active) > 0 {
		t.Fatal("pass-through created sessions")
	}
	if err := os.WriteFile("policy.json", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	send(h, segmentPath+"e")
	if len(reg.active) > 0 {
		t.Fatal("invalid policy must pass through")
	}
}
func TestConcurrentPlayback(t *testing.T) {
	h, reg := testGateway(t)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := send(h, segmentPath+fmt.Sprint(i))
			if !strings.Contains(w.Header().Get("X-Test-Query"), "VideoBitrate=2500000") {
				t.Error("incorrect video bitrate")
			}
			reg.snapshot(time.Now())
		}()
	}
	wg.Wait()
	if len(reg.active) != 12 {
		t.Fatal("shared sessions", len(reg.active))
	}
	report := "{\"ItemId\":\"item\",\"PlaySessionId\":\"1\",\"IsPaused\":true,\"PositionTicks\":10000}"
	req := httptest.NewRequest("POST", "/Sessions/Playing/Progress", strings.NewReader(report))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Body.String() != report || !reg.active["1"].c.paused || reg.active["2"].c.paused {
		t.Fatal("playback isolation")
	}
	if len(reg.snapshot(time.Now().Add(11*time.Minute))) != 0 || len(reg.active) != 0 {
		t.Fatal("session expiry")
	}
}
func TestNonLocalPrefetch(t *testing.T) {
	for _, raw := range []string{"ftp://upstream", "https://us:pw@example.invalid", "http://host/sub", "http://host?x=y"} {
		if _, e := parseOrigin(raw); e == nil {
			t.Fatal("unexpected upstream")
		}
	}
	u, _ := parseOrigin("http://jellyfin:8096")
	r := httptest.NewRequest("GET", u.String()+"/Videos/id/hls1/main/1.ts?runtimeTicks=30000000&actualSegmentLengthTicks=30000000", nil)
	r = r.WithContext(context.WithValue(r.Context(), originKey{}, u))
	if n := nextRequest(r, 1, 2500000); n == nil || n.URL.Host != u.Host {
		t.Fatal("configured prefetch blocked")
	}
	r.URL.Host = "example.invalid"
	if nextRequest(r, 1, 2500000) != nil {
		t.Fatal("destination changed")
	}
}

func TestStatusNeedsSuccessfulMedia(t *testing.T) {
	t.Chdir(t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("outcome") {
		case "failed":
			http.NotFound(w, r)
		case "empty":
			w.WriteHeader(http.StatusOK)
		case "chunked":
			w.(http.Flusher).Flush()
			w.Write(make([]byte, 188))
		default:
			w.Header().Set("Content-Length", "188")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(make([]byte, 188))
		}
	}))
	defer upstream.Close()
	origin, _ := url.Parse(upstream.URL)
	reg := new(registry)
	proxy := gateway(origin, reg, netip.Addr{})
	for _, tc := range []struct {
		path        string
		code, count int
	}{
		{"a&outcome=failed", 404, 0},
		{"a&outcome=empty", 200, 0},
		{"a", 206, 1}, // Same session successfully retries.
		{"b&outcome=chunked", 200, 2},
	} {
		w := send(proxy, segmentPath+tc.path)
		if got := len(reg.snapshot(time.Now())); w.Code != tc.code || got != tc.count {
			t.Fatalf("%s: HTTP %d, %d active streams, want HTTP %d and %d", tc.path, w.Code, got, tc.code, tc.count)
		}
	}
	req := httptest.NewRequest("POST", "/Sessions/Playing/Stopped", strings.NewReader(`{"PlaySessionId":"a"}`))
	reg.report(req, true)
	if got := reg.snapshot(time.Now()); len(got) != 1 || got[0].Number != 2 {
		t.Fatal("stopped stream still active", got)
	}
	if len(reg.snapshot(time.Now().Add(91*time.Second))) != 0 {
		t.Fatal("stale stream still active")
	}
}

func TestPartialMediaDoesNotActivateStatus(t *testing.T) {
	r := httptest.NewRequest("GET", segmentPath+"short", nil)
	key, n := segmentKey(r, r.URL.Query())
	c := &controller{flow: flow{key: key, lastRequested: n, rate: 2500000}}
	resp := &http.Response{Request: r, ContentLength: 376, Body: io.NopCloser(bytes.NewReader(make([]byte, 188)))}
	c.headers(resp, r.URL.Query())
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if !c.mediaAt.IsZero() {
		t.Fatal("incomplete segment reported as active")
	}
}
