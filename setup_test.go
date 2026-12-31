package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestGuidedSettings(t *testing.T) {
	t.Chdir(t.TempDir())
	const vpn = "100.64.0.42"
	for _, tt := range []struct{ ip, input, want string }{
		{"", "\n\n", "127.0.0.1:18098"},
		{vpn, "\n\n\n", "127.0.0.1:18098"},
		{vpn, "https://jellyfin.example.org\n2\n18121\n", "100.64.0.42:18121"},
		{vpn, "\n3\n\n", ""},
		{"", "\n65536\n", ""},
		{"", "\n0\n", ""},
		{"", "https://example.org/?api_key=private-test-input\n\n", ""},
		{"", "http://private-test-input@example.org/\n\n", ""},
		{"", "\n", ""},
	} {
		var out bytes.Buffer
		got, err := prompt(strings.NewReader(tt.input), &out, tt.ip)
		if strings.Contains(out.String()+fmt.Sprint(err), "private-test-input") {
			t.Fatal("private input reflected")
		}
		if tt.want == "" {
			if err == nil {
				t.Fatal("invalid settings accepted")
			}
			continue
		}
		if err != nil || got.Listen != tt.want {
			t.Fatal("unexpected listener", got.Listen, err)
		}
		if err := saveSettings(got); err != nil {
			t.Fatal(err)
		}
		if saved, e := loadSettings("gateway.json"); e != nil || saved != got {
			t.Fatal("settings did not round trip")
		}
	}
	if err := os.WriteFile("gateway.json", []byte(`{"listen":"localhost:8000","upstream":"http://localhost","unknown":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSettings("gateway.json"); err == nil {
		t.Fatal("unknown setting accepted")
	}
}

func TestSetupChecks(t *testing.T) {
	t.Chdir(t.TempDir())
	old := stateDir
	stateDir = "."
	t.Cleanup(func() { stateDir = old })
	var result string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/System/Info/Public" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected setup request")
		}
		if result == "redirect" {
			http.Redirect(w, r, "/other", 302)
			return
		}
		fmt.Fprint(w, result)
	}))
	defer server.Close()
	origin, _ := parseOrigin(server.URL)
	for _, result = range []string{"redirect", "<html>starting up</html>", `{"ProductName":"Jellyfin Server","Version":"12.4","StartupWizardCompleted":false}`, `{"ProductName":"another server","Version":"1","StartupWizardCompleted":true}`} {
		if checkSetup(origin) == nil {
			t.Fatal("invalid upstream passed")
		}
	}
	result = `{"ProductName":"Jellyfin Server","Version":"12.4","StartupWizardCompleted":true}`
	if err := checkSetup(origin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("policy.json", []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if checkSetup(origin) == nil {
		t.Fatal("invalid policy passed")
	}
	if files, _ := os.ReadDir("."); len(files) != 1 {
		t.Fatal("setup left files behind")
	}
}
