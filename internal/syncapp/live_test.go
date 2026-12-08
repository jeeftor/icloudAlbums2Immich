package syncapp

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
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
	for _, a := range []struct{ ID, Secret, Format, RequiredStill string }{
		{"classic", "ICLOUD_CLASSIC_ALBUM_URL", "Shared Streams", "photo"},
		{"cloudkit", "ICLOUD_CLOUDKIT_ALBUM_URL", "CloudKit", "Live Photo pair"},
	} {
		t.Run(a.ID, func(t *testing.T) {
			link := os.Getenv(a.Secret)
			if link == "" {
				t.Skip("controlled album unavailable")
			}
			format, _, err := icloud.ParseLink(link)
			if err != nil || format != a.Format {
				t.Fatal("controlled album has the wrong link format")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			cfg := Config{ImmichURL: server, APIKey: key, DataDir: t.TempDir(), PublicOrigin: "https://sync.example.org", Albums: []Album{{ID: a.ID, Name: "Acceptance " + a.ID, URL: link, Mode: "mirror"}}}
			e := NewEngine(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			var version struct{ Major, Minor, Patch int }
			if err := e.remote.json(ctx, http.MethodGet, "/server/version", nil, &version); err != nil || version.Major != 3 || version.Minor != 4 || version.Patch != 2 {
				t.Fatalf("requires Immich v3.4.2, got %+v (%v)", version, err)
			}
			album, resolve, err := e.source.Inventory(ctx, link)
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
			if !roles["video"] || !roles[a.RequiredStill] {
				t.Fatalf("the controlled album must expose a standalone video and a %s", a.RequiredStill)
			}
			t.Logf("Read %d inventory entries from %s in one source read", len(album), a.Format)
			source := &fixtureSource{items: samples, resolve: resolve}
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
			e.cfg.Albums[0].Name += " renamed"
			renamed := run()
			albumAfterRename, err := e.remote.findAlbum(ctx, state.RemoteID, "icloudAlbums2Immich:"+a.ID)
			if err != nil || albumAfterRename.ID != state.RemoteID || albumAfterRename.AlbumName != "[iCloud] "+e.cfg.Albums[0].Name ||
				renamed.Uploaded != 0 || renamed.Attached != 0 || renamed.Detached != 0 ||
				!strings.Contains(albumAfterRename.Description, "Sync dashboard: https://sync.example.org/#album-"+a.ID) {
				t.Fatalf("expected an in-place rename with no media changes: %v", err)
			}
			playbackTargets := os.Getenv("TEST_IMMICH_PLAYBACK_TARGETS")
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
				if sample.Motion != nil && (ref.MotionID == "" || got.LivePhotoVideoID != ref.MotionID) {
					t.Fatal("motion link missing")
				}
				if playbackTargets != "" && (sample.Video || sample.Motion != nil) {
					media := "live"
					if sample.Video {
						media = "video"
					}
					file, err := os.OpenFile(playbackTargets, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, writeErr := fmt.Fprintln(file, media, ref.AssetID)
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
			t.Logf("verified Immich v3.4.2 upload, repeat sync, rename, and detachment across %d sampled media roles", len(roles))
			for role := range roles {
				t.Logf("Immich sample role: %s", role)
			}
		})
	}
}
