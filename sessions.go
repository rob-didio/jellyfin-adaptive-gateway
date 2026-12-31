package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var stateDir string

func statePath(file string) string { return filepath.Join(stateDir, file) }

// This file only selects playback behavior. Jellyfin always authenticates the request.
type policy struct {
	Enabled  bool
	ColdKbps int
	Probe    bool
	Users    []string
	Devices  []string
	Clients  []string
}

func readPolicy() (policy, error) {
	p := policy{Enabled: true, ColdKbps: 2500, Probe: true}
	b, err := os.ReadFile(statePath("policy.json"))
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return policy{}, err
	}
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || p.ColdKbps != 1250 && p.ColdKbps != 2500 && p.ColdKbps != 3500 || !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return policy{}, fmt.Errorf("invalid policy.json")
	}
	return p, nil
}
func permits(list []string, id string) bool {
	for _, v := range list {
		if id != "" && strings.EqualFold(strings.TrimSpace(v), id) {
			return true
		}
	}
	return len(list) == 0
}

type stream struct {
	c      *controller
	number int
	last   time.Time
	device [32]byte
}
type registry struct {
	sync.Mutex
	next   int
	active map[string]*stream
}
type streamView struct {
	Number      int  `json:"number"`
	VideoKbps   int  `json:"videoKbps"`
	LeadSeconds int  `json:"leadSeconds"`
	AgeSeconds  int  `json:"ageSeconds"`
	Paused      bool `json:"paused"`
	Trial       bool `json:"trial"`
}

func (reg *registry) prune(now time.Time) {
	for k, s := range reg.active {
		if now.Sub(s.last) > 10*time.Minute {
			delete(reg.active, k)
		}
	}
}
func (reg *registry) snapshot(now time.Time) []streamView {
	reg.Lock()
	defer reg.Unlock()
	reg.prune(now)
	views := []streamView{}
	for _, s := range reg.active {
		c := s.c
		c.Lock()
		age := now.Sub(c.mediaAt)
		if c.rate > 0 && !c.native && !c.stopped && !c.mediaAt.IsZero() && age < 90*time.Second {
			v := streamView{s.number, c.rate / 1000, int(c.lead(c.lastRequested, now, 3*time.Second).Seconds()), max(0, int(age.Seconds())), c.paused, c.trialFrom != 0}
			views = append(views, v)
		}
		c.Unlock()
	}
	return views
}

var authField = regexp.MustCompile("(?i)(?:^|[, ])(DeviceId|Token|Client)=\"([^\"]+)\"")

func identity(r *http.Request) (device, token, client string) {
	q := r.URL.Query()
	device = value(q, "DeviceId")
	token = value(q, "api_key")
	if token == "" {
		token = r.Header.Get("X-Emby-Token")
	}
	if token == "" {
		token = r.Header.Get("X-MediaBrowser-Token")
	}
	for _, key := range []string{"Authorization", "X-Emby-Authorization", "X-MediaBrowser-Authorization"} {
		for _, m := range authField.FindAllStringSubmatch(r.Header.Get(key), -1) {
			switch strings.ToLower(m[1]) {
			case "deviceid":
				if device == "" {
					device = m[2]
				}
			case "client":
				client = m[2]
			case "token":
				if token == "" {
					token = m[2]
				}
			}
		}
	}
	if client == "" {
		client = strings.SplitN(r.UserAgent(), "/", 2)[0]
	}
	return
}
func userAllowed(ctx context.Context, origin *url.URL, token string, users []string) bool {
	if len(users) == 0 {
		return true
	}
	if token == "" || strings.ContainsAny(token, "\"\\\r\n") {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", origin.JoinPath("Users", "Me").String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+token+`"`)
	res, err := upstreamTransport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var u struct{ Id string }
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&u) != nil {
		return false
	}
	id := strings.ReplaceAll(u.Id, "-", "")
	for _, allowed := range users {
		if id != "" && strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(allowed), "-", ""), id) {
			return true
		}
	}
	return false
}

// Never hold the registry lock across a network call. Each controller owns
// one play session. Only immutable copies of link history cross sessions.
func (reg *registry) selectStream(r *http.Request, origin *url.URL, id string, create bool) *controller {
	if id == "" || len(id) > 128 {
		return nil
	}
	now := time.Now()
	reg.Lock()
	if s := reg.active[id]; s != nil && now.Sub(s.last) < 10*time.Minute {
		s.last = now
		reg.Unlock()
		return s.c
	}
	reg.Unlock()
	if !create {
		return nil
	}
	p, err := readPolicy()
	if err != nil || !p.Enabled {
		return nil
	}
	device, token, client := identity(r)
	if !permits(p.Devices, device) || !permits(p.Clients, client) || !userAllowed(r.Context(), origin, token, p.Users) {
		return nil
	}
	reg.Lock()
	defer reg.Unlock()
	if reg.active == nil {
		reg.active = map[string]*stream{}
	}
	reg.prune(now)
	if s := reg.active[id]; s != nil {
		return s.c
	}
	if len(reg.active) >= 256 {
		return nil
	}
	c := &controller{coldLimit: p.ColdKbps * 1000, disableProbes: !p.Probe}
	var hash [32]byte
	if device != "" && token != "" {
		hash = sha256.Sum256([]byte(device + "\x00" + token))
		var prev *stream
		for _, s := range reg.active {
			if s.device == hash && (prev == nil || s.last.After(prev.last)) {
				prev = s
			}
		}
		if prev != nil {
			old := prev.c
			old.Lock()
			c.linkMemory = old.linkMemory
			c.media = append(measurements(nil), old.media...)
			c.nextProbe = old.nextProbe
			c.restarts = old.restarts
			old.Unlock()
		}
	}
	reg.next++
	reg.active[id] = &stream{c, reg.next, now, hash}
	return c
}

// Decode a bounded copy, leaving the original playback report available to Jellyfin.
func (reg *registry) report(r *http.Request, stop bool) {
	if r.Method != "POST" || r.Body == nil || r.ContentLength <= 0 || r.ContentLength > 128<<10 || r.Header.Get("Content-Encoding") != "" {
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 128<<10))
	r.Body = replayBody{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
	var report struct{ PlaySessionId string }
	if err != nil || json.Unmarshal(b, &report) != nil || report.PlaySessionId == "" {
		return
	}
	reg.Lock()
	s := reg.active[report.PlaySessionId]
	if s != nil {
		s.last = time.Now()
	}
	reg.Unlock()
	if s == nil {
		return
	}
	if stop {
		s.c.Lock()
		s.c.paused = true
		s.c.stopped = true
		s.c.clock = playClock{}
		s.c.Unlock()
	} else {
		copy := r.Clone(r.Context())
		copy.Body = io.NopCloser(bytes.NewReader(b))
		s.c.progress(copy, time.Now())
	}
}
