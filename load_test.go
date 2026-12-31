package main

import (
	"net/url"
	"os"
	"testing"
	"time"
)

func TestLoadLimits(t *testing.T) {
	for _, tc := range []struct {
		load                pressure
		rate, width, height int
	}{
		{pressure{}, 7616001, 1920, 1080},
		{pressure{Unpack: 1, Writes: 41015089}, 3500000, 1280, 720},
		{pressure{Unpack: 1, Subtitles: 1}, 3500000, 1280, 720},
		{pressure{Speed: 0.6}, 3500000, 1280, 720},
		{pressure{Encoders: 2, RecentSlow: true}, 1250000, 960, 540},
	} {
		q, _ := url.ParseQuery("VideoCodec=h264%2Chevc&VideoBitRate=7616001&MaxWidth=1920&MaxHeight=1080")
		limitMaster(q, tc.load)
		if num(q, "VideoBitrate") != tc.rate || num(q, "MaxWidth") != tc.width || num(q, "MaxHeight") != tc.height {
			t.Fatal(q)
		}
	}
	for _, s := range []string{"VideoCodec=h264&VideoBitrate=900000&MaxWidth=640&MaxHeight=360", "Static=true", "VideoCodec=h264&VideoBitrate=7616001&LiveStreamId=tv"} {
		q, _ := url.ParseQuery(s)
		old := q.Encode()
		limitMaster(q, pressure{CPU: 100})
		if old != q.Encode() {
			t.Fatal(q)
		}
	}
}

func TestStaleLoadIgnored(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("pressure.json", []byte(`{"cpu":95,"time":100}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !readPressure(time.Unix(101, 0)).busy() || readPressure(time.Unix(130, 0)).busy() {
		t.Fatal("load expiration")
	}
}
