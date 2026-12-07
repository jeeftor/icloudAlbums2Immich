package icloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Resource identifies a downloadable rendition and its stable fingerprint.
type Resource struct {
	URL         string `json:"-"`
	Fingerprint string
	Filename    string
	Size        int64
}

// Item is one album entry, including any motion resource paired with its still.
type Item struct {
	ID      string
	Created time.Time
	Video   bool
	Live    bool
	Media   Resource
	Motion  *Resource
}

// Snapshot is a complete inventory. Failed reads return no snapshot.
type Snapshot []Item

// Hash returns a stable SHA-256 digest independent of URL expiry and item order.
func (s Snapshot) Hash() string {
	ordered := slices.Clone(s)
	slices.SortFunc(ordered, func(a, b Item) int { return strings.Compare(a.ID, b.ID) })
	data, _ := json.Marshal(ordered)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// Client reads anonymous Apple Shared Album endpoints.
type Client struct {
	HTTP     *http.Client
	Progress func(stage string, done, total int)
}

// progress reports inventory work when a caller supplied an observer.
func (c Client) progress(stage string, done, total int) {
	if c.Progress != nil {
		c.Progress(stage, done, total)
	}
}

var shareID = regexp.MustCompile(`^[a-zA-Z0-9_-]{10,128}$`)

// ParseLink validates a supported public URL and returns its format and token.
func ParseLink(link string) (format, token string, err error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", "", errors.New("expected a supported HTTPS iCloud Shared Album URL")
	}
	switch {
	case (u.Host == "www.icloud.com" || u.Host == "icloud.com") && strings.TrimSuffix(u.Path, "/") == "/sharedalbum":
		format, token = "Shared Streams", u.Fragment
	case u.Host == "photos.icloud.com" && strings.HasPrefix(u.Path, "/shared/album/") && u.Fragment == "":
		format, token = "CloudKit", strings.TrimSuffix(strings.TrimPrefix(u.Path, "/shared/album/"), "/")
	}
	if !shareID.MatchString(token) {
		return "", "", errors.New("expected a supported public iCloud Shared Album URL")
	}
	return format, token, nil
}

// ResolveLinks fills temporary URLs for a batch from a validated inventory.
type ResolveLinks func(context.Context, Snapshot) error

// Inventory returns a complete album listing and a resolver when links are obtained separately.
func (c Client) Inventory(ctx context.Context, link string) (Snapshot, ResolveLinks, error) {
	format, token, err := ParseLink(link)
	if err != nil {
		return nil, nil, err
	}
	if format == "CloudKit" {
		items, err := c.cloudKit(ctx, token)
		return items, nil, err
	}
	return c.sharedStreams(ctx, token)
}

// AppleURL checks that a resource stays on a recognized Apple HTTPS host.
func AppleURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, domain := range []string{"icloud.com", "icloud-content.com", "apple.com", "me.com", "cdn-apple.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}
