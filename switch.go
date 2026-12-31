package main

import (
	"bytes"
	"context"
	"hash/crc32"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Limit the top of compatible phone presets to actual 1080p. Without
// MaxWidth Jellyfin can select 2560 pixels for Infuse's 20 Mbps preset.
func limitHD(q url.Values) {
	if num(q, "VideoBitrate") <= 8500000 || value(q, "LiveStreamId") != "" ||
		!offersAVC(q) ||
		(value(q, "SegmentContainer") != "" && !strings.EqualFold(value(q, "SegmentContainer"), "ts")) {
		return
	}
	limitDimensions(q, 1920, 1080)
}

// Prime only Jellyfin's local cache for this same authorized playback.
// Do not follow redirects, keep credentials on the configured upstream and bound the read.
type originalQuery struct{}

func nextRequest(req *http.Request, n, rate int) *http.Request {
	origin, ok := req.Context().Value(originKey{}).(*url.URL)
	if !ok {
		origin = &url.URL{Scheme: "http", Host: "127.0.0.1:8096"}
	}
	if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host ||
		path.Base(req.URL.Path) != strconv.Itoa(n)+".ts" || req.Method != "GET" {
		return nil
	}
	// Jellyfin seeks by runtimeTicks, independently of the segment filename.
	// Only predict the next URI on a regular three-second VOD timeline.
	q := req.URL.Query()
	if original, ok := req.Context().Value(originalQuery{}).(string); ok {
		var err error
		q, err = url.ParseQuery(original)
		if err != nil {
			return nil
		}
	}
	length := num(q, "actualSegmentLengthTicks")
	if n < 1 || n > 1000000 || length < 29000000 || length > 31000000 || num(q, "runtimeTicks") != n*length {
		return nil
	}
	target := n + 1
	set(q, "runtimeTicks", strconv.Itoa(target*length))
	warm := req.Clone(context.Background())
	warm.Body = nil
	warm.URL.Path = path.Dir(req.URL.Path) + "/" + strconv.Itoa(target) + ".ts"
	warm.URL.RawPath = ""
	setSegmentRate(q, rate)
	warm.URL.RawQuery = q.Encode()
	ua, _, _ := strings.Cut(req.UserAgent(), " JellyfinRate/")
	warm.Header.Set("User-Agent", ua+" JellyfinRate/"+strconv.Itoa(rate))
	return warm
}

type preparation struct {
	done    chan struct{}
	ok      bool
	elapsed time.Duration
}

// A request being launched is not evidence that a segment is cached.
// Publish the result only after reading a complete, successful TS body.
func prepareNext(req *http.Request, n, rate int) *preparation {
	warm := nextRequest(req, n, rate)
	if warm == nil {
		log.Printf("prepare n=%d skipped irregular timeline", n+1)
		return nil
	}
	p := &preparation{done: make(chan struct{})}
	go func() {
		defer close(p.done)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		started := time.Now()
		resp, err := upstreamTransport.RoundTrip(warm.WithContext(ctx))
		status := 0
		if err == nil {
			status = resp.StatusCode
			p.ok = completeSegment(resp)
			resp.Body.Close()
		}
		p.elapsed = time.Since(started)
		log.Printf("prepare n=%d video=%d status=%d ms=%d read=%v", n+1, rate, status, p.elapsed.Milliseconds(), p.ok)
	}()
	return p
}

func completeSegment(r *http.Response) bool {
	const limit = 16 << 20
	if r.StatusCode != 200 && r.StatusCode != 206 || r.ContentLength > limit {
		return false
	}
	if r.StatusCode == 206 && r.Header.Get("Content-Range") != "bytes 0-"+strconv.FormatInt(r.ContentLength-1, 10)+"/"+strconv.FormatInt(r.ContentLength, 10) {
		return false
	}
	n, err := io.Copy(io.Discard, io.LimitReader(r.Body, limit+1))
	return err == nil && n > 0 && n <= limit && n%188 == 0 && (r.ContentLength < 0 || n == r.ContentLength)
}

// Only the sequential upgrade request waits. Allow progress reports and
// seeks to run while the encoder starts. The upstream timeout bounds it.
func (c *controller) awaitPreparation(ctx context.Context, key string, n, top int) bool {
	c.Lock()
	p := c.warm
	wait := p != nil && c.key == key && !c.native && c.top == top && c.lastRequested+1 == n && c.pending > c.rate
	c.Unlock()
	if !wait {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-p.done:
		return true
	}
}

// Independent MPEG-TS encoders restart the 4-bit continuity counter for
// each PID. Offset the counters across a switch, keeping the original
// payload, timestamps and any gaps *within* a segment intact.
type splice struct {
	id, n int
	item  string
	at    time.Time
}
type transportState struct {
	sps          uint32
	n, rate      int
	last, offset map[uint16]byte
}

type transportBody struct {
	io.ReadCloser
	left          int64
	prev, current transportState
	buf           [188 * 128]byte
	pending       []byte
	scanned       bool
	commit        func(transportState)
}

func (c *controller) alignTransport(r *http.Response, key string, n, rate int) {
	generation := c.generation
	prev := c.transport
	if prev.n+1 != n {
		prev = transportState{}
	}
	s := transportState{n: n, rate: rate, last: make(map[uint16]byte)}
	if prev.last != nil && (prev.rate != rate || prev.offset != nil) {
		s.offset = make(map[uint16]byte)
		r.Header.Del("ETag")
		r.Header.Del("Content-MD5")
	}
	r.Body = &transportBody{ReadCloser: r.Body, left: r.ContentLength, prev: prev, current: s, commit: func(done transportState) {
		c.Lock()
		defer c.Unlock()
		if c.key == key && c.generation == generation && (n == c.lastRequested || n+1 == c.lastRequested && c.transport.n <= n) {
			if prev.last != nil && prev.rate != done.rate {
				item, _, _ := strings.Cut(key, "|")
				c.lastSplice = splice{c.lastSplice.id + 1, n, item, time.Now()}
				log.Printf("splice=%d n=%d from=%d to=%d tier=%d sps=%08x/%08x", c.lastSplice.id, n, prev.rate, done.rate, c.tier(done.rate), prev.sps, done.sps)
			}
			c.transport = done
		}
	}}
}

func (b *transportBody) Read(p []byte) (int, error) {
	if len(b.pending) == 0 {
		if b.left == 0 {
			return 0, io.EOF
		}
		block := b.buf[:min(int64(len(b.buf)), b.left)]
		n, err := io.ReadFull(b.ReadCloser, block)
		if err != nil {
			b.pending = block[:n]
			b.left = 0
			if n == 0 {
				return 0, err
			}
		} else {
			b.pending = block
			b.left -= int64(n)
			for len(block) > 0 {
				if block[0] != 0x47 {
					b.current.offset, b.current.last = nil, nil
					break
				}
				if b.current.last == nil {
					break
				}
				if !b.scanned && b.current.sps == 0 {
					b.current.sps = packetSPS(block[:188])
				}
				b.adjust(block[:188])
				block = block[188:]
			}
			b.scanned = true
			if b.left == 0 {
				b.commit(b.current)
			}
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// Best effort only. Fingerprint a complete AVC sequence parameter set
// in one TS payload. Zero means unknown (including split headers).
func packetSPS(packet []byte) uint32 {
	if packet[3]&0x10 == 0 {
		return 0
	}
	i := 4
	if packet[3]&0x20 != 0 {
		i += 1 + int(packet[4])
	}
	start := []byte{0, 0, 1}
	for i < len(packet) {
		n := bytes.Index(packet[i:], start)
		if n < 0 || i+n+3 >= len(packet) {
			return 0
		}
		i += n + 3
		if packet[i]&0x1f != 7 || packet[i]&0x80 != 0 {
			continue
		}
		if end := bytes.Index(packet[i:], start); end > 4 {
			return crc32.ChecksumIEEE(bytes.TrimRight(packet[i:i+end], "\x00"))
		}
	}
	return 0
}

func (b *transportBody) adjust(packet []byte) {
	pid := uint16(packet[1]&31)<<8 | uint16(packet[2])
	if pid == 8191 {
		return
	}
	cc := packet[3] & 15
	if b.current.offset != nil {
		delta, seen := b.current.offset[pid]
		if !seen {
			if last, ok := b.prev.last[pid]; ok {
				delta = (last + (packet[3] >> 4 & 1) - cc) & 15
			}
			b.current.offset[pid] = delta
		}
		cc = (cc + delta) & 15
		packet[3] = packet[3]&0xf0 | cc
	}
	b.current.last[pid] = cc
}
