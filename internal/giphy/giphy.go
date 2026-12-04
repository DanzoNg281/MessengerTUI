// Package giphy searches and downloads GIFs from the GIPHY REST API.
//
// Live keyword search and trending feeds require a GIPHY API key (free at
// https://developers.giphy.com/), provided directly or resolved from the
// GIPHY_API_KEY environment variable and config. GIPHY does not expose a
// documented keyless search endpoint. Its public oEmbed endpoint works
// without a key to resolve a single giphy.com page URL into a direct GIF URL.
package giphy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the GIPHY v1 REST API base URL.
	DefaultBaseURL = "https://api.giphy.com/v1"

	// DefaultOEmbedURL is GIPHY's public keyless oEmbed endpoint.
	DefaultOEmbedURL = "https://giphy.com/services/oembed"

	// DefaultUserAgent is sent on API and media download requests.
	DefaultUserAgent = "messenger-tui/1.0 (+https://giphy.com)"

	// EnvAPIKey is the environment variable checked by ResolveAPIKey.
	EnvAPIKey = "GIPHY_API_KEY"

	// DefaultLimit is used when limit <= 0.
	DefaultLimit = 20

	// MaxLimit is GIPHY's maximum page size for standard beta API keys.
	MaxLimit = 50

	// DefaultTimeout is the HTTP timeout for API metadata calls.
	DefaultTimeout = 15 * time.Second

	// DefaultDownloadTimeout is the HTTP timeout for media downloads.
	DefaultDownloadTimeout = 45 * time.Second

	// DefaultMaxPreviewBytes caps thumbnail/preview downloads (2 MiB).
	DefaultMaxPreviewBytes int64 = 2 << 20

	// DefaultMaxAnimPreviewBytes caps animated preview GIF downloads (2 MiB).
	DefaultMaxAnimPreviewBytes int64 = 2 << 20

	// DefaultMaxGIFBytes caps full GIF downloads for Messenger upload (15 MiB).
	DefaultMaxGIFBytes int64 = 15 << 20

	// maxPreferredSendBytes is the threshold below which the original GIF
	// rendition is preferred over downsized renditions.
	maxPreferredSendBytes int64 = 5 << 20

	// maxAPIResponseBytes bounds JSON API responses to prevent unbounded reads.
	maxAPIResponseBytes int64 = 10 << 20
)

var (
	// ErrMissingAPIKey is returned by Search and Trending when no API key is set.
	ErrMissingAPIKey = errors.New("GIPHY API key not set: set GIPHY_API_KEY or giphy_api_key in config.toml (get a free key at https://developers.giphy.com/)")

	// ErrInvalidAPIKey is returned when GIPHY rejects the API key (HTTP 401 or 403).
	ErrInvalidAPIKey = errors.New("GIPHY API key was rejected")

	// ErrRateLimited is returned when GIPHY responds with HTTP 429.
	ErrRateLimited = errors.New("GIPHY rate limit reached, try again later")

	// ErrTooLarge is returned when a downloaded preview or GIF exceeds its size limit.
	ErrTooLarge = errors.New("downloaded media exceeds size limit")

	// ErrEmptyQuery is returned by Search when the search query is blank.
	ErrEmptyQuery = errors.New("search query is empty")
)

var (
	defaultAPIClient      = &http.Client{Timeout: DefaultTimeout}
	defaultDownloadClient = &http.Client{Timeout: DefaultDownloadTimeout}
)

// APIError describes a non-200 error response from GIPHY or its media CDN.
type APIError struct {
	StatusCode int
	Message    string
	ErrorCode  string
	ResponseID string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	if e.ErrorCode != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(e.ErrorCode)) {
		return fmt.Sprintf("giphy HTTP %d (%s): %s", e.StatusCode, e.ErrorCode, msg)
	}
	if msg != "" {
		return fmt.Sprintf("giphy HTTP %d: %s", e.StatusCode, msg)
	}
	return fmt.Sprintf("giphy HTTP %d", e.StatusCode)
}

// Unwrap maps standard GIPHY HTTP status codes to package sentinel errors.
func (e *APIError) Unwrap() error {
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrInvalidAPIKey
	case http.StatusTooManyRequests:
		return ErrRateLimited
	default:
		return nil
	}
}

// GIF is one GIPHY result with renditions pre-selected for TUI previews and
// Messenger uploads.
type GIF struct {
	ID              string
	Title           string
	PreviewURL      string // still or GIF suitable for TUI thumbnail
	PreviewWidth    int
	PreviewHeight   int
	AnimPreviewURL  string // animated .gif URL suitable for TUI search previews
	AnimPreviewSize int64  // byte size of AnimPreviewURL when reported by GIPHY
	SendURL         string // appropriately sized .gif URL for Messenger upload
	SendSize        int64  // byte size of SendURL when reported by GIPHY
	MP4URL          string // optional .mp4 looping video URL when provided by GIPHY
	Width           int    // pixel width of SendURL
	Height          int    // pixel height of SendURL
	GiphyURL        string // canonical giphy.com page URL
	SourceURL       string // original source URL when provided by GIPHY
	Rating          string
}

// DisplayTitle returns Title when present, or a short fallback based on ID.
func (g GIF) DisplayTitle() string {
	if t := strings.TrimSpace(g.Title); t != "" {
		return t
	}
	if g.ID != "" {
		return "GIF " + g.ID
	}
	return "GIF"
}

// SearchResult holds one page of results from Search or Trending.
type SearchResult struct {
	GIFs       []GIF
	TotalCount int
	Count      int
	Offset     int
}

// HasMore reports whether another page of results is available.
func (r SearchResult) HasMore() bool {
	return r.Count > 0 && r.Offset+r.Count < r.TotalCount
}

// NextOffset returns the offset to request the next page.
func (r SearchResult) NextOffset() int {
	return r.Offset + r.Count
}

// ResolveAPIKey returns the GIPHY API key from GIPHY_API_KEY if set,
// falling back to configKey (for example giphy_api_key from config.toml).
func ResolveAPIKey(configKey string) string {
	if k := strings.TrimSpace(os.Getenv(EnvAPIKey)); k != "" {
		return k
	}
	return strings.TrimSpace(configKey)
}

// Client talks to the GIPHY REST API and downloads GIPHY media.
//
// A zero-value Client is usable for keyless helpers such as ResolveOEmbed and
// Download. Search and Trending require APIKey.
type Client struct {
	APIKey         string
	BaseURL        string       // defaults to DefaultBaseURL
	OEmbedURL      string       // defaults to DefaultOEmbedURL
	HTTPClient     *http.Client // defaults to 15s timeout
	DownloadClient *http.Client // defaults to 45s timeout
	UserAgent      string       // defaults to DefaultUserAgent
	Rating         string       // optional MPAA rating filter: "g", "pg", "pg-13", "r"
	Lang           string       // optional 2-letter ISO 639-1 language code
	Bundle         string       // optional GIPHY rendition bundle (e.g. "messaging_non_clips")
}

// New creates a Client with default endpoints, timeouts, and User-Agent.
func New(apiKey string) *Client {
	return &Client{
		APIKey:         strings.TrimSpace(apiKey),
		BaseURL:        DefaultBaseURL,
		OEmbedURL:      DefaultOEmbedURL,
		HTTPClient:     &http.Client{Timeout: DefaultTimeout},
		DownloadClient: &http.Client{Timeout: DefaultDownloadTimeout},
		UserAgent:      DefaultUserAgent,
	}
}

// HasAPIKey reports whether a non-empty API key is configured.
func (c *Client) HasAPIKey() bool {
	return c != nil && strings.TrimSpace(c.APIKey) != ""
}

func (c *Client) baseURL() string {
	if c != nil && strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	}
	return DefaultBaseURL
}

func (c *Client) oEmbedURL() string {
	if c != nil && strings.TrimSpace(c.OEmbedURL) != "" {
		return strings.TrimSpace(c.OEmbedURL)
	}
	return DefaultOEmbedURL
}

func (c *Client) apiHTTP() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return defaultAPIClient
}

func (c *Client) downloadHTTP() *http.Client {
	if c != nil && c.DownloadClient != nil {
		return c.DownloadClient
	}
	return defaultDownloadClient
}

func (c *Client) userAgent() string {
	if c != nil && strings.TrimSpace(c.UserAgent) != "" {
		return strings.TrimSpace(c.UserAgent)
	}
	return DefaultUserAgent
}

// Search queries GIPHY's /v1/gifs/search endpoint.
//
// An API key is required, otherwise ErrMissingAPIKey is returned.
func (c *Client) Search(ctx context.Context, query string, limit, offset int) (SearchResult, error) {
	if !c.HasAPIKey() {
		return SearchResult{}, ErrMissingAPIKey
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return SearchResult{}, ErrEmptyQuery
	}
	limit, offset = clampPage(limit, offset)

	params := url.Values{}
	params.Set("api_key", strings.TrimSpace(c.APIKey))
	params.Set("q", q)
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	c.addOptionalParams(params, true)

	return c.fetchList(ctx, c.baseURL()+"/gifs/search?"+params.Encode())
}

// Trending queries GIPHY's /v1/gifs/trending endpoint.
//
// An API key is required, otherwise ErrMissingAPIKey is returned.
func (c *Client) Trending(ctx context.Context, limit, offset int) (SearchResult, error) {
	if !c.HasAPIKey() {
		return SearchResult{}, ErrMissingAPIKey
	}
	limit, offset = clampPage(limit, offset)

	params := url.Values{}
	params.Set("api_key", strings.TrimSpace(c.APIKey))
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	c.addOptionalParams(params, false)

	return c.fetchList(ctx, c.baseURL()+"/gifs/trending?"+params.Encode())
}

func (c *Client) addOptionalParams(params url.Values, includeLang bool) {
	if c == nil {
		return
	}
	if r := strings.TrimSpace(c.Rating); r != "" {
		params.Set("rating", r)
	}
	if includeLang {
		if l := strings.TrimSpace(c.Lang); l != "" {
			params.Set("lang", l)
		}
	}
	if b := strings.TrimSpace(c.Bundle); b != "" {
		params.Set("bundle", b)
	}
}

func clampPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func (c *Client) fetchList(ctx context.Context, endpoint string) (SearchResult, error) {
	apiKey := ""
	if c != nil {
		apiKey = strings.TrimSpace(c.APIKey)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return SearchResult{}, sanitizeErr(err, apiKey)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent())

	resp, err := c.apiHTTP().Do(req)
	if err != nil {
		return SearchResult{}, sanitizeErr(err, apiKey)
	}
	defer resp.Body.Close()

	body, err := readBounded(resp.Body, maxAPIResponseBytes)
	if err != nil {
		return SearchResult{}, sanitizeErr(err, apiKey)
	}

	var raw listResponse
	jsonErr := json.Unmarshal(body, &raw)

	if resp.StatusCode != http.StatusOK {
		return SearchResult{}, buildAPIError(resp.StatusCode, resp.Header, raw.Meta, raw.Message)
	}
	if jsonErr != nil {
		return SearchResult{}, fmt.Errorf("decoding GIPHY response: %w", jsonErr)
	}
	if raw.Meta.Status != 0 && raw.Meta.Status != http.StatusOK {
		return SearchResult{}, buildAPIError(raw.Meta.Status, resp.Header, raw.Meta, raw.Message)
	}

	gifs := make([]GIF, 0, len(raw.Data))
	for _, item := range raw.Data {
		g, ok := convertGIF(item)
		if ok {
			gifs = append(gifs, g)
		}
	}

	count := raw.Pagination.Count
	if count == 0 && len(gifs) > 0 {
		count = len(gifs)
	}
	total := raw.Pagination.TotalCount
	if total == 0 && count > 0 {
		total = raw.Pagination.Offset + count
	}

	return SearchResult{
		GIFs:       gifs,
		TotalCount: total,
		Count:      count,
		Offset:     raw.Pagination.Offset,
	}, nil
}

// ResolveOEmbed resolves a single giphy.com page URL (for example
// https://giphy.com/gifs/...) into a GIF with a direct media URL using
// GIPHY's public keyless oEmbed endpoint.
func (c *Client) ResolveOEmbed(ctx context.Context, pageURL string) (GIF, error) {
	u := strings.TrimSpace(pageURL)
	if err := validateHTTPURL(u); err != nil {
		return GIF{}, err
	}
	if !IsPageURL(u) {
		return GIF{}, fmt.Errorf("not a GIPHY page URL: %s", u)
	}
	endpoint := c.oEmbedURL() + "?url=" + url.QueryEscape(u)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return GIF{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent())

	resp, err := c.apiHTTP().Do(req)
	if err != nil {
		return GIF{}, err
	}
	defer resp.Body.Close()

	body, err := readBounded(resp.Body, maxAPIResponseBytes)
	if err != nil {
		return GIF{}, err
	}
	if resp.StatusCode != http.StatusOK {
		var errBody struct {
			Meta    apiMeta `json:"meta"`
			Message string  `json:"message"`
		}
		_ = json.Unmarshal(body, &errBody)
		return GIF{}, buildAPIError(resp.StatusCode, resp.Header, errBody.Meta, errBody.Message)
	}

	var oe oEmbedResponse
	if err := json.Unmarshal(body, &oe); err != nil {
		return GIF{}, fmt.Errorf("decoding GIPHY oEmbed response: %w", err)
	}
	mediaURL := strings.TrimSpace(oe.URL)
	if mediaURL == "" {
		return GIF{}, errors.New("GIPHY oEmbed response did not include a media URL")
	}
	if err := validateHTTPURL(mediaURL); err != nil {
		return GIF{}, fmt.Errorf("GIPHY oEmbed returned invalid media URL: %w", err)
	}

	return GIF{
		ID:             extractIDFromURL(u, mediaURL),
		Title:          strings.TrimSpace(oe.Title),
		PreviewURL:     mediaURL,
		PreviewWidth:   oe.Width,
		PreviewHeight:  oe.Height,
		AnimPreviewURL: mediaURL,
		SendURL:        mediaURL,
		Width:          oe.Width,
		Height:         oe.Height,
		GiphyURL:       u,
	}, nil
}

// IsPageURL reports whether rawURL looks like a giphy.com GIF page link
// (which can be resolved with ResolveOEmbed) rather than a direct image file.
func IsPageURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "giphy.com", "www.giphy.com":
		p := strings.ToLower(u.Path)
		return strings.HasPrefix(p, "/gifs/") || strings.HasPrefix(p, "/embed/")
	case "gph.is":
		return len(strings.Trim(u.Path, "/")) > 0
	default:
		return false
	}
}

// Download fetches rawURL up to maxBytes, respecting context cancellation and
// the client's download timeout. If maxBytes <= 0, DefaultMaxGIFBytes is used.
// It returns the downloaded bytes and the sniffed MIME type.
func (c *Client) Download(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	u := strings.TrimSpace(rawURL)
	if err := validateHTTPURL(u); err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxGIFBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "image/gif,image/webp,image/png,image/jpeg,*/*")
	req.Header.Set("User-Agent", c.userAgent())

	resp, err := c.downloadHTTP().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", &APIError{
			StatusCode: resp.StatusCode,
			Message:    http.StatusText(resp.StatusCode),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	}
	if resp.ContentLength > maxBytes {
		return nil, "", fmt.Errorf("%w (%d bytes, limit %d)", ErrTooLarge, resp.ContentLength, maxBytes)
	}

	data, err := readBounded(resp.Body, maxBytes)
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", errors.New("downloaded file is empty")
	}
	return data, http.DetectContentType(data), nil
}

// DownloadToCache downloads rawURL into cacheDir using a deterministic hashed
// filename derived from cacheKey (or rawURL if cacheKey is empty). If a
// non-empty cached file already exists, its path is returned without hitting
// the network. Files are written atomically with 0600 permissions.
func (c *Client) DownloadToCache(ctx context.Context, rawURL, cacheDir, cacheKey string, maxBytes int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("cache directory is empty")
	}
	if cacheKey == "" {
		cacheKey = strings.TrimSpace(rawURL)
	}
	hash := cacheHash(cacheKey)

	if existing := findCached(cacheDir, hash); existing != "" {
		return existing, nil
	}

	data, mime, err := c.Download(ctx, rawURL, maxBytes)
	if err != nil {
		return "", err
	}
	return writeCached(cacheDir, hash, extForMIME(mime), data)
}

// DownloadPreview fetches and caches the thumbnail image for g into cacheDir.
func (c *Client) DownloadPreview(ctx context.Context, g GIF, cacheDir string) (string, error) {
	if strings.TrimSpace(g.PreviewURL) == "" {
		return "", errors.New("GIF has no preview URL")
	}
	key := "giphy:preview:" + g.ID + ":" + g.PreviewURL
	return c.DownloadToCache(ctx, g.PreviewURL, cacheDir, key, DefaultMaxPreviewBytes)
}

// DownloadAnimPreview fetches and caches the small animated preview GIF for g
// into cacheDir, verifying that the downloaded content is image/gif and stays
// within DefaultMaxAnimPreviewBytes.
func (c *Client) DownloadAnimPreview(ctx context.Context, g GIF, cacheDir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rawURL := strings.TrimSpace(g.AnimPreviewURL)
	if rawURL == "" {
		return "", errors.New("GIF has no animated preview URL")
	}
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("cache directory is empty")
	}
	key := "giphy:anim:" + g.ID + ":" + rawURL
	hash := cacheHash(key)

	cached := filepath.Join(cacheDir, hash+".gif")
	if st, err := os.Stat(cached); err == nil && st.Size() > 0 {
		return cached, nil
	}

	data, mime, err := c.Download(ctx, rawURL, DefaultMaxAnimPreviewBytes)
	if err != nil {
		return "", err
	}
	if mime != "image/gif" {
		return "", fmt.Errorf("expected image/gif, got %s", mime)
	}
	return writeCached(cacheDir, hash, ".gif", data)
}

// DownloadGIF fetches and caches the sendable animated GIF for g into cacheDir,
// verifying that the downloaded content is image/gif for Messenger upload.
func (c *Client) DownloadGIF(ctx context.Context, g GIF, cacheDir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(g.SendURL) == "" {
		return "", errors.New("GIF has no send URL")
	}
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("cache directory is empty")
	}
	key := "giphy:gif:" + g.ID + ":" + g.SendURL
	hash := cacheHash(key)

	cached := filepath.Join(cacheDir, hash+".gif")
	if st, err := os.Stat(cached); err == nil && st.Size() > 0 {
		return cached, nil
	}

	data, mime, err := c.Download(ctx, g.SendURL, DefaultMaxGIFBytes)
	if err != nil {
		return "", err
	}
	if mime != "image/gif" {
		return "", fmt.Errorf("expected image/gif, got %s", mime)
	}
	return writeCached(cacheDir, hash, ".gif", data)
}

// --- JSON wire types ---

type listResponse struct {
	Data       []apiGIF      `json:"data"`
	Pagination apiPagination `json:"pagination"`
	Meta       apiMeta       `json:"meta"`
	Message    string        `json:"message"`
}

type apiPagination struct {
	TotalCount int `json:"total_count"`
	Count      int `json:"count"`
	Offset     int `json:"offset"`
}

type apiMeta struct {
	Status     int    `json:"status"`
	Msg        string `json:"msg"`
	ErrorCode  string `json:"error_code"`
	ResponseID string `json:"response_id"`
}

type apiGIF struct {
	ID     string               `json:"id"`
	Title  string               `json:"title"`
	URL    string               `json:"url"`
	Source string               `json:"source"`
	Rating string               `json:"rating"`
	Images map[string]rendition `json:"images"`
}

type rendition struct {
	URL    string `json:"url"`
	Width  string `json:"width"`
	Height string `json:"height"`
	Size   string `json:"size"`
	MP4    string `json:"mp4"`
}

func (r rendition) parsed() (rawURL string, w, h int, size int64) {
	rawURL = strings.TrimSpace(r.URL)
	w, _ = strconv.Atoi(strings.TrimSpace(r.Width))
	h, _ = strconv.Atoi(strings.TrimSpace(r.Height))
	size, _ = strconv.ParseInt(strings.TrimSpace(r.Size), 10, 64)
	return rawURL, w, h, size
}

type oEmbedResponse struct {
	Title  string `json:"title"`
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// --- rendition selection ---

var previewOrder = []string{
	"downsized_still",
	"fixed_width_still",
	"fixed_height_still",
	"original_still",
	"fixed_width_small_still",
	"fixed_height_small_still",
	"fixed_width",
	"fixed_height",
	"downsized",
	"fixed_width_downsampled",
	"fixed_height_downsampled",
	"fixed_width_small",
	"fixed_height_small",
	"original",
}

var animPreviewOrder = []string{
	"fixed_width",
	"fixed_height",
	"downsized",
	"fixed_width_downsampled",
	"fixed_height_downsampled",
	"fixed_width_small",
	"fixed_height_small",
	"preview_gif",
}

var sendOrder = []string{
	"downsized_medium",
	"downsized",
	"downsized_large",
	"fixed_width",
	"fixed_height",
	"original",
}

var mp4Order = []string{
	"original",
	"fixed_width",
	"fixed_height",
	"downsized_small",
}

func convertGIF(item apiGIF) (GIF, bool) {
	previewURL, pw, ph, _ := pickFirst(item.Images, previewOrder)
	rawSendURL, sw, sh, sendSize := pickSend(item.Images)
	animURL, animSize := pickAnimPreview(item.Images, rawSendURL, sendSize)
	sendURL := rawSendURL
	if sendURL == "" {
		sendURL, sw, sh = previewURL, pw, ph
	}
	if previewURL == "" {
		previewURL, pw, ph = sendURL, sw, sh
	}
	if sendURL == "" && previewURL == "" {
		return GIF{}, false
	}
	// Fall back to original dimensions if the chosen send rendition omitted them.
	if sw == 0 || sh == 0 {
		if orig, ok := item.Images["original"]; ok {
			_, ow, oh, _ := orig.parsed()
			if sw == 0 {
				sw = ow
			}
			if sh == 0 {
				sh = oh
			}
		}
	}
	return GIF{
		ID:              strings.TrimSpace(item.ID),
		Title:           strings.TrimSpace(item.Title),
		PreviewURL:      previewURL,
		PreviewWidth:    pw,
		PreviewHeight:   ph,
		AnimPreviewURL:  animURL,
		AnimPreviewSize: animSize,
		SendURL:         sendURL,
		SendSize:        sendSize,
		MP4URL:          pickMP4(item.Images),
		Width:           sw,
		Height:          sh,
		GiphyURL:        strings.TrimSpace(item.URL),
		SourceURL:       strings.TrimSpace(item.Source),
		Rating:          strings.TrimSpace(item.Rating),
	}, true
}

// pickAnimPreview chooses an animated GIF rendition for TUI previews,
// capping reported byte size at DefaultMaxAnimPreviewBytes and falling back to
// sendURL when it fits within that limit.
func pickAnimPreview(images map[string]rendition, sendURL string, sendSize int64) (string, int64) {
	for _, name := range animPreviewOrder {
		r, ok := images[name]
		if !ok {
			continue
		}
		u, _, _, sz := r.parsed()
		if u != "" && sz >= 0 && sz <= DefaultMaxAnimPreviewBytes {
			return u, sz
		}
	}
	if sendURL != "" && sendSize >= 0 && sendSize <= DefaultMaxAnimPreviewBytes {
		return sendURL, sendSize
	}
	return "", 0
}

func pickFirst(images map[string]rendition, names []string) (string, int, int, int64) {
	for _, name := range names {
		r, ok := images[name]
		if !ok {
			continue
		}
		u, w, h, sz := r.parsed()
		if u != "" {
			return u, w, h, sz
		}
	}
	return "", 0, 0, 0
}

// pickSend prefers the original GIF when its reported size is reasonable for
// Messenger (<= 5 MiB). Otherwise it prefers the first rendition in sendOrder
// that fits within DefaultMaxGIFBytes, falling back to any available rendition.
func pickSend(images map[string]rendition) (string, int, int, int64) {
	if orig, ok := images["original"]; ok {
		u, w, h, sz := orig.parsed()
		if u != "" && sz > 0 && sz <= maxPreferredSendBytes {
			return u, w, h, sz
		}
	}
	for _, name := range sendOrder {
		r, ok := images[name]
		if !ok {
			continue
		}
		u, w, h, sz := r.parsed()
		if u != "" && (sz == 0 || sz <= DefaultMaxGIFBytes) {
			return u, w, h, sz
		}
	}
	return pickFirst(images, sendOrder)
}

func pickMP4(images map[string]rendition) string {
	for _, name := range mp4Order {
		if r, ok := images[name]; ok {
			if u := strings.TrimSpace(r.MP4); u != "" {
				return u
			}
		}
	}
	return ""
}

// --- helpers ---

func validateHTTPURL(rawURL string) error {
	if rawURL == "" {
		return errors.New("URL is empty")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) || u.Host == "" {
		return fmt.Errorf("unsupported URL scheme or missing host: %s", rawURL)
	}
	return nil
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w (limit %d bytes)", ErrTooLarge, maxBytes)
	}
	return data, nil
}

func buildAPIError(status int, hdr http.Header, meta apiMeta, fallbackMsg string) *APIError {
	msg := strings.TrimSpace(meta.Msg)
	if msg == "" {
		msg = strings.TrimSpace(fallbackMsg)
	}
	return &APIError{
		StatusCode: status,
		Message:    msg,
		ErrorCode:  strings.TrimSpace(meta.ErrorCode),
		ResponseID: strings.TrimSpace(meta.ResponseID),
		RetryAfter: parseRetryAfter(hdr.Get("Retry-After")),
	}
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

func scrubKey(s, apiKey string) string {
	if apiKey == "" || s == "" {
		return s
	}
	escaped := url.QueryEscape(apiKey)
	if escaped != "" && escaped != apiKey {
		s = strings.ReplaceAll(s, escaped, "REDACTED")
	}
	return strings.ReplaceAll(s, apiKey, "REDACTED")
}

func sanitizeErr(err error, apiKey string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		scrubbedURL := ue.URL
		if scrubbedURL != "" {
			if u, parseErr := url.Parse(scrubbedURL); parseErr == nil {
				q := u.Query()
				if q.Has("api_key") {
					q.Set("api_key", "REDACTED")
					u.RawQuery = q.Encode()
					scrubbedURL = u.String()
				}
			}
			scrubbedURL = scrubKey(scrubbedURL, apiKey)
		}
		inner := sanitizeErr(ue.Err, apiKey)
		if scrubbedURL != ue.URL || inner != ue.Err {
			return &url.Error{Op: ue.Op, URL: scrubbedURL, Err: inner}
		}
	}
	if apiKey != "" {
		orig := err.Error()
		scrubbed := scrubKey(orig, apiKey)
		if scrubbed != orig {
			return &redactedError{msg: scrubbed, err: err}
		}
	}
	return err
}

func cacheHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

var cachedImageExts = []string{".gif", ".webp", ".png", ".jpg", ".bin"}

func findCached(dir, hash string) string {
	for _, ext := range cachedImageExts {
		p := filepath.Join(dir, hash+ext)
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p
		}
	}
	return ""
}

func extForMIME(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/gif":
		return ".gif"
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".bin"
	}
}

func writeCached(dir, hash, ext string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, hash+ext)
	tmp, err := os.CreateTemp(dir, hash+".*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}

func extractIDFromURL(pageURL, mediaURL string) string {
	// Media URLs usually look like https://media1.giphy.com/media/<id>/giphy.gif
	if u, err := url.Parse(mediaURL); err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i := 0; i < len(parts)-1; i++ {
			if parts[i] == "media" && parts[i+1] != "" {
				// Skip version tokens like v1.Y2lk... if present, taking the
				// segment immediately before the filename.
				if len(parts) >= 3 {
					return parts[len(parts)-2]
				}
				return parts[i+1]
			}
		}
	}
	// Page URLs usually look like https://giphy.com/gifs/some-slug-<id>
	if u, err := url.Parse(pageURL); err == nil {
		base := path.Base(strings.TrimRight(u.Path, "/"))
		if base != "" && base != "." && base != "/" {
			if idx := strings.LastIndex(base, "-"); idx >= 0 && idx+1 < len(base) {
				return base[idx+1:]
			}
			return base
		}
	}
	return ""
}
