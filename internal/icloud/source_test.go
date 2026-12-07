package icloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type testTransport func(*http.Request) (*http.Response, error)

// RoundTrip intercepts Apple requests using synthetic protocol responses.
func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answer returns a synthetic JSON response.
func answer(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

const classicLink = "https://www.icloud.com/sharedalbum/#B0123456789abc"
const cloudLink = "https://photos.icloud.com/shared/album/Q12345678901234567890"
const resolution = `{"results":[{"zoneID":{"zoneName":"fixture"},"anonymousPublicAccess":{"token":"temporary","databasePartition":"https://p23-ckdatabasews.icloud.com"}}]}`
const master = `{"recordName":"master","recordType":"CPLMaster","fields":{"itemType":{"value":"public.heic"},"resOriginalFileType":{"value":"public.heic"},"resOriginalRes":{"value":{"downloadURL":"https://cvws.icloud-content.com/asset/${f}?signed=1","fileChecksum":"still"}},"resOriginalVidComplRes":{"value":{"downloadURL":"https://cvws.icloud-content.com/asset/movie","fileChecksum":"motion"}}}}`
const record = `{"recordName":"asset","recordType":"CPLAsset","fields":{"masterRef":{"value":{"recordName":"master"}}}}`

// TestClassicInventory verifies that listing needs no signed links and resolution requests only its batch.
func TestClassicInventory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		photos := make([]classicEntry, 101)
		urls := make(map[string]map[string]string)
		for i := range photos {
			id := fmt.Sprintf("photo-%d", i)
			photos[i] = classicEntry{ID: id, Type: "photo", Derivatives: map[string]rendition{"2048": {Checksum: id, Size: 100}}}
			urls[id] = map[string]string{"url_location": "cvws.icloud-content.com", "url_path": "/" + id}
		}
		photos[0].Derivatives["Motion"] = rendition{Checksum: "motion", FileType: "com.apple.quicktime-movie"}
		urls["motion"] = map[string]string{"url_location": "cvws.icloud-content.com", "url_path": "/motion"}
		photos[1].Type = "video"
		photos[1].Derivatives["PosterFrame"] = rendition{Checksum: "poster", Size: 999}
		photos[2].Live = true
		var requests [][]string
		var times []time.Time
		client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "p23-sharedstreams.icloud.com" {
				return answer(330, `{"X-Apple-MMe-Host":"p45-sharedstreams.icloud.com"}`)
			}
			if strings.HasSuffix(r.URL.Path, "webstream") {
				data, _ := json.Marshal(map[string]any{"photos": photos, "photoCount": len(photos)})
				return answer(200, string(data))
			}
			var req struct{ PhotoGuids []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			requests = append(requests, req.PhotoGuids)
			times = append(times, time.Now())
			data, _ := json.Marshal(map[string]any{"items": urls})
			return answer(200, string(data))
		})}}
		items, resolve, err := client.Inventory(t.Context(), classicLink)
		if err != nil || len(items) != 101 || resolve == nil || len(requests) != 0 {
			t.Fatalf("inventory = %d items, %d link requests, error = %v", len(items), len(requests), err)
		}
		if items[0].Motion == nil || !items[1].Video || items[1].Media.Fingerprint != "photo-1" || !items[2].Live || items[2].Motion != nil {
			t.Fatal("inventory did not preserve the media roles")
		}
		before := items.Hash()
		if err := resolve(t.Context(), items[:25]); err != nil {
			t.Fatal(err)
		}
		if err := resolve(t.Context(), items[100:]); err != nil {
			t.Fatal(err)
		}
		if len(requests) != 2 || len(requests[0]) != 25 || len(requests[1]) != 1 || requests[1][0] != "photo-100" ||
			times[1].Sub(times[0]) < 500*time.Millisecond || items[0].Motion.URL == "" || items[50].Media.URL != "" || items.Hash() != before {
			t.Fatalf("unexpected resolution calls or result: %v", requests)
		}
	})
}

// TestAppleThrottle stops at the first limited request and retains a Retry-After deadline.
func TestAppleThrottle(t *testing.T) {
	for _, tt := range []struct {
		status int
		value  string
		want   time.Duration
	}{
		{509, "600", 10 * time.Minute},
		{http.StatusTooManyRequests, "Sat, 01 Jan 2000 00:30:00 GMT", 30 * time.Minute},
		{509, "", 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				resp, _ := answer(tt.status, "")
				resp.Header = http.Header{"Retry-After": {tt.value}}
				return resp, nil
			})}}
			items, _, err := client.Inventory(t.Context(), classicLink)
			var throttle *ThrottleError
			if calls != 1 || items != nil || !errors.As(err, &throttle) || throttle.Status != tt.status {
				t.Fatalf("got %d calls, %v, %v", calls, items, err)
			}
			if tt.want == 0 && !throttle.RetryAt.IsZero() || tt.want > 0 && throttle.RetryAt.Sub(time.Now()) != tt.want {
				t.Fatalf("retry deadline = %v", throttle.RetryAt)
			}
		})
	}
}

// TestCloudInventory checks pagination, multipart resources, and a stable hash.
func TestCloudInventory(t *testing.T) {
	pages := 0
	client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "resolve") {
			return answer(200, resolution)
		}
		pages++
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if pages == 1 {
			return answer(200, `{"records":[`+master+`],"continuationMarker":"next"}`)
		}
		if req["continuationMarker"] != "next" {
			t.Fatal("missing continuation")
		}
		return answer(200, `{"records":[`+record+`]}`)
	})}}
	s, _, err := client.Inventory(t.Context(), cloudLink)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 1 || pages != 2 || !s[0].Live || s[0].Motion == nil || !strings.HasSuffix(s[0].Media.Filename, ".heic") {
		t.Fatal("expected one complete HEIC and motion pair")
	}
	before := s.Hash()
	s[0].Media.URL = "https://example.invalid/different"
	s[0].Motion.URL = "https://example.invalid/different-motion"
	if s.Hash() != before {
		t.Fatal("signed URLs affected the hash")
	}
	s[0].Motion.Fingerprint = "updated"
	if s.Hash() == before {
		t.Fatal("motion update did not affect the hash")
	}
}

// TestSourceCompleteness distinguishes an explicit empty inventory from failure.
func TestSourceCompleteness(t *testing.T) {
	for _, tt := range []struct {
		name, link, body string
		status           int
		fail             bool
	}{
		{"classic empty", classicLink, `{"photos":[]}`, 200, false},
		{"classic missing inventory", classicLink, `{}`, 200, true},
		{"classic expired", classicLink, `{}`, 404, true},
		{"classic count mismatch", classicLink, `{"photos":[],"photoCount":1}`, 200, true},
		{"cloud empty", cloudLink, `{"records":[]}`, 200, false},
		{"cloud missing inventory", cloudLink, `{}`, 200, true},
		{"cloud missing master", cloudLink, `{"records":[` + record + `]}`, 200, true},
		{"cloud repeated cursor", cloudLink, `{"records":[],"continuationMarker":"loop"}`, 200, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "resolve") {
					return answer(200, resolution)
				}
				return answer(tt.status, tt.body)
			})}}
			s, _, err := client.Inventory(t.Context(), tt.link)
			if (err != nil) != tt.fail || (tt.fail && s != nil) || (!tt.fail && (s == nil || len(s) != 0)) {
				t.Fatalf("unexpected completeness: snapshot=%v error=%v", s, err)
			}
		})
	}
}

// TestCloudZoneFallback verifies a full terminal zone read and tombstones.
func TestCloudZoneFallback(t *testing.T) {
	pages := 0
	client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "resolve"):
			return answer(200, resolution)
		case strings.HasSuffix(r.URL.Path, "records/query"):
			return answer(400, `{}`)
		case strings.HasSuffix(r.URL.Path, "changes/zone"):
			pages++
			if pages == 1 {
				return answer(200, `{"zones":[{"records":[`+master+`,`+record+`],"moreComing":true,"syncToken":"first"}]}`)
			}
			var body struct{ Zones []struct{ SyncToken string } }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Zones) != 1 || body.Zones[0].SyncToken != "first" {
				t.Fatal("zone change request omitted its sync token")
			}
			return answer(200, `{"zones":[{"records":[{"recordName":"asset","deleted":true}],"moreComing":false}]}`)
		default:
			t.Fatal("unexpected Apple request")
			return nil, nil
		}
	})}}
	s, _, err := client.Inventory(t.Context(), cloudLink)
	if err != nil || s == nil || len(s) != 0 || pages != 2 {
		t.Fatalf("expected complete empty zone after tombstone: %v", err)
	}
}
