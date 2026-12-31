package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Tailscale Serve supplies a PROXY v1 line ahead of the HTTP request on
// this loopback socket. Only trust this address, never client-supplied XFF.
type tailListener struct{ net.Listener }
type tailConn struct {
	net.Conn
	peer   net.Addr
	reader *bufio.Reader
}

func (c *tailConn) Read(b []byte) (int, error) { return c.reader.Read(b) }
func (c *tailConn) RemoteAddr() net.Addr       { return c.peer }
func parsePeer(line string) (net.Addr, error) {
	f := strings.Fields(line)
	bad := errors.New("invalid Tailscale proxy header")
	if len(f) != 6 || f[0] != "PROXY" || (f[1] != "TCP4" && f[1] != "TCP6") {
		return nil, bad
	}
	addr, e := netip.ParseAddr(f[2])
	if e != nil {
		return nil, bad
	}
	addr = addr.Unmap()
	if !netip.MustParsePrefix("100.64.0.0/10").Contains(addr) && !netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(addr) {
		return nil, bad
	}
	port, e := strconv.ParseUint(f[4], 10, 16)
	if e != nil {
		return nil, bad
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(addr, uint16(port))), nil
}
func (l tailListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		r := bufio.NewReaderSize(c, 128)
		line, err := r.ReadSlice('\n')
		if err == nil {
			if peer, e := parsePeer(string(line)); e == nil {
				c.SetReadDeadline(time.Time{})
				return &tailConn{c, peer, r}, nil
			}
		}
		c.Close()
	}
}

// Preserve the user's selected ceiling. A limit here would stick for the
// entire session, even if the server or connection subsequently recovers.
func observeProfile(r *http.Request) {
	if r.Method != http.MethodPost || r.Body == nil || r.ContentLength <= 0 || r.ContentLength > 512*1024 || r.Header.Get("Content-Encoding") != "" {
		return
	}
	b, e := io.ReadAll(r.Body)
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(b))
	if e != nil {
		return
	}
	var dto struct {
		MaxStreamingBitrate                  int
		EnableTranscoding                    *bool
		EnableDirectPlay, EnableDirectStream *bool
		DeviceProfile                        struct {
			MaxStreamingBitrate int
		}
	}
	if json.Unmarshal(b, &dto) != nil {
		return
	}
	log.Printf("profile bitrate=%d deviceLimit=%d direct=%v remux=%v transcode=%v", dto.MaxStreamingBitrate, dto.DeviceProfile.MaxStreamingBitrate, optional(dto.EnableDirectPlay), optional(dto.EnableDirectStream), optional(dto.EnableTranscoding))
}

// Jellyfin 12.4 repeats the top resolution in the master even when the
// encoder scales down. Ask for actual declarations at mobile-friendly rates.
func correctSizes(r *http.Response, b []byte) []byte {
	if bytes.Count(b, []byte("#EXT-X-STREAM-INF:")) != 3 {
		return b
	}
	lines := strings.Split(string(b), "\n")
	index := 0
	for i, line := range lines {
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF:") || i+1 >= len(lines) {
			continue
		}
		index++
		if index > 3 {
			return b
		}
		if index == 1 {
			continue
		}
		check := r.Request.Clone(r.Request.Context())
		q := check.URL.Query()
		top := num(q, "VideoBitrate")
		if top < 1000000 {
			return b
		}
		rate := rateSteps(top)[index-1]
		set(q, "VideoBitrate", strconv.Itoa(rate))
		set(q, "EnableAdaptiveBitrateStreaming", "false")
		check.URL.RawQuery = q.Encode()
		check.Body = nil
		resp, err := upstreamTransport.RoundTrip(check)
		if err != nil {
			continue
		}
		single, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || bytes.Count(single, []byte("#EXT-X-STREAM-INF:")) != 1 {
			return b
		}
		singleLines := strings.Split(string(single), "\n")
		for j, decl := range singleLines {
			if strings.HasPrefix(decl, "#EXT-X-STREAM-INF:") && j+1 < len(singleLines) {
				lines[i] = decl
				lines[i+1] = singleLines[j+1]
				break
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func value(q url.Values, key string) string {
	for k := range q {
		if strings.EqualFold(k, key) {
			return q.Get(k)
		}
	}
	return ""
}
func set(q url.Values, key, val string) {
	for k := range q {
		if strings.EqualFold(k, key) {
			delete(q, k)
		}
	}
	q.Set(key, val)
}
func num(q url.Values, key string) int { v, _ := strconv.Atoi(value(q, key)); return v }
func kind(path string) string {
	path = strings.ToLower(path)
	switch {
	case strings.HasSuffix(path, "/playbackinfo"):
		return "info"
	case strings.HasSuffix(path, "/master.m3u8"):
		return "master"
	case strings.HasSuffix(path, ".m3u8"):
		return "playlist"
	case strings.Contains(path, "/hls") || strings.HasSuffix(path, ".m4s"):
		return "segment"
	case strings.Contains(path, "/videos/") && (strings.Contains(path, "/stream") || strings.Contains(path, "/original")):
		return "file"
	case strings.HasSuffix(path, "/download"):
		return "download"
	case strings.HasSuffix(path, "/playing"):
		return "start"
	case strings.HasSuffix(path, "/playing/stopped"):
		return "stop"
	case strings.HasSuffix(path, "/playing/progress"):
		return "progress"
	}
	return ""
}
