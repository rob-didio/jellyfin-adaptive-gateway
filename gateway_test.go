package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOriginal(t *testing.T) {
	in := `{"DeviceProfile":{"TranscodingProfiles":[{"Protocol":"hls","Type":"Video"}]}}`
	r, _ := http.NewRequest("POST", "http://localhost/Items/x/PlaybackInfo", strings.NewReader(in))
	q := r.URL.Query()
	observeProfile(r)
	if len(q) != 0 {
		t.Fatal("changed original")
	}
	for _, n := range []int{0, 1024, 1<<20 + 128} {
		raw := bytes.Repeat([]byte("a"), n)
		resp := &http.Response{Body: io.NopCloser(bytes.NewReader(raw))}
		observeInfo(resp, "test")
		b, err := io.ReadAll(resp.Body)
		if err != nil || !bytes.Equal(b, raw) {
			t.Fatal("changed profile response")
		}
	}
}
func TestPacing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &pacedBody{io.NopCloser(strings.NewReader("abc")), ctx, &linkProbe{}, time.Now().Add(time.Second)}
	if _, err := io.ReadAll(r); err != context.Canceled {
		t.Fatal("did not stop")
	}
	r.end = time.Now().Add(-time.Second)
	r.ReadCloser = io.NopCloser(strings.NewReader("xyz"))
	if b, err := io.ReadAll(r); err != nil || string(b) != "xyz" {
		t.Fatal("did not release")
	}
}

func TestPeer(t *testing.T) {
	for text, expected := range map[string]string{
		"PROXY TCP4 100.64.0.11 100.64.0.12 1122 8096\r\n":           "100.64.0.11:1122",
		"PROXY TCP6 fd7a:115c:a1e0::1 fd7a:115c:a1e0::2 45 8096\r\n": "[fd7a:115c:a1e0::1]:45",
		"GET /health HTTP/1.1\r\n":                                   "",
		"PROXY TCP4 192.0.2.1 100.64.0.12 45 8096\r\n":               "",
	} {
		peer, e := parsePeer(text)
		if expected == "" && e == nil || expected != "" && (e != nil || peer.String() != expected) {
			t.Fatal(text)
		}
	}
}

func TestMobileProfile(t *testing.T) {
	profile := `"DeviceProfile":{"TranscodingProfiles":[{"Protocol":"hls","Type":"Video"}]}`
	for _, tc := range []struct {
		input, query string
	}{
		{"{" + profile + "}", ""},
		{"{" + profile + "}", "maxstreamingbitrate=2000000"},
		{"{" + profile + `,"MaxStreamingBitrate":20000000}`, ""},
		{"{" + profile + `,"EnableTranscoding":false}`, ""},
		{"{" + profile + "}", "EnableTranscoding=false"},
		{"{}", ""},
		{"invalid", ""},
	} {
		r, _ := http.NewRequest("POST", "http://localhost/Items/x/PlaybackInfo?"+tc.query, strings.NewReader(tc.input))
		observeProfile(r)
		if r.URL.RawQuery != tc.query {
			t.Fatal("changed the requested streaming ceiling")
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != tc.input {
			t.Fatal("request changed")
		}
	}
}

func TestQuery(t *testing.T) {
	q := url.Values{"VideoBitRate": {"100"}, "videobitrate": {"300"}, "Other": {"value"}}
	set(q, "VideoBitrate", "200")
	if num(q, "videoBitRate") != 200 || len(q) != 2 || q.Get("Other") != "value" {
		t.Fatal("query preservation")
	}
	for path, expected := range map[string]string{
		"/Videos/id/master.m3u8": "master", "/Videos/id/hls1/main/1.ts": "segment",
		"/Videos/id/stream.mkv": "file", "/users/authenticatebyname": "", "/Items/id/PlaybackInfo": "info",
	} {
		if kind(path) != expected {
			t.Fatal(path)
		}
	}
}
