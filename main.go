package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

//go:embed VERSION
var version string

type originKey struct{}
type sessionKey struct{}

var upstreamTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.ResponseHeaderTimeout = 90 * time.Second
	return t
}()

func parseOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("upstream must be a bare HTTP(S) origin without credentials, query or base path")
	}
	u.Path = ""
	return u, nil
}
func gateway(origin *url.URL, reg *registry, trusted netip.Addr) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport:    upstreamTransport,
		ErrorLog:     log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) { http.Error(w, "Jellyfin unavailable", 502) },
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(origin)
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.SetXForwarded()
			p.Out.Header.Del("X-Real-IP")
			if remote, err := netip.ParseAddrPort(p.In.RemoteAddr); err == nil && trusted.IsValid() && remote.Addr().Unmap() == trusted {
				if ip, err := netip.ParseAddr(p.In.Header.Get("X-Real-IP")); err == nil {
					p.Out.Header.Set("X-Forwarded-For", ip.String())
					if p.In.Header.Get("X-Forwarded-Proto") == "https" {
						p.Out.Header.Set("X-Forwarded-Proto", "https")
					}
				}
			}
			typ := kind(p.In.URL.Path)
			if typ == "progress" || typ == "stop" {
				reg.report(p.Out, typ == "stop")
				return
			}
			if p.In.Method != "GET" || !strings.HasPrefix(strings.ToLower(p.In.URL.Path), "/videos/") {
				return
			}
			q := p.Out.URL.Query()
			if typ != "segment" && typ != "master" && typ != "playlist" {
				return
			}
			if !adaptiveMaster(q) || (typ == "segment" && !strings.HasSuffix(p.In.URL.Path, ".ts")) {
				return
			}
			c := reg.selectStream(p.Out, origin, value(q, "PlaySessionId"), true)
			if c == nil {
				return
			}
			ctx := context.WithValue(p.Out.Context(), originKey{}, origin)
			ctx = context.WithValue(ctx, sessionKey{}, c)
			p.Out = p.Out.WithContext(ctx)
			switch typ {
			case "master":
				limitHD(q)
				set(q, "EnableAdaptiveBitrateStreaming", "true")
				set(q, "AllowVideoStreamCopy", "false")
				if value(q, "AudioCodec") != "" {
					set(q, "AllowAudioStreamCopy", "false")
				}
				p.Out.URL.RawQuery = q.Encode()
				p.Out.Header.Set("Accept-Encoding", "identity")
			case "playlist":
				p.Out.Header.Set("Accept-Encoding", "identity")
			case "segment":
				key, _ := c.streamKey(p.Out, q)
				if key == "" {
					return
				}
				selected := c.selectRate(p.Out, q)
				br := num(q, "VideoBitrate")
				suffix := ""
				if selected != br || br > 8500000 {
					p.Out = p.Out.WithContext(context.WithValue(ctx, originalQuery{}, p.Out.URL.RawQuery))
					suffix = c.segmentBounds(q, key, selected)
					p.Out.URL.RawQuery = q.Encode()
				}
				p.Out.Header.Set("User-Agent", fmt.Sprintf("%s JellyfinRate/%d%s", p.In.UserAgent(), selected, suffix))
			}
		},
		ModifyResponse: func(r *http.Response) error {
			c, _ := r.Request.Context().Value(sessionKey{}).(*controller)
			if c == nil {
				return nil
			}
			q := r.Request.URL.Query()
			switch kind(r.Request.URL.Path) {
			case "playlist":
				c.measurePlaylist(r, q, time.Now())
			case "segment":
				if r.StatusCode == 200 || r.StatusCode == 206 {
					c.headers(r, q)
				}
			case "master":
				if r.StatusCode != 200 || r.Header.Get("Content-Encoding") != "" || r.Body == nil {
					return nil
				}
				b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				if err != nil {
					return err
				}
				if len(b) >= 1<<20 {
					r.Body = replayBody{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
					return nil
				}
				r.Body.Close()
				b = correctSizes(r, b)
				c.rememberMaster(r.Request, b)
				r.Body = io.NopCloser(bytes.NewReader(b))
				r.ContentLength = int64(len(b))
				r.Header.Set("Content-Length", fmt.Sprint(len(b)))
				r.Header.Del("ETag")
			}
			return nil
		},
	}
	return proxy
}

func status(reg *registry) error {
	now := time.Now()
	p, err := readPolicy()
	data, _ := json.Marshal(map[string]any{"updated": now.Unix(), "policyValid": err == nil, "enabled": p.Enabled, "cpu": readPressure(now).CPU, "streams": reg.snapshot(now)})
	f, e := os.CreateTemp(stateDir, "status-*.tmp")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return replaceFile(f.Name(), statePath("status.json"))
}

func run() error {
	addr := flag.String("listen", "127.0.0.1:18098", "listen address (private HTTP)")
	upstream := flag.String("upstream", "http://127.0.0.1:8096", "Jellyfin origin")
	dir := flag.String("state", "state", "directory for policy.json and status.json")
	tail := flag.Bool("tailscale-proxy", false, "expect Tailscale PROXY v1 on loopback")
	trusted := flag.String("trusted-proxy", "", "one trusted HTTP proxy IP overwriting X-Real-IP")
	setup := flag.Bool("setup", false, "guide setup and save gateway.json in the working directory")
	config := flag.String("config", "", "load listen and upstream from a settings file")
	check := flag.Bool("check", false, "check port, state directory, policy and Jellyfin, then exit")
	showVersion := flag.Bool("version", false, "print the gateway version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(strings.TrimSpace(version))
		return nil
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments. Run with -help for options")
	}
	if *setup || *config != "" {
		conflict := false
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "upstream" || f.Name == "listen" {
				conflict = true
			}
		})
		if conflict || (*setup && (*config != "" || *check || *tail || *trusted != "")) {
			return fmt.Errorf("use -setup on its own, or use -config instead of -listen and -upstream")
		}
		var s settings
		var err error
		if *setup {
			s, err = prompt(os.Stdin, os.Stdout, tailscaleIP())
		} else {
			s, err = loadSettings(*config)
		}
		if err != nil {
			return err
		}
		*addr, *upstream = s.Listen, s.Upstream
	}
	origin, err := parseOrigin(*upstream)
	if err != nil {
		return err
	}
	var peer netip.Addr
	if *trusted != "" {
		peer, err = netip.ParseAddr(*trusted)
		if err != nil || *tail {
			return fmt.Errorf("invalid or conflicting proxy options")
		}
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil || port == "" || port == "0" {
		return fmt.Errorf("use -listen with a valid host and port")
	}
	if *tail && host != "127.0.0.1" {
		return fmt.Errorf("PROXY mode requires 127.0.0.1")
	}
	if port == origin.Port() && (host == origin.Hostname() || host == "0.0.0.0" || host == "::" || origin.Hostname() == "localhost") {
		return fmt.Errorf("choose a different listening port")
	}
	stateDir = *dir
	if err = os.MkdirAll(stateDir, 0700); err != nil {
		return err
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("cannot listen on this address. Check the network interface or choose a different free port")
	}
	defer l.Close()
	if *setup || *check {
		if err := checkSetup(origin); err != nil {
			return err
		}
		if *setup {
			if err := saveSettings(settings{*addr, *upstream}); err != nil {
				return fmt.Errorf("cannot save gateway.json. Choose a writable folder")
			}
			fmt.Println("Settings saved to gateway.json.")
		}
		fmt.Println("Checks passed. Jellyfin is ready, the port is available and the state directory is writable.")
		if !*tail {
			printAddress(*addr)
		}
		return nil
	}
	if *tail {
		l = tailListener{l}
	}
	reg := new(registry)
	if err = status(reg); err != nil {
		return err
	}
	if _, err := readPolicy(); err != nil {
		log.Print("Policy invalid: new streams will pass through")
	}
	srv := &http.Server{Handler: gateway(origin, reg, peer), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		tick := time.NewTicker(4 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				srv.Close()
				return
			case <-tick.C:
				if err := status(reg); err != nil {
					log.Print("cannot update status.json")
				}
			}
		}
	}()
	log.Printf("Adaptive Gateway %s listening on %s", strings.TrimSpace(version), l.Addr())
	if !*tail && *config != "" {
		printAddress(*addr)
	}
	log.Print("Press Ctrl+C to stop the gateway")
	if err = srv.Serve(l); err == http.ErrServerClosed {
		return nil
	}
	return err
}
func main() {
	log.SetFlags(log.Ltime | log.LUTC)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
