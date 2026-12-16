package meta

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCheckAttachmentURL(t *testing.T) {
	ok := []string{"https://scontent.xx.fbcdn.net/v/t1/a.jpg", "https://video.fbcdn.net/x", "https://cdn.fbsbx.com/y"}
	bad := []string{"http://scontent.xx.fbcdn.net/a", "https://evil.example/fbcdn.net", "https://fbcdn.net.evil.example/a", "https://127.0.0.1/a", "https://notfbcdn.net/a", "file:///etc/passwd"}
	for _, u := range ok {
		if err := checkAttachmentURL(u); err != nil {
			t.Errorf("%s: unexpected refusal: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := checkAttachmentURL(u); err == nil {
			t.Errorf("%s: expected refusal", u)
		}
	}
}

// A message must not be able to make the client fetch from a non-Meta host
// (for example a LAN service or localhost).
func TestMediaPathRefusesNonMetaHost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	defer srv.Close()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	c := &Client{}
	_, err := c.MediaPath(context.Background(), Media{Kind: MediaImage, MimeType: "image/png", key: "t:1", url: srv.URL + "/a.png"})
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("want a refusal error, got %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("server was contacted %d times, want 0", n)
	}
}

func TestFetchURLBlocksLoopbackPrivateAndSchemes(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write([]byte("GIF89a"))
	}))
	defer srv.Close()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	badURLs := []string{
		srv.URL + "/loopback.gif",
		"http://[::1]:8080/a.gif",
		"http://10.0.0.1/a.gif",
		"http://192.168.1.10/a.gif",
		"file:///etc/passwd",
		"javascript:alert(1)",
	}
	for _, u := range badURLs {
		if _, err := FetchURL(context.Background(), u); err == nil {
			t.Errorf("FetchURL(%q) succeeded unexpectedly", u)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("FetchURL contacted loopback server %d times, want 0", n)
	}
}

func TestDownloadURLToFileSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 1050))
	}))
	defer srv.Close()

	dir := t.TempDir()
	_, err := downloadURLToFile(context.Background(), srv.Client(), srv.URL+"/big.bin", "", dir, func(string) string {
		return filepath.Join(dir, "out.bin")
	}, 1024)
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected size-limit error, got %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("expected zero leftover files on limit failure, got %v", entries)
	}

	okPath, err := downloadURLToFile(context.Background(), srv.Client(), srv.URL+"/ok.bin", "", dir, func(string) string {
		return filepath.Join(dir, "out.bin")
	}, 2048)
	if err != nil {
		t.Fatalf("downloadURLToFile within limit failed: %v", err)
	}
	if st, err := os.Stat(okPath); err != nil || st.Size() != 1050 {
		t.Fatalf("stat = %v err=%v", st, err)
	}
}

func TestMediaPathLocalCacheMissAndReadFileBounded(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	c := &Client{}
	_, err := c.MediaPath(context.Background(), Media{Kind: MediaImage, key: "missing-local", url: "local"})
	if err == nil || !strings.Contains(err.Error(), "cache") {
		t.Fatalf("expected local cache-miss error, got %v", err)
	}

	p := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(p, make([]byte, 200), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileBounded(p, 100); err == nil || !strings.Contains(err.Error(), "large") {
		t.Fatalf("expected readFileBounded size error, got %v", err)
	}
	data, err := readFileBounded(p, 200)
	if err != nil || len(data) != 200 {
		t.Fatalf("readFileBounded within limit failed: len=%d err=%v", len(data), err)
	}
}

func TestMediaPathReceiverFetchAndFallbackRefuseNonMetaHost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("PNGDATA"))
	}))
	defer srv.Close()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	c := &Client{
		receiverFetchHook: func(context.Context, string) (string, string, error) {
			return srv.URL + "/stk.webp", "image/webp", nil
		},
	}
	if _, err := c.MediaPath(context.Background(), Media{Kind: MediaSticker, key: "rf:evil", receiverFetchID: "evil"}); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("receiverFetch non-Meta URL should be refused, got %v", err)
	}
	if _, err := c.MediaPath(context.Background(), Media{
		Kind:        MediaSticker,
		MimeType:    "image/png",
		key:         "fb:evil",
		url:         srv.URL + "/primary",
		fallbackURL: srv.URL + "/fallback",
	}); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("fallback non-Meta URL should be refused, got %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("local server hit %d times, want 0", n)
	}
}
