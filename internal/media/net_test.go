package media

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedIPAndCheckPublicHTTPURL(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"192.0.2.1",
		"198.18.0.1",
		"240.0.0.1",
		"::1",
		"fe80::1",
		"fc00::1",
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.1",
		"64:ff9b::10.0.0.1",
		"2001:db8::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%q) = false, want true", s)
		}
	}
	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		if IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%q) = true, want false", s)
		}
	}
	if !IsBlockedIP(nil) {
		t.Error("IsBlockedIP(nil) = false, want true")
	}

	if err := CheckPublicHTTPURL("https://example.com/a.gif"); err != nil {
		t.Errorf("CheckPublicHTTPURL(valid) = %v, want nil", err)
	}
	for _, bad := range []string{
		"file:///etc/passwd",
		"ftp://example.com/a",
		"https:///missing-host",
		"://bad",
	} {
		if err := CheckPublicHTTPURL(bad); err == nil {
			t.Errorf("CheckPublicHTTPURL(%q) = nil, want error", bad)
		}
	}
}

func TestNewSafeHTTPClientBlocksLoopbackAndRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSafeHTTPClient(5 * time.Second)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/test.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected NewSafeHTTPClient to block loopback request")
	}
	if !strings.Contains(err.Error(), "non-public IP") && !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSafeLocalPathEdgeCases(t *testing.T) {
	cases := map[string]string{
		"":           "",
		"-flag.mp4":  "./-flag.mp4",
		"12:30.mp4":  "./12:30.mp4",
		"pipe:0":     "./pipe:0",
		"file:a.mp4": "./file:a.mp4",
		"/tmp/a.mp4": "/tmp/a.mp4",
		"a/b:c.mp4":  "a/b:c.mp4",
	}
	for in, want := range cases {
		if got := safeLocalPath(in); got != want {
			t.Errorf("safeLocalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPruneCacheSparesActiveTempsAndRecentDownloads(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	mk := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldFile := mk("old.bin", 900<<10, 2*time.Hour)
	activeDL := mk(".dl-1234", 500<<10, 10*time.Minute)
	activeE2EE := mk(".e2ee-5678", 500<<10, 10*time.Minute)
	recentFile := mk("fresh.bin", 500<<10, 1*time.Minute)

	if err := PruneCache(dir, 1<<20); err != nil {
		t.Fatalf("PruneCache: %v", err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("old.bin should be pruned, err=%v", err)
	}
	for _, keep := range []string{activeDL, activeE2EE, recentFile} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s should be spared by retention guard: %v", filepath.Base(keep), err)
		}
	}
}
