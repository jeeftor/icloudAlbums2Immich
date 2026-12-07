package syncapp

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

// TestLiveImmich exercises sampled public media against the disposable release target.
func TestLiveImmich(t *testing.T) {
	server, key := os.Getenv("TEST_IMMICH_URL"), os.Getenv("TEST_IMMICH_API_KEY")
	if server == "" || key == "" {
		t.Skip("disposable Immich server unavailable")
	}
	for _, a := range []struct{ ID, Secret string }{
		{"classic", "ICLOUD_CLASSIC_ALBUM_URL"},
		{"cloudkit", "ICLOUD_CLOUDKIT_ALBUM_URL"},
	} {
		t.Run(a.ID, func(t *testing.T) {
			link := os.Getenv(a.Secret)
			if link == "" {
				t.Skip("controlled album unavailable")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			cfg := Config{ImmichURL: server, APIKey: key, DataDir: t.TempDir(), Albums: []Album{{ID: a.ID, Name: "Acceptance " + a.ID, URL: link, Mode: "mirror"}}}
			e := NewEngine(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			var version struct{ Major, Minor, Patch int }
			if err := e.remote.json(ctx, http.MethodGet, "/server/version", nil, &version); err != nil || version.Major != 3 || version.Minor != 4 || version.Patch != 2 {
				t.Fatalf("requires Immich v3.4.2, got %+v (%v)", version, err)
			}
			album, err := e.source.Read(ctx, link)
			if err != nil {
				t.Fatalf("read controlled album: %v", err)
			}
			var samples icloud.Snapshot
			roles := make(map[string]bool)
			for _, i := range album {
				role := "photo"
				switch {
				case i.Video:
					role = "video"
				case i.Motion != nil:
					role = "Live Photo pair"
				case i.Live:
					role = "Live Photo still"
				}
				if !roles[role] {
					roles[role] = true
					samples = append(samples, i)
				}
			}
			if len(samples) == 0 {
				t.Fatal("controlled album is empty")
			}
			source := &fixtureSource{items: samples}
			e.source = source
			run := func() Result {
				t.Helper()
				results, err := e.Run(ctx, a.ID, false)
				if len(results) != 1 {
					t.Fatalf("sync result unavailable: %v", err)
				}
				if err != nil {
					t.Fatalf("sync failed: %v; %v", err, results[0].Warnings)
				}
				return results[0]
			}
			first := run()
			if first.Attached != len(samples) {
				t.Fatalf("attached %d of %d samples", first.Attached, len(samples))
			}
			repeat := run()
			if repeat.Uploaded != 0 || repeat.Attached != 0 || repeat.Detached != 0 {
				t.Fatal("repeat sync changed Immich")
			}
			store, err := openState(ctx, cfg.DataDir, true)
			if err != nil {
				t.Fatal(err)
			}
			defer store.close()
			state, err := store.load(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, sample := range samples {
				ref := state.Items[sample.ID]
				kind := "IMAGE"
				if sample.Video {
					kind = "VIDEO"
				}
				got, err := e.remote.asset(ctx, ref.AssetID)
				if err != nil || got.Type != kind {
					t.Fatalf("sample asset type was not preserved: %v", err)
				}
				motionOrVideo := ref.MotionID
				if sample.Motion != nil && (ref.MotionID == "" || got.LivePhotoVideoID != ref.MotionID) {
					t.Fatal("motion link missing")
				}
				if sample.Video {
					motionOrVideo = ref.AssetID
				}
				if motionOrVideo != "" {
					if err := e.remote.request(ctx, http.MethodGet, "/assets/"+url.PathEscape(motionOrVideo)+"/video/playback", "", nil, 0, nil); err != nil {
						t.Fatalf("video playback endpoint: %v", err)
					}
				}
				if sample.Motion != nil && os.Getenv("TEST_IMMICH_LIVE_STILLS") != "" {
					file, err := os.OpenFile(os.Getenv("TEST_IMMICH_LIVE_STILLS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, writeErr := io.WriteString(file, ref.AssetID+"\n")
					if err := file.Close(); err != nil {
						t.Fatal(err)
					}
					if writeErr != nil {
						t.Fatal(writeErr)
					}
				}
			}
			source.items = samples[1:]
			if run().Detached != 0 || run().Detached != 1 {
				t.Fatal("mirror did not wait two complete reads")
			}
			ref := state.Items[samples[0].ID]
			if _, err := e.remote.asset(ctx, ref.AssetID); err != nil {
				t.Fatalf("detachment removed the library asset: %v", err)
			}
			members, err := e.remote.members(ctx, state.RemoteID)
			if err != nil || members[ref.AssetID] {
				t.Fatalf("could not confirm detached membership: %v", err)
			}
			t.Logf("verified Immich v3.4.2 upload, repeat sync, and detachment for %d sampled media roles", len(roles))
			for role := range roles {
				t.Logf("Immich sample role: %s", role)
			}
		})
	}
}
