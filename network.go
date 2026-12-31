package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
)

func optional(b *bool) string {
	if b == nil {
		return "default"
	}
	return strconv.FormatBool(*b)
}

type replayBody struct {
	io.Reader
	io.Closer
}

func observeInfo(r *http.Response, label string) {
	// Forward the original representation including fields unknown to us.
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body = replayBody{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
	var info struct {
		MediaSources []struct {
			Bitrate                                  int
			SupportsDirectPlay, SupportsDirectStream bool
			TranscodingURL                           string
		}
	}
	if err != nil || json.Unmarshal(b, &info) != nil || len(info.MediaSources) == 0 {
		return
	}
	m := info.MediaSources[0]
	log.Printf("%s offered source=%d direct=%v remux=%v hls=%v", label, m.Bitrate, m.SupportsDirectPlay, m.SupportsDirectStream, strings.Contains(m.TranscodingURL, ".m3u8"))
}
