package meta

import (
	"context"
	"net/http"
	"net/http/httptest"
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
