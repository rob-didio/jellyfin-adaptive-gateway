package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type settings struct {
	Listen   string `json:"listen"`
	Upstream string `json:"upstream"`
}

func loadSettings(path string) (settings, error) {
	var s settings
	f, err := os.Open(path)
	if err != nil {
		return s, errors.New("cannot open gateway settings. Run setup first")
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(any)) != io.EOF || s.Listen == "" || s.Upstream == "" {
		return settings{}, errors.New("invalid gateway settings. Run setup again")
	}
	return s, nil
}

// Readers on Windows can temporarily block replacement. Keep the last complete
// file available until the rename succeeds. Never block a playback request.
func replaceFile(src, dst string) error {
	for i := 0; ; i++ {
		err := os.Rename(src, dst)
		if err == nil || runtime.GOOS != "windows" || i >= 5 ||
			(!errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.Errno(32))) {
			return err
		}
		time.Sleep(time.Duration(10<<i) * time.Millisecond)
	}
}

func saveSettings(s settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(".", "gateway-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return replaceFile(f.Name(), "gateway.json")
}

func tailscaleIP() string {
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || !strings.HasPrefix(strings.ToLower(i.Name), "tailscale") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, raw := range addrs {
			p, e := netip.ParsePrefix(raw.String())
			if e == nil && netip.MustParsePrefix("100.64.0.0/10").Contains(p.Addr()) {
				return p.Addr().String()
			}
		}
	}
	return ""
}

func prompt(in io.Reader, out io.Writer, vpn string) (settings, error) {
	input := bufio.NewScanner(in)
	ask := func(label, def string) (string, error) {
		fmt.Fprintf(out, "%s [%s]: ", label, def)
		if !input.Scan() {
			return "", errors.New("setup cancelled")
		}
		v := strings.TrimSpace(input.Text())
		if v == "" {
			v = def
		}
		return v, nil
	}
	fmt.Fprintln(out, "Press Enter for each default. Never enter passwords or API keys.")
	upstream, err := ask("Jellyfin server URL", "http://127.0.0.1:8096")
	if err != nil {
		return settings{}, err
	}
	if _, err = parseOrigin(upstream); err != nil {
		return settings{}, err
	}
	host := "127.0.0.1"
	if vpn != "" {
		fmt.Fprintln(out, "1. This computer only (also suitable behind a reverse proxy)")
		fmt.Fprintln(out, "2. Tailscale address only. Devices allowed by your tailnet rules can reach Jellyfin.")
		choice, err := ask("Access", "1")
		if err != nil {
			return settings{}, err
		}
		switch choice {
		case "2":
			host = vpn
		case "1":
		default:
			return settings{}, errors.New("choose 1 or 2")
		}
	} else {
		fmt.Fprintln(out, "Using local access. No active Tailscale IPv4 interface detected.")
	}
	port, err := ask("Gateway port", "18098")
	if err != nil {
		return settings{}, err
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return settings{}, errors.New("choose a port from 1 to 65535")
	}
	return settings{net.JoinHostPort(host, strconv.Itoa(int(n))), upstream}, nil
}

// Probe only the fixed upstream. No tokens, redirects or server-specific fields
// are logged. Shutdown and startup pages may also return HTTP 200.
func checkOrigin(origin *url.URL) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.JoinPath("System", "Info", "Public").String(), nil)
	if err != nil {
		return errors.New("invalid Jellyfin URL")
	}
	resp, err := upstreamTransport.RoundTrip(req)
	if err != nil {
		return errors.New("cannot reach Jellyfin. Check the URL, network and HTTPS certificate")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Jellyfin server info returned HTTP %d. Check the upstream address and any proxy redirects", resp.StatusCode)
	}
	var info struct {
		ProductName, Version   string
		StartupWizardCompleted bool
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info) != nil ||
		!strings.Contains(strings.ToLower(info.ProductName), "jellyfin") || info.Version == "" {
		return errors.New("expected Jellyfin server info. Check the URL and wait for Jellyfin to finish starting")
	}
	if !info.StartupWizardCompleted {
		return errors.New("finish the Jellyfin setup wizard first")
	}
	return nil
}

func checkSetup(origin *url.URL) error {
	if _, err := readPolicy(); err != nil {
		return errors.New("cannot read policy.json. Check its fields, values and permissions")
	}
	f, err := os.CreateTemp(stateDir, "check-*.tmp")
	if err != nil {
		return errors.New("choose a writable state directory")
	}
	if err = f.Close(); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err = os.Remove(f.Name()); err != nil {
		return errors.New("cannot remove test file in state directory")
	}
	return checkOrigin(origin)
}

func printAddress(addr string) {
	host, _, _ := net.SplitHostPort(addr)
	if ip, err := netip.ParseAddr(host); err == nil && !ip.IsUnspecified() {
		fmt.Printf("Gateway URL: http://%s\n", addr)
		if ip.IsLoopback() {
			fmt.Println("Local access only. A phone needs a private address or reverse proxy.")
		}
	}
	if dir, err := filepath.Abs(stateDir); err == nil {
		fmt.Println("Private state directory:", dir)
	}
}
