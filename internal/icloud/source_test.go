package icloud

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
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

// TestClassicInventory checks partition moves, URL batching, and media roles.
func TestClassicInventory(t *testing.T) {
	for _, tt := range []struct {
		name string
		want []int
	}{
		{"normal", []int{100, 1}},
		{"rejected", []int{100, 25, 25, 25, 25, 1}},
		{"incomplete", []int{100, 25, 25, 25, 25, 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checkClassicInventory(t, tt.name, tt.want)
			})
		})
	}
}

// checkClassicInventory verifies the initial and fallback batch sizes with mixed media.
func checkClassicInventory(t *testing.T, mode string, want []int) {
	t.Helper()
	var batches []int
	photos := make([]classicEntry, 101)
	urls := make(map[string]map[string]string)
	for i := range photos {
		id := fmt.Sprintf("photo-%d", i)
		photos[i] = classicEntry{ID: id, Type: "photo", Derivatives: map[string]rendition{"2048": {Checksum: id, Size: 100}}}
		urls[id] = map[string]string{"url_location": "cvws.icloud-content.com", "url_path": "/" + id}
	}
	photos[0].Live = true
	photos[0].Derivatives["Motion"] = rendition{Checksum: "motion", FileType: "com.apple.quicktime-movie"}
	urls["motion"] = map[string]string{"url_location": "cvws.icloud-content.com", "url_path": "/motion"}
	photos[1].Type = "video"
	photos[1].Derivatives["PosterFrame"] = rendition{Checksum: "poster", Size: 999}
	photos[2].Live = true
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
		batches = append(batches, len(req.PhotoGuids))
		if len(req.PhotoGuids) > 25 {
			switch mode {
			case "rejected":
				return answer(400, `{}`)
			case "incomplete":
				return answer(200, `{"items": {}}`)
			}
		}
		data, _ := json.Marshal(map[string]any{"items": urls})
		return answer(200, string(data))
	})}}
	s, err := client.Read(t.Context(), classicLink)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 101 || !slices.Equal(batches, want) || s[0].Motion == nil || !s[1].Video || s[1].Media.Fingerprint != "photo-1" || !s[2].Live || s[2].Motion != nil {
		t.Fatalf("unexpected inventory roles or batching: count=%d, batches=%v", len(s), batches)
	}
}

// TestClassicThrottling exercises a throttled second batch with a synthetic clock.
func TestClassicThrottling(t *testing.T) {
	for _, tt := range []struct {
		name, retryAfter string
		status           int
		persistent       bool
		wait             time.Duration
	}{
		{"retry-after", "3", 509, false, 3 * time.Second},
		{"fallback persists", "", 509, true, 30 * time.Second},
		{"long retry-after", "180", http.StatusTooManyRequests, true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				photos := make([]classicEntry, 101)
				urls := make(map[string]map[string]string)
				for i := range photos {
					id := fmt.Sprintf("photo-%d", i)
					photos[i] = classicEntry{ID: id, Derivatives: map[string]rendition{"2048": {Checksum: id}}}
					urls[id] = map[string]string{"url_location": "cvws.icloud-content.com", "url_path": "/" + id}
				}
				inventory, _ := json.Marshal(map[string]any{"photos": photos})
				links, _ := json.Marshal(map[string]any{"items": urls})
				var batches []time.Time
				var secondBody string
				client := Client{HTTP: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/webstream") {
						return answer(200, string(inventory))
					}
					batches = append(batches, time.Now())
					body, _ := io.ReadAll(r.Body)
					if len(batches) == 2 {
						secondBody = string(body)
					} else if len(batches) == 3 && string(body) != secondBody {
						t.Fatal("retry changed the second batch")
					}
					if len(batches) == 2 || (len(batches) == 3 && tt.persistent) {
						resp, _ := answer(tt.status, "")
						resp.Header = http.Header{"Retry-After": {tt.retryAfter}}
						return resp, nil
					}
					return answer(200, string(links))
				})}}
				items, err := client.Read(t.Context(), classicLink)
				if tt.persistent && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", tt.status)) ||
					!strings.Contains(err.Error(), "after 100 of 101 items") || items != nil) {
					t.Fatalf("throttled inventory = %v, error = %v", items, err)
				}
				if !tt.persistent && (err != nil || len(items) != 101) {
					t.Fatalf("retried inventory = %d items, error = %v", len(items), err)
				}
				if len(batches) < 2 || batches[1].Sub(batches[0]) < 500*time.Millisecond {
					t.Fatalf("requests were not paced: %v", batches)
				}
				if tt.wait == 0 {
					if len(batches) != 2 {
						t.Fatalf("retried before the requested long wait: %v", batches)
					}
				} else if len(batches) != 3 || batches[2].Sub(batches[1]) != tt.wait {
					t.Fatalf("retry skipped the requested wait: %v", batches)
				}
			})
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
	s, err := client.Read(t.Context(), cloudLink)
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
			s, err := client.Read(t.Context(), tt.link)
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
	s, err := client.Read(t.Context(), cloudLink)
	if err != nil || s == nil || len(s) != 0 || pages != 2 {
		t.Fatalf("expected complete empty zone after tombstone: %v", err)
	}
}

// TestLivePublicAlbums checks configured controlled links without logging URLs or media.
func TestLivePublicAlbums(t *testing.T) {
	for _, test := range []struct{ Secret, Format string }{
		{"ICLOUD_CLASSIC_ALBUM_URL", "Shared Streams"},
		{"ICLOUD_CLOUDKIT_ALBUM_URL", "CloudKit"},
	} {
		t.Run(test.Format, func(t *testing.T) {
			link := os.Getenv(test.Secret)
			if link == "" {
				t.Skip("test album secret unavailable")
			}
			format, _, err := ParseLink(link)
			if err != nil || format != test.Format {
				t.Fatal("test album URL has an unexpected format")
			}
			httpClient := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) >= 5 || !AppleURL(r.URL.String()) {
					return http.ErrUseLastResponse
				}
				return nil
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			items, err := (Client{HTTP: httpClient}).Read(ctx, link)
			if err != nil {
				t.Fatalf("read controlled album: %v", err)
			}
			if len(items) == 0 {
				t.Fatal("controlled album needs sample media")
			}
			samples := make(map[string]Resource)
			for _, item := range items {
				switch {
				case item.Video:
					samples["video"] = item.Media
				case item.Live:
					samples["live still"] = item.Media
					if item.Motion != nil {
						samples["live motion"] = *item.Motion
					}
				default:
					samples["photo"] = item.Media
				}
			}
			for kind, resource := range samples {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.URL, nil)
				if err != nil {
					t.Fatalf("%s: invalid resource request", kind)
				}
				resp, err := httpClient.Do(req)
				if err != nil {
					t.Fatalf("%s: request failed", kind)
				}
				size, readErr := io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 || size == 0 || readErr != nil || (resource.Size > 0 && resource.Size != size) {
					t.Fatalf("%s: incomplete resource download", kind)
				}
				t.Logf("verified %s resource", kind)
			}
		})
	}
}
