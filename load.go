package main

import (
	"encoding/json"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type pressure struct {
	Time                        int64
	CPU, Speed                  float64
	Unpack, Subtitles, Encoders int
	Writes, Reads, ReadOps      int64
	RecentSlow                  bool
}

func readPressure(now time.Time) pressure {
	var p pressure
	raw, err := os.ReadFile(statePath("pressure.json"))
	if err != nil || json.Unmarshal(raw, &p) != nil || now.Unix()-p.Time > 20 || p.Time > now.Unix()+1 {
		return localPressure(now)
	}
	if info, err := os.Stat(statePath("last-slow")); err == nil && now.Sub(info.ModTime()) < 3*time.Minute {
		p.RecentSlow = true
	}
	return p
}

func (p pressure) busy() bool {
	return p.RecentSlow || p.CPU >= 85 || p.Encoders >= 2 || (p.Speed > 0 && p.Speed < 1.05) ||
		(p.Unpack > 0 && (p.Writes > 8<<20 || p.Subtitles > 0)) || p.Writes > 30<<20
}

func adaptiveMaster(q url.Values) bool {
	rate := num(q, "VideoBitrate")
	if rate < 2000000 || rate > 50000000 || value(q, "PlaySessionId") == "" ||
		value(q, "LiveStreamId") != "" || (value(q, "SegmentLength") != "" && num(q, "SegmentLength") != 3) ||
		(value(q, "SegmentContainer") != "" && !strings.EqualFold(value(q, "SegmentContainer"), "ts")) {
		return false
	}
	return offersAVC(q)
}

func offersAVC(q url.Values) bool {
	for _, codec := range strings.Split(value(q, "VideoCodec"), ",") {
		if strings.EqualFold(strings.TrimSpace(codec), "h264") {
			return true
		}
	}
	return false
}

func (p pressure) startingRate(top int) int {
	if !p.busy() {
		return top
	}
	if (p.RecentSlow && (p.CPU >= 90 || p.Encoders >= 2)) || top < 1600000 {
		return min(top, 1250000)
	}
	return min(top, 3500000)
}

// Limit this segment alone. A future request still carries the dimensions
// negotiated by Infuse, so the encoder can go back up to the original size.
func setSegmentRate(q url.Values, rate int) {
	set(q, "VideoBitrate", strconv.Itoa(rate))
	w, h := 1920, 1080
	if rate < 6500000 {
		w, h = 1280, 720
	}
	if rate <= 1250000 {
		w, h = 960, 540
	}
	limitDimensions(q, w, h)
}
func limitDimensions(q url.Values, w, h int) {
	for key, ceiling := range map[string]int{"MaxWidth": w, "MaxHeight": h, "Width": w, "Height": h} {
		if size := num(q, key); size > ceiling || (size == 0 && strings.HasPrefix(key, "Max")) {
			set(q, key, strconv.Itoa(ceiling))
		}
	}
}

// Retain the old startup protection for streams we cannot adjust later.
func limitMaster(q url.Values, p pressure) bool {
	if !p.busy() || value(q, "LiveStreamId") != "" || num(q, "VideoBitrate") <= 0 || value(q, "VideoCodec") == "" ||
		(value(q, "SegmentContainer") != "" && !strings.EqualFold(value(q, "SegmentContainer"), "ts")) {
		return false
	}
	setSegmentRate(q, p.startingRate(num(q, "VideoBitrate")))
	log.Printf("load limit width=%d height=%d video=%d cpu=%.0f writes=%d encoders=%d speed=%.2f recentSlow=%v", num(q, "MaxWidth"), num(q, "MaxHeight"), num(q, "VideoBitrate"), p.CPU, p.Writes, p.Encoders, p.Speed, p.RecentSlow)
	return true
}
