package giphy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// minimalGIF is a valid 1x1 GIF89a image recognized by http.DetectContentType.
var minimalGIF = []byte{
	0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00,
	0xff, 0xff, 0xff, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00,
	0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b,
}

func TestResolveAPIKey(t *testing.T) {
	t.Setenv(EnvAPIKey, "")
	if got := ResolveAPIKey("  cfg-key  "); got != "cfg-key" {
		t.Fatalf("ResolveAPIKey(config) = %q, want %q", got, "cfg-key")
	}

	t.Setenv(EnvAPIKey, "  env-key  ")
	if got := ResolveAPIKey("cfg-key"); got != "env-key" {
		t.Fatalf("ResolveAPIKey(env+config) = %q, want %q", got, "env-key")
	}

	t.Setenv(EnvAPIKey, "   ")
	if got := ResolveAPIKey("   "); got != "" {
		t.Fatalf("ResolveAPIKey(blank) = %q, want empty", got)
	}
}

func TestSearchAndPagination(t *testing.T) {
	var gotPath, gotKey, gotQ, gotLimit, gotOffset, gotRating, gotLang, gotBundle, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		q := r.URL.Query()
		gotKey = q.Get("api_key")
		gotQ = q.Get("q")
		gotLimit = q.Get("limit")
		gotOffset = q.Get("offset")
		gotRating = q.Get("rating")
		gotLang = q.Get("lang")
		gotBundle = q.Get("bundle")
		gotUA = r.Header.Get("User-Agent")

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "abc123",
					"title": "Happy Cat GIF",
					"url": "https://giphy.com/gifs/happy-cat-abc123",
					"source": "https://example.com/cat",
					"rating": "g",
					"images": {
						"original": {
							"url": "https://media1.giphy.com/media/abc123/giphy.gif",
							"width": "480",
							"height": "360",
							"size": "1200000",
							"mp4": "https://media1.giphy.com/media/abc123/giphy.mp4"
						},
						"downsized": {
							"url": "https://media1.giphy.com/media/abc123/giphy-downsized.gif",
							"width": "320",
							"height": "240",
							"size": "450000"
						},
						"fixed_width_still": {
							"url": "https://media1.giphy.com/media/abc123/200w_s.gif",
							"width": "200",
							"height": "150",
							"size": "18000"
						}
					}
				},
				{
					"id": "big999",
					"title": "",
					"url": "https://giphy.com/gifs/big-999",
					"rating": "pg",
					"images": {
						"original": {
							"url": "https://media1.giphy.com/media/big999/giphy.gif",
							"width": "800",
							"height": "600",
							"size": "14000000"
						},
						"downsized_medium": {
							"url": "https://media1.giphy.com/media/big999/giphy-downsized-medium.gif",
							"width": "480",
							"height": "360",
							"size": "3500000"
						},
						"downsized_still": {
							"url": "https://media1.giphy.com/media/big999/giphy-downsized_s.gif",
							"width": "320",
							"height": "240"
						}
					}
				}
			],
			"pagination": {
				"total_count": 42,
				"count": 2,
				"offset": 10
			},
			"meta": {
				"status": 200,
				"msg": "OK",
				"response_id": "resp-1"
			}
		}`))
	}))
	defer srv.Close()

	c := New("test-key-123")
	c.BaseURL = srv.URL + "/"
	c.Rating = "pg"
	c.Lang = "en"
	c.Bundle = "messaging_non_clips"

	res, err := c.Search(context.Background(), "  happy cat  ", 100, 10)
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if gotPath != "/gifs/search" {
		t.Errorf("path = %q, want /gifs/search", gotPath)
	}
	if gotKey != "test-key-123" || gotQ != "happy cat" {
		t.Errorf("api_key=%q q=%q", gotKey, gotQ)
	}
	if gotLimit != "50" || gotOffset != "10" {
		t.Errorf("limit=%q offset=%q, want 50 and 10", gotLimit, gotOffset)
	}
	if gotRating != "pg" || gotLang != "en" || gotBundle != "messaging_non_clips" {
		t.Errorf("optional params = rating:%q lang:%q bundle:%q", gotRating, gotLang, gotBundle)
	}
	if gotUA != DefaultUserAgent {
		t.Errorf("User-Agent = %q, want %q", gotUA, DefaultUserAgent)
	}

	if res.TotalCount != 42 || res.Count != 2 || res.Offset != 10 {
		t.Fatalf("pagination = %+v", res)
	}
	if !res.HasMore() || res.NextOffset() != 12 {
		t.Fatalf("HasMore=%v NextOffset=%d, want true and 12", res.HasMore(), res.NextOffset())
	}
	if len(res.GIFs) != 2 {
		t.Fatalf("len(GIFs) = %d, want 2", len(res.GIFs))
	}

	g0 := res.GIFs[0]
	if g0.ID != "abc123" || g0.Title != "Happy Cat GIF" || g0.DisplayTitle() != "Happy Cat GIF" {
		t.Errorf("g0 metadata = %+v", g0)
	}
	if g0.PreviewURL != "https://media1.giphy.com/media/abc123/200w_s.gif" || g0.PreviewWidth != 200 || g0.PreviewHeight != 150 {
		t.Errorf("g0 preview = %+v", g0)
	}
	if g0.AnimPreviewURL != "https://media1.giphy.com/media/abc123/giphy-downsized.gif" || g0.AnimPreviewSize != 450000 {
		t.Errorf("g0 anim preview = %+v", g0)
	}
	// Original is 1.2 MB (<= 5 MiB), so original is chosen for best quality.
	if g0.SendURL != "https://media1.giphy.com/media/abc123/giphy.gif" || g0.Width != 480 || g0.Height != 360 || g0.SendSize != 1200000 || g0.MP4URL != "https://media1.giphy.com/media/abc123/giphy.mp4" {
		t.Errorf("g0 send = %+v", g0)
	}
	if g0.GiphyURL != "https://giphy.com/gifs/happy-cat-abc123" || g0.SourceURL != "https://example.com/cat" || g0.Rating != "g" {
		t.Errorf("g0 links/rating = %+v", g0)
	}

	g1 := res.GIFs[1]
	if g1.DisplayTitle() != "GIF big999" {
		t.Errorf("g1 DisplayTitle = %q, want %q", g1.DisplayTitle(), "GIF big999")
	}
	// Original is 14 MB (> 5 MiB), so downsized_medium is chosen for Messenger upload.
	if g1.SendURL != "https://media1.giphy.com/media/big999/giphy-downsized-medium.gif" || g1.SendSize != 3500000 {
		t.Errorf("g1 send = %+v", g1)
	}
	if g1.PreviewURL != "https://media1.giphy.com/media/big999/giphy-downsized_s.gif" {
		t.Errorf("g1 preview = %q", g1.PreviewURL)
	}
}

func TestTrendingAndDefaults(t *testing.T) {
	var gotPath, gotLimit, gotOffset, gotQ, gotLang string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		q := r.URL.Query()
		gotLimit = q.Get("limit")
		gotOffset = q.Get("offset")
		gotQ = q.Get("q")
		gotLang = q.Get("lang")
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "tr1",
					"title": "Trending One",
					"url": "https://giphy.com/gifs/tr1",
					"images": {
						"fixed_width": {
							"url": "https://media1.giphy.com/media/tr1/200w.gif",
							"width": "200",
							"height": "200",
							"size": "90000"
						}
					}
				}
			],
			"pagination": {"total_count": 1, "count": 1, "offset": 0},
			"meta": {"status": 200, "msg": "OK"}
		}`))
	}))
	defer srv.Close()

	c := &Client{APIKey: "k", BaseURL: srv.URL, Lang: "en"}
	res, err := c.Trending(context.Background(), 0, -5)
	if err != nil {
		t.Fatalf("Trending error: %v", err)
	}
	if gotPath != "/gifs/trending" {
		t.Errorf("path = %q, want /gifs/trending", gotPath)
	}
	if gotLimit != "20" || gotOffset != "0" {
		t.Errorf("limit=%q offset=%q, want 20 and 0", gotLimit, gotOffset)
	}
	if gotQ != "" || gotLang != "" {
		t.Errorf("unexpected params q=%q lang=%q", gotQ, gotLang)
	}
	if res.HasMore() {
		t.Errorf("HasMore = true, want false on last page")
	}
	if len(res.GIFs) != 1 || res.GIFs[0].SendURL != "https://media1.giphy.com/media/tr1/200w.gif" || res.GIFs[0].PreviewURL != "https://media1.giphy.com/media/tr1/200w.gif" {
		t.Errorf("unexpected trending GIFs: %+v", res.GIFs)
	}
}

func TestEmptyResultsAndMalformedItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"data": [
				{"id": "no-images", "title": "Broken", "images": {}}
			],
			"pagination": {"total_count": 0, "count": 0, "offset": 0},
			"meta": {"status": 200, "msg": "OK"}
		}`))
	}))
	defer srv.Close()

	c := New("k")
	c.BaseURL = srv.URL
	res, err := c.Search(context.Background(), "zzzznothing", 10, 0)
	if err != nil {
		t.Fatalf("Search empty error: %v", err)
	}
	if len(res.GIFs) != 0 || res.HasMore() {
		t.Fatalf("expected empty results without HasMore, got %+v", res)
	}
}

func TestMissingAPIKeyAndEmptyQuery(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	c := New("   ")
	c.BaseURL = srv.URL
	if c.HasAPIKey() {
		t.Fatal("HasAPIKey() = true, want false")
	}
	if _, err := c.Search(context.Background(), "cats", 10, 0); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("Search without key err = %v, want ErrMissingAPIKey", err)
	}
	if _, err := c.Trending(context.Background(), 10, 0); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("Trending without key err = %v, want ErrMissingAPIKey", err)
	}

	c.APIKey = "valid-key"
	if _, err := c.Search(context.Background(), "   ", 10, 0); !errors.Is(err, ErrEmptyQuery) {
		t.Fatalf("Search blank query err = %v, want ErrEmptyQuery", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits for local validation errors, got %d", hits.Load())
	}
}

func TestAPIErrorsAndRateLimits(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		headers    map[string]string
		body       string
		wantIs     error
		wantStatus int
		wantRetry  time.Duration
		wantSubstr string
	}{
		{
			name:       "401 unauthorized meta",
			status:     http.StatusUnauthorized,
			body:       `{"data":[],"meta":{"status":401,"msg":"Unauthorized","error_code":"invalid_api_key","response_id":"r1"}}`,
			wantIs:     ErrInvalidAPIKey,
			wantStatus: 401,
			wantSubstr: "invalid_api_key",
		},
		{
			name:       "403 forbidden gateway message",
			status:     http.StatusForbidden,
			body:       `{"message":"Invalid authentication credentials"}`,
			wantIs:     ErrInvalidAPIKey,
			wantStatus: 403,
			wantSubstr: "Invalid authentication credentials",
		},
		{
			name:       "429 rate limited with retry-after",
			status:     http.StatusTooManyRequests,
			headers:    map[string]string{"Retry-After": "45"},
			body:       `{"data":[],"meta":{"status":429,"msg":"API rate limit exceeded"}}`,
			wantIs:     ErrRateLimited,
			wantStatus: 429,
			wantRetry:  45 * time.Second,
			wantSubstr: "API rate limit exceeded",
		},
		{
			name:       "500 server error non-json",
			status:     http.StatusInternalServerError,
			body:       `upstream error`,
			wantStatus: 500,
			wantSubstr: "Internal Server Error",
		},
		{
			name:       "200 wrapper with meta 429",
			status:     http.StatusOK,
			body:       `{"data":[],"meta":{"status":429,"msg":"Too Many Requests"}}`,
			wantIs:     ErrRateLimited,
			wantStatus: 429,
			wantSubstr: "Too Many Requests",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := New("secret-key")
			c.BaseURL = srv.URL
			_, err := c.Search(context.Background(), "cats", 5, 0)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false", err, tc.wantIs)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *APIError, got %T (%v)", err, err)
			}
			if apiErr.StatusCode != tc.wantStatus {
				t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, tc.wantStatus)
			}
			if apiErr.RetryAfter != tc.wantRetry {
				t.Errorf("RetryAfter = %v, want %v", apiErr.RetryAfter, tc.wantRetry)
			}
			if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSubstr)
			}
			if strings.Contains(err.Error(), "secret-key") {
				t.Errorf("error leaked API key: %q", err.Error())
			}
		})
	}
}

func TestAPIKeyRedactedInTransportAndMalformedURLErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := srv.URL
	srv.Close()

	const secret = "super+secret/giphy=key-98765"
	escapedSecret := "super%2Bsecret%2Fgiphy%3Dkey-98765"

	for _, tc := range []struct {
		name    string
		baseURL string
	}{
		{name: "closed server transport error", baseURL: closedURL},
		{name: "malformed IPv6 BaseURL", baseURL: "http://[::1"},
		{name: "control char BaseURL", baseURL: "http://example.com/\x7f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(secret)
			c.BaseURL = tc.baseURL

			_, err := c.Search(context.Background(), "dogs", 5, 0)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			msg := err.Error()
			if strings.Contains(msg, secret) || strings.Contains(msg, escapedSecret) {
				t.Fatalf("error leaked API key: %q", msg)
			}
			if !strings.Contains(msg, "REDACTED") {
				t.Fatalf("expected REDACTED marker in sanitized error, got: %q", msg)
			}
		})
	}

	// Non-url.Error fallback preserves errors.Is while scrubbing raw and escaped keys.
	wrapped := errors.Join(ErrTooLarge, errors.New("failed fetching ?api_key="+escapedSecret+" raw="+secret))
	scrubbed := sanitizeErr(wrapped, secret)
	if !errors.Is(scrubbed, ErrTooLarge) {
		t.Fatalf("expected errors.Is(scrubbed, ErrTooLarge) == true")
	}
	if strings.Contains(scrubbed.Error(), secret) || strings.Contains(scrubbed.Error(), escapedSecret) {
		t.Fatalf("fallback sanitizeErr leaked API key: %q", scrubbed.Error())
	}
}

func TestPickSendSkipsOversizedRendition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "huge1",
					"title": "Huge GIF",
					"images": {
						"original": {
							"url": "https://media1.giphy.com/media/huge1/giphy.gif",
							"width": "800",
							"height": "600",
							"size": "25000000"
						},
						"downsized_large": {
							"url": "https://media1.giphy.com/media/huge1/giphy-large.gif",
							"width": "600",
							"height": "450",
							"size": "18000000"
						},
						"fixed_width": {
							"url": "https://media1.giphy.com/media/huge1/200w.gif",
							"width": "200",
							"height": "150",
							"size": "1000000"
						}
					}
				}
			],
			"pagination": {"total_count": 1, "count": 1, "offset": 0},
			"meta": {"status": 200, "msg": "OK"}
		}`))
	}))
	defer srv.Close()

	c := New("k")
	c.BaseURL = srv.URL
	res, err := c.Search(context.Background(), "huge", 5, 0)
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(res.GIFs) != 1 {
		t.Fatalf("len(GIFs) = %d, want 1", len(res.GIFs))
	}
	if got := res.GIFs[0].SendURL; got != "https://media1.giphy.com/media/huge1/200w.gif" {
		t.Fatalf("SendURL = %q, want fixed_width URL because downsized_large exceeds DefaultMaxGIFBytes", got)
	}
}

func TestResolveOEmbedKeylessAndIsPageURL(t *testing.T) {
	var hits atomic.Int32
	var badResponse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Query().Get("api_key") != "" {
			t.Errorf("unexpected api_key on oEmbed call")
		}
		if badResponse.Load() {
			_, _ = w.Write([]byte(`{"title":"Bad","url":"file:///etc/passwd","width":10,"height":10}`))
			return
		}
		if r.URL.Query().Get("url") != "https://giphy.com/gifs/cat-cute-JIX9t2j0ZTN9S" {
			t.Errorf("url param = %q", r.URL.Query().Get("url"))
		}
		_, _ = w.Write([]byte(`{
			"type": "photo",
			"version": null,
			"title": "Cat Cute GIF",
			"url": "https://media1.giphy.com/media/JIX9t2j0ZTN9S/giphy.gif",
			"width": 480,
			"height": 480
		}`))
	}))
	defer srv.Close()

	// Zero-value client works for keyless oEmbed.
	c := &Client{OEmbedURL: srv.URL}
	g, err := c.ResolveOEmbed(context.Background(), "https://giphy.com/gifs/cat-cute-JIX9t2j0ZTN9S")
	if err != nil {
		t.Fatalf("ResolveOEmbed error: %v", err)
	}
	if g.ID != "JIX9t2j0ZTN9S" || g.Title != "Cat Cute GIF" {
		t.Errorf("unexpected metadata: %+v", g)
	}
	if g.SendURL != "https://media1.giphy.com/media/JIX9t2j0ZTN9S/giphy.gif" || g.AnimPreviewURL != g.SendURL || g.Width != 480 || g.Height != 480 {
		t.Errorf("unexpected media: %+v", g)
	}

	// Non-GIPHY URLs are rejected locally without contacting the oEmbed server.
	before := hits.Load()
	if _, err := c.ResolveOEmbed(context.Background(), "https://example.com/private/page"); err == nil {
		t.Fatal("expected error for non-GIPHY URL")
	}
	if hits.Load() != before {
		t.Fatalf("expected 0 extra HTTP hits for non-GIPHY URL, got %d", hits.Load()-before)
	}

	// Non-http(s) media URL returned by oEmbed is rejected.
	badResponse.Store(true)
	if _, err := c.ResolveOEmbed(context.Background(), "https://giphy.com/gifs/cat-cute-JIX9t2j0ZTN9S"); err == nil {
		t.Fatal("expected error for file:// media URL from oEmbed")
	}

	pageCases := map[string]bool{
		"https://giphy.com/gifs/cat-JIX9t2j0ZTN9S":               true,
		"https://www.giphy.com/embed/JIX9t2j0ZTN9S":              true,
		"https://gph.is/2abcDEF":                                 true,
		"https://media1.giphy.com/media/JIX9t2j0ZTN9S/giphy.gif": false,
		"https://example.com/gifs/test.gif":                      false,
		"file:///etc/passwd":                                     false,
	}
	for u, want := range pageCases {
		if got := IsPageURL(u); got != want {
			t.Errorf("IsPageURL(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestDownloadLimitsCancellationAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.gif":
			hits.Add(1)
			if r.Header.Get("User-Agent") != DefaultUserAgent {
				t.Errorf("download User-Agent = %q", r.Header.Get("User-Agent"))
			}
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(minimalGIF)
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>not a gif</body></html>"))
		case "/large-cl":
			w.Header().Set("Content-Length", "999999")
			w.WriteHeader(http.StatusOK)
		case "/large-stream":
			// Flush chunked body without Content-Length exceeding limit.
			fl, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(minimalGIF)
			_, _ = w.Write(make([]byte, 200))
			if fl != nil {
				fl.Flush()
			}
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := New("")
	c.DownloadClient = srv.Client()

	// 1. Valid download
	data, mime, err := c.Download(context.Background(), srv.URL+"/ok.gif", 1024)
	if err != nil {
		t.Fatalf("Download ok.gif error: %v", err)
	}
	if mime != "image/gif" || len(data) != len(minimalGIF) {
		t.Fatalf("mime=%q len=%d, want image/gif and %d", mime, len(data), len(minimalGIF))
	}

	// 2. Rejected by Content-Length
	if _, _, err := c.Download(context.Background(), srv.URL+"/large-cl", 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("large-cl err = %v, want ErrTooLarge", err)
	}

	// 3. Rejected by bounded stream read
	if _, _, err := c.Download(context.Background(), srv.URL+"/large-stream", 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("large-stream err = %v, want ErrTooLarge", err)
	}

	// 4. Context cancellation
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, _, err := c.Download(ctx, srv.URL+"/slow", 1024); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow download err = %v, want context.DeadlineExceeded", err)
	}

	// 5. Non-200 status
	if _, _, err := c.Download(context.Background(), srv.URL+"/missing", 1024); err == nil {
		t.Fatal("expected error for 404 download")
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
			t.Fatalf("expected 404 APIError, got %v", err)
		}
	}

	// 6. Disallowed URL scheme
	if _, _, err := c.Download(context.Background(), "file:///etc/passwd", 1024); err == nil {
		t.Fatal("expected error for file:// scheme")
	}

	// 7. Cache write + cache hit without second HTTP request
	cacheDir := filepath.Join(t.TempDir(), "media")
	hits.Store(0)
	gif := GIF{
		ID:         "cached1",
		PreviewURL: srv.URL + "/ok.gif",
		SendURL:    srv.URL + "/ok.gif",
	}
	p1, err := c.DownloadPreview(context.Background(), gif, cacheDir)
	if err != nil {
		t.Fatalf("DownloadPreview error: %v", err)
	}
	if filepath.Ext(p1) != ".gif" {
		t.Errorf("preview ext = %q, want .gif", filepath.Ext(p1))
	}
	st, err := os.Stat(p1)
	if err != nil {
		t.Fatalf("stat cached preview: %v", err)
	}
	if mode := st.Mode().Perm(); mode != 0o600 {
		t.Errorf("cached file mode = %o, want 0600", mode)
	}
	p2, err := c.DownloadPreview(context.Background(), gif, cacheDir)
	if err != nil || p2 != p1 {
		t.Fatalf("second DownloadPreview = (%q, %v), want %q", p2, err, p1)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit with caching, got %d", hits.Load())
	}

	// 8. DownloadGIF verifies image/gif and caches .gif
	hits.Store(0)
	gp1, err := c.DownloadGIF(context.Background(), gif, cacheDir)
	if err != nil {
		t.Fatalf("DownloadGIF error: %v", err)
	}
	gp2, err := c.DownloadGIF(context.Background(), gif, cacheDir)
	if err != nil || gp2 != gp1 || hits.Load() != 1 {
		t.Fatalf("DownloadGIF cache failed: p1=%q p2=%q err=%v hits=%d", gp1, gp2, err, hits.Load())
	}

	// 9. DownloadGIF rejects non-GIF response
	badGIF := GIF{ID: "bad", SendURL: srv.URL + "/html"}
	if _, err := c.DownloadGIF(context.Background(), badGIF, cacheDir); err == nil || !strings.Contains(err.Error(), "expected image/gif") {
		t.Fatalf("DownloadGIF non-gif err = %v, want expected image/gif", err)
	}
}

func TestInvalidJSONResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{not valid json`))
	}))
	defer srv.Close()

	c := New("k")
	c.BaseURL = srv.URL
	_, err := c.Trending(context.Background(), 5, 0)
	if err == nil {
		t.Fatal("expected JSON decode error")
	}
	var synErr *json.SyntaxError
	if !errors.As(err, &synErr) {
		t.Fatalf("expected wrapped *json.SyntaxError, got %v", err)
	}
}

func TestAnimPreviewSelectionAndSizeCap(t *testing.T) {
	tests := []struct {
		name           string
		images         map[string]rendition
		wantPreviewURL string
		wantSendURL    string
		wantAnimURL    string
		wantAnimSize   int64
	}{
		{
			name: "prefers fixed_width and downsized_still over smaller renditions",
			images: map[string]rendition{
				"downsized_still":          {URL: "https://media1.giphy.com/media/1/downsized_s.gif", Width: "320", Height: "240"},
				"fixed_width_still":        {URL: "https://media1.giphy.com/media/1/200w_s.gif", Width: "200", Height: "150"},
				"fixed_width_small_still":  {URL: "https://media1.giphy.com/media/1/100w_s.gif", Width: "100", Height: "75"},
				"fixed_width":              {URL: "https://media1.giphy.com/media/1/200w.gif", Width: "200", Height: "150", Size: "380000"},
				"fixed_height":             {URL: "https://media1.giphy.com/media/1/200h.gif", Width: "266", Height: "200", Size: "420000"},
				"downsized":                {URL: "https://media1.giphy.com/media/1/downsized.gif", Width: "320", Height: "240", Size: "650000"},
				"fixed_width_downsampled":  {URL: "https://media1.giphy.com/media/1/200w_d.gif", Width: "200", Height: "150", Size: "220000"},
				"fixed_height_downsampled": {URL: "https://media1.giphy.com/media/1/200h_d.gif", Width: "266", Height: "200", Size: "240000"},
				"fixed_width_small":        {URL: "https://media1.giphy.com/media/1/100w.gif", Width: "100", Height: "75", Size: "120000"},
				"fixed_height_small":       {URL: "https://media1.giphy.com/media/1/100h.gif", Width: "133", Height: "100", Size: "130000"},
				"preview_gif":              {URL: "https://media1.giphy.com/media/1/preview.gif", Width: "120", Height: "90", Size: "45000"},
				"original":                 {URL: "https://media1.giphy.com/media/1/giphy.gif", Width: "480", Height: "360", Size: "900000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/1/downsized_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/1/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/1/200w.gif",
			wantAnimSize:   380000,
		},
		{
			name: "still fallback prefers original_still over tiny 100px still",
			images: map[string]rendition{
				"original_still":          {URL: "https://media1.giphy.com/media/1b/giphy_s.gif", Width: "480", Height: "360"},
				"fixed_width_small_still": {URL: "https://media1.giphy.com/media/1b/100w_s.gif", Width: "100", Height: "75"},
				"fixed_height":            {URL: "https://media1.giphy.com/media/1b/200h.gif", Width: "266", Height: "200", Size: "510000"},
				"original":                {URL: "https://media1.giphy.com/media/1b/giphy.gif", Width: "480", Height: "360", Size: "900000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/1b/giphy_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/1b/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/1b/200h.gif",
			wantAnimSize:   510000,
		},
		{
			name: "skips oversized fixed_width and fixed_height to pick downsized",
			images: map[string]rendition{
				"fixed_width_still": {URL: "https://media1.giphy.com/media/2a/200w_s.gif", Width: "200", Height: "150"},
				"fixed_width":       {URL: "https://media1.giphy.com/media/2a/200w.gif", Size: "2600000"},
				"fixed_height":      {URL: "https://media1.giphy.com/media/2a/200h.gif", Size: "2700000"},
				"downsized":         {URL: "https://media1.giphy.com/media/2a/downsized.gif", Size: "1500000"},
				"fixed_width_small": {URL: "https://media1.giphy.com/media/2a/100w.gif", Size: "120000"},
				"original":          {URL: "https://media1.giphy.com/media/2a/giphy.gif", Size: "4000000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/2a/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/2a/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/2a/downsized.gif",
			wantAnimSize:   1500000,
		},
		{
			name: "falls through downsampled and small renditions when larger ones exceed cap",
			images: map[string]rendition{
				"fixed_width_still":        {URL: "https://media1.giphy.com/media/2b/200w_s.gif"},
				"fixed_width":              {URL: "https://media1.giphy.com/media/2b/200w.gif", Size: "2500000"},
				"fixed_height":             {URL: "https://media1.giphy.com/media/2b/200h.gif", Size: "2500000"},
				"downsized":                {URL: "https://media1.giphy.com/media/2b/downsized.gif", Size: "2500000"},
				"fixed_width_downsampled":  {URL: "https://media1.giphy.com/media/2b/200w_d.gif", Size: "2500000"},
				"fixed_height_downsampled": {URL: "https://media1.giphy.com/media/2b/200h_d.gif", Size: "480000"},
				"fixed_width_small":        {URL: "https://media1.giphy.com/media/2b/100w.gif", Size: "120000"},
				"original":                 {URL: "https://media1.giphy.com/media/2b/giphy.gif", Size: "6000000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/2b/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/2b/downsized.gif",
			wantAnimURL:    "https://media1.giphy.com/media/2b/200h_d.gif",
			wantAnimSize:   480000,
		},
		{
			name: "falls through to fixed_width_small then fixed_height_small then preview_gif",
			images: map[string]rendition{
				"fixed_width_still":  {URL: "https://media1.giphy.com/media/3/200w_s.gif"},
				"fixed_width":        {URL: "https://media1.giphy.com/media/3/200w.gif", Size: "3000000"},
				"fixed_width_small":  {URL: "https://media1.giphy.com/media/3/100w.gif", Size: "3000000"},
				"fixed_height_small": {URL: "https://media1.giphy.com/media/3/100h.gif", Size: "3000000"},
				"preview_gif":        {URL: "https://media1.giphy.com/media/3/preview.gif", Size: "90000"},
				"original":           {URL: "https://media1.giphy.com/media/3/giphy.gif", Size: "4000000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/3/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/3/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/3/preview.gif",
			wantAnimSize:   90000,
		},
		{
			name: "skips negative size rendition",
			images: map[string]rendition{
				"fixed_width_still": {URL: "https://media1.giphy.com/media/3b/200w_s.gif"},
				"fixed_width":       {URL: "https://media1.giphy.com/media/3b/200w.gif", Size: "-5"},
				"preview_gif":       {URL: "https://media1.giphy.com/media/3b/preview.gif", Size: "50000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/3b/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/3b/200w.gif",
			wantAnimURL:    "https://media1.giphy.com/media/3b/preview.gif",
			wantAnimSize:   50000,
		},
		{
			name: "accepts rendition with unknown size 0",
			images: map[string]rendition{
				"fixed_width_still":       {URL: "https://media1.giphy.com/media/4/200w_s.gif"},
				"fixed_width_downsampled": {URL: "https://media1.giphy.com/media/4/200w_d.gif"},
				"original":                {URL: "https://media1.giphy.com/media/4/giphy.gif", Size: "4000000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/4/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/4/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/4/200w_d.gif",
			wantAnimSize:   0,
		},
		{
			name: "falls back to SendURL when small enough",
			images: map[string]rendition{
				"fixed_width_still": {URL: "https://media1.giphy.com/media/5/200w_s.gif"},
				"original":          {URL: "https://media1.giphy.com/media/5/giphy.gif", Size: "1200000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/5/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/5/giphy.gif",
			wantAnimURL:    "https://media1.giphy.com/media/5/giphy.gif",
			wantAnimSize:   1200000,
		},
		{
			name: "leaves AnimPreviewURL empty when all animated renditions exceed cap",
			images: map[string]rendition{
				"fixed_width_still": {URL: "https://media1.giphy.com/media/6/200w_s.gif"},
				"fixed_width":       {URL: "https://media1.giphy.com/media/6/200w.gif", Size: "2600000"},
				"fixed_width_small": {URL: "https://media1.giphy.com/media/6/100w.gif", Size: "2600000"},
				"downsized_medium":  {URL: "https://media1.giphy.com/media/6/med.gif", Size: "3500000"},
				"original":          {URL: "https://media1.giphy.com/media/6/giphy.gif", Size: "14000000"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/6/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/6/med.gif",
			wantAnimURL:    "",
			wantAnimSize:   0,
		},
		{
			name: "still-only item keeps AnimPreviewURL empty",
			images: map[string]rendition{
				"fixed_width_still": {URL: "https://media1.giphy.com/media/7/200w_s.gif", Width: "200", Height: "150"},
			},
			wantPreviewURL: "https://media1.giphy.com/media/7/200w_s.gif",
			wantSendURL:    "https://media1.giphy.com/media/7/200w_s.gif",
			wantAnimURL:    "",
			wantAnimSize:   0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, ok := convertGIF(apiGIF{ID: "id", Title: "Test", Images: tc.images})
			if !ok {
				t.Fatal("convertGIF returned ok=false")
			}
			if g.PreviewURL != tc.wantPreviewURL {
				t.Errorf("PreviewURL = %q, want %q", g.PreviewURL, tc.wantPreviewURL)
			}
			if g.SendURL != tc.wantSendURL {
				t.Errorf("SendURL = %q, want %q", g.SendURL, tc.wantSendURL)
			}
			if g.AnimPreviewURL != tc.wantAnimURL {
				t.Errorf("AnimPreviewURL = %q, want %q", g.AnimPreviewURL, tc.wantAnimURL)
			}
			if g.AnimPreviewSize != tc.wantAnimSize {
				t.Errorf("AnimPreviewSize = %d, want %d", g.AnimPreviewSize, tc.wantAnimSize)
			}
		})
	}
}

func TestDownloadAnimPreviewCachingAndValidation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/anim.gif":
			hits.Add(1)
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(minimalGIF)
		case "/not-a-gif":
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>nope</html>"))
		case "/too-big":
			hits.Add(1)
			w.Header().Set("Content-Length", "3000000")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New("")
	c.DownloadClient = srv.Client()

	cacheDir := filepath.Join(t.TempDir(), "media")
	gif := GIF{
		ID:             "anim1",
		PreviewURL:     srv.URL + "/anim.gif",
		AnimPreviewURL: srv.URL + "/anim.gif",
		SendURL:        srv.URL + "/anim.gif",
	}

	// 1. Downloads valid animated preview GIF with 0600 permissions and .gif extension.
	p1, err := c.DownloadAnimPreview(context.Background(), gif, cacheDir)
	if err != nil {
		t.Fatalf("DownloadAnimPreview error: %v", err)
	}
	if filepath.Ext(p1) != ".gif" {
		t.Errorf("ext = %q, want .gif", filepath.Ext(p1))
	}
	st, err := os.Stat(p1)
	if err != nil {
		t.Fatalf("stat cached anim preview: %v", err)
	}
	if mode := st.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 0600", mode)
	}

	// 2. Cache hit avoids second HTTP request.
	p2, err := c.DownloadAnimPreview(context.Background(), gif, cacheDir)
	if err != nil || p2 != p1 {
		t.Fatalf("second DownloadAnimPreview = (%q, %v), want %q", p2, err, p1)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// 3. Cache path is distinct from DownloadPreview and DownloadGIF even with identical URLs.
	prevPath, err := c.DownloadPreview(context.Background(), gif, cacheDir)
	if err != nil {
		t.Fatalf("DownloadPreview error: %v", err)
	}
	sendPath, err := c.DownloadGIF(context.Background(), gif, cacheDir)
	if err != nil {
		t.Fatalf("DownloadGIF error: %v", err)
	}
	if p1 == prevPath || p1 == sendPath {
		t.Fatalf("anim cache path %q collided with preview %q or gif %q", p1, prevPath, sendPath)
	}

	// 4. Rejects non-GIF content.
	bad := GIF{ID: "bad", AnimPreviewURL: srv.URL + "/not-a-gif"}
	if _, err := c.DownloadAnimPreview(context.Background(), bad, cacheDir); err == nil || !strings.Contains(err.Error(), "expected image/gif") {
		t.Fatalf("non-gif err = %v, want expected image/gif", err)
	}

	// 5. Rejects oversized content (> DefaultMaxAnimPreviewBytes).
	big := GIF{ID: "big", AnimPreviewURL: srv.URL + "/too-big"}
	if _, err := c.DownloadAnimPreview(context.Background(), big, cacheDir); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized err = %v, want ErrTooLarge", err)
	}

	// 6. Empty AnimPreviewURL, empty cacheDir, and cancelled context fail locally without network calls.
	before := hits.Load()
	if _, err := c.DownloadAnimPreview(context.Background(), GIF{ID: "empty"}, cacheDir); err == nil {
		t.Fatal("expected error for empty AnimPreviewURL")
	}
	if _, err := c.DownloadAnimPreview(context.Background(), gif, "  "); err == nil {
		t.Fatal("expected error for empty cacheDir")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.DownloadAnimPreview(ctx, GIF{ID: "cancelled", AnimPreviewURL: srv.URL + "/anim.gif"}, cacheDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err = %v, want context.Canceled", err)
	}
	if hits.Load() != before {
		t.Fatalf("expected 0 HTTP hits for local errors, got %d", hits.Load()-before)
	}
}
