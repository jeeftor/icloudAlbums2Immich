package syncapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

type albumSource interface {
	Inventory(context.Context, string) (icloud.Snapshot, icloud.ResolveLinks, error)
}

var errLinksNeeded = errors.New("signed iCloud media links are required")

// Engine coordinates one-way reconciliation and owns the in-process worker slot.
type Engine struct {
	cfg      Config
	live     *configStore
	log      *slog.Logger
	apple    *http.Client
	source   albumSource
	remote   immich
	telegram *telegramNotifier
	mu       sync.Mutex
}

// configuration reads the effective configuration at the start of an operation.
func (e *Engine) configuration() (configSnapshot, error) {
	if e.live == nil {
		return configSnapshot{config: e.cfg}, nil
	}
	return e.live.read()
}

// NewEngine prepares independently scoped Apple and Immich HTTP clients.
func NewEngine(cfg Config, logger *slog.Logger) *Engine {
	apple := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !icloud.AppleURL(r.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	appleMetadata := *apple
	appleMetadata.Timeout = time.Minute
	server := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := strings.TrimRight(cfg.ImmichURL, "/")
	if !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	return &Engine{cfg: cfg, log: logger, apple: apple, source: icloud.Client{HTTP: &appleMetadata}, remote: immich{http: server, base: base, key: cfg.APIKey}, telegram: newTelegramNotifier(cfg)}
}

// Run selects an album or all albums and processes them in the worker slot.
func (e *Engine) Run(ctx context.Context, albumID string, preview bool) ([]Result, error) {
	if !e.mu.TryLock() {
		return nil, errBusy
	}
	defer e.mu.Unlock()
	return e.run(ctx, albumID, preview, nil)
}

// run executes under the worker slot and acquires the state directory writer lock.
func (e *Engine) run(ctx context.Context, albumID string, preview bool, report func(runUpdate)) ([]Result, error) {
	if report == nil {
		report = func(runUpdate) {}
	}
	cfg, err := e.configuration()
	if err != nil {
		return nil, err
	}
	var albums []Album
	for _, a := range cfg.config.Albums {
		if albumID == "" || a.ID == albumID {
			albums = append(albums, a)
		}
	}
	if len(albums) == 0 {
		if albumID == "" {
			return nil, nil
		}
		return nil, fmt.Errorf("unknown album %q", albumID)
	}
	if !preview {
		lock, err := lockSync(e.cfg.DataDir)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
		if err := clearTransfers(filepath.Join(e.cfg.DataDir, "transfers")); err != nil {
			return nil, err
		}
	}
	store, err := openState(ctx, e.cfg.DataDir, preview)
	if err != nil {
		return nil, err
	}
	defer store.close()
	var results []Result
	var failures error
	for _, a := range albums {
		if err := ctx.Err(); err != nil {
			return results, errors.Join(failures, err)
		}
		r := Result{AlbumID: a.ID, Started: time.Now().UTC()}
		skipped, err := e.reconcileWithCooldown(ctx, store, a, cfg.config.albumPrefix(), preview, &r, report)
		if errors.Is(context.Cause(ctx), errSyncStopped) {
			r.Stopped = true
		} else if err != nil {
			r.Error = err.Error()
			failures = errors.Join(failures, fmt.Errorf("album %s: %w", a.ID, err))
		}
		r.Finished = time.Now().UTC()
		results = append(results, r)
		if !preview && !skipped {
			recordContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := e.recordResult(recordContext, store, a.Name, r)
			cancel()
			if err != nil {
				failures = errors.Join(failures, err)
			}
		}
	}
	return results, failures
}

// reconcileWithCooldown applies the same Apple deadline to all run entry points.
func (e *Engine) reconcileWithCooldown(ctx context.Context, store stateStore, a Album, prefix string, preview bool, r *Result, report func(runUpdate)) (bool, error) {
	path := e.cooldownPath(a.URL)
	cooldown, err := readCooldown(path)
	if err != nil {
		return false, err
	}
	if cooldown.Until.After(r.Started) {
		r.RetryAt = &cooldown.Until
		return true, fmt.Errorf("iCloud requests paused until %s", cooldown.Until.UTC().Format(time.RFC3339))
	}
	err = e.reconcile(ctx, store, a, prefix, preview, r, report)
	var limited *icloud.ThrottleError
	if errors.As(err, &limited) {
		until, saveErr := recordThrottle(path, limited)
		if saveErr != nil {
			return false, errors.Join(err, saveErr)
		}
		r.RetryAt = &until
	} else if err == nil && !preview && cooldown.Failures > 0 {
		if err := clearCooldown(path, cooldown); err != nil {
			return false, fmt.Errorf("clear Apple cooldown: %w", err)
		}
	}
	return false, err
}

// clearTransfers removes this application's interrupted temporary downloads.
func clearTransfers(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "transfer-") && entry.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// itemFingerprint groups the chosen renditions without signed download URLs.
func itemFingerprint(i icloud.Item) string { return (icloud.Snapshot{i}).Hash() }

// mediaFingerprint identifies the selected Apple renditions independently of listing metadata.
func mediaFingerprint(i icloud.Item) string {
	motion := ""
	if i.Motion != nil {
		motion = i.Motion.Fingerprint
	}
	sig, _ := json.Marshal(struct {
		Primary string
		Motion  string
		Video   bool
		Live    bool
	}{i.Media.Fingerprint, motion, i.Video, i.Live})
	sum := sha256.Sum256(sig)
	return hex.EncodeToString(sum[:])
}

// membershipHash fingerprints a complete Immich membership read without assuming source IDs match.
func membershipHash(members map[string]bool) string {
	ids := make([]string, 0, len(members))
	for id := range members {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	raw, _ := json.Marshal(ids)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// reconcile checkpoints a validated public inventory before repairing memberships.
func (e *Engine) reconcile(ctx context.Context, store stateStore, a Album, prefix string, preview bool, r *Result, report func(runUpdate)) error {
	stage := func(label string, done, total int) {
		report(runUpdate{Album: a.Name, Stage: label, Done: done, Total: total})
	}
	stage("Reading iCloud album", 0, 0)
	state, err := store.load(ctx, a.ID)
	if err != nil {
		return err
	}
	identity := sourceIdentity(a.URL)
	if state.SourceIdentity != "" && state.SourceIdentity != identity {
		return errors.New("source changed for this album ID; configure it with a new ID")
	}
	source := e.source
	if client, ok := source.(icloud.Client); ok {
		client.Progress = stage
		source = client
	}
	items, resolve, err := source.Inventory(ctx, a.URL)
	if err != nil {
		return fmt.Errorf("read iCloud album: %w", err)
	}
	r.InventoryRead = true
	stage("Counting iCloud media", 0, len(items))
	present := make(map[string]bool)
	for _, i := range items {
		present[i.ID] = true
		switch {
		case i.Video:
			r.Videos++
		case i.Live:
			r.LivePhotos++
			if i.Motion == nil {
				r.MissingMotion++
			}
		default:
			r.Photos++
		}
	}
	if r.MissingMotion > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("Apple supplied only the still for %d Live Photos", r.MissingMotion))
	}
	previousHash, previousMembership, previousMode, previousAlbum := state.Hash, state.MembershipHash, state.Mode, state.RemoteID
	state.Hash = items.Hash()
	state.SourceIdentity = identity
	if !preview {
		if err := store.save(ctx, a.ID, state); err != nil {
			return err
		}
	}
	format, _, _ := icloud.ParseLink(a.URL)
	marker := "icloudAlbums2Immich:" + a.ID
	name := a.immichName(prefix)
	stage("Checking Immich album", 0, len(items))
	album, err := e.remote.findAlbum(ctx, state.RemoteID, marker)
	if err != nil {
		return fmt.Errorf("find Immich album: %w", err)
	}
	if album.ID != state.RemoteID {
		state.Owned = make(map[string]bool)
		state.RemoteID = album.ID
	}
	members, err := e.remote.members(ctx, album.ID)
	if err != nil {
		return fmt.Errorf("read Immich membership: %w", err)
	}
	state.MembershipHash = membershipHash(members)
	stage("Comparing iCloud and Immich", 0, len(items))
	rename := album.ID != "" && album.AlbumName != name
	description, backlink := updateAlbumBacklink(album.Description, a.ID, e.cfg.PublicOrigin)
	if preview {
		if rename {
			r.AlbumRename = &AlbumRename{From: album.AlbumName, To: name}
		}
		if description != album.Description {
			r.AlbumBacklink = &AlbumBacklink{URL: backlink}
		}
		observeMembership(&state, a.Mode, present)
		previewChanges(items, state, members, r)
		return nil
	}
	unchanged := previousHash == state.Hash && previousMembership == state.MembershipHash &&
		previousMode == a.Mode && previousAlbum == album.ID && album.ID != "" && !rename &&
		fullyReconciled(items, state, members)
	if album.ID == "" {
		description, _ = updateAlbumBacklink("Synced from an iCloud Shared Album ("+format+").\n"+marker, a.ID, e.cfg.PublicOrigin)
	}
	if album.ID == "" || rename || description != album.Description {
		album, err = e.remote.writeAlbum(ctx, album, name, description)
		if err != nil {
			return fmt.Errorf("write managed Immich album: %w", err)
		}
	}
	if unchanged {
		r.Reused = len(items)
		r.Processed = len(items)
		return nil
	}
	state.RemoteID = album.ID
	if err := store.save(ctx, a.ID, state); err != nil {
		return err
	}
	if err := e.reconcileMedia(ctx, store, a, state, members, items, resolve, r, stage); err != nil {
		return err
	}
	observeMembership(&state, a.Mode, present)
	for id, entry := range state.Items {
		if entry.Absent >= 2 {
			delete(state.Items, id)
			delete(state.Pending, id)
		}
	}
	for id := range state.Pending {
		if !present[id] {
			delete(state.Pending, id)
		}
	}
	state.MembershipHash = membershipHash(members)
	if err := store.save(ctx, a.ID, state); err != nil {
		return err
	}
	retired := unreferenced(state)
	for index, id := range retired {
		if err := ctx.Err(); err != nil {
			return err
		}
		stage("Detaching removed memberships", index, len(retired))
		if members[id] {
			detached, err := e.remote.membership(ctx, album.ID, id, false)
			if err != nil {
				return fmt.Errorf("detach managed membership: %w", err)
			}
			if detached {
				r.Detached++
			}
			delete(members, id)
		}
		delete(state.Owned, id)
		if err := store.save(ctx, a.ID, state); err != nil {
			return err
		}
	}
	if len(retired) > 0 {
		state.MembershipHash = membershipHash(members)
		return store.save(ctx, a.ID, state)
	}
	return nil
}

// observeMembership advances removals only after a complete reconciliation or in a preview copy.
func observeMembership(state *albumState, mode string, present map[string]bool) {
	for id, entry := range state.Items {
		if state.Mode != "" && state.Mode != mode {
			entry.Absent = 0
		}
		if present[id] || mode == "keep" {
			entry.Absent = 0
		} else {
			entry.Absent = min(entry.Absent+1, 2)
		}
		state.Items[id] = entry
	}
	state.Mode = mode
}

// reconcileMedia fills links only for items that still need bytes and finishes each batch before requesting another.
func (e *Engine) reconcileMedia(ctx context.Context, store stateStore, a Album, state albumState, members map[string]bool, items icloud.Snapshot, resolve icloud.ResolveLinks, r *Result, stage func(string, int, int)) error {
	reusable := make(map[string]itemState)
	for _, item := range state.Items {
		if item.MediaFingerprint != "" && item.AssetID != "" {
			reusable[item.MediaFingerprint] = item
		}
	}
	var failed bool
	process := func(item icloud.Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := e.reconcileItem(ctx, store, a, state, members, reusable, item, r)
		if errors.Is(err, errLinksNeeded) || errors.Is(err, icloud.ErrThrottled) {
			return err
		}
		if err != nil {
			failed = true
			r.Warnings = append(r.Warnings, err.Error())
		}
		r.Processed++
		stage("Syncing media", r.Processed, len(items))
		return nil
	}
	var batch icloud.Snapshot
	queued := make(map[string]bool)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		stage("Resolving iCloud media links", r.Processed, len(items))
		if err := resolve(ctx, batch); err != nil {
			return fmt.Errorf("resolve iCloud media links after %d of %d items: %w", r.Processed, len(items), err)
		}
		for _, item := range batch {
			if err := process(item); err != nil {
				return err
			}
		}
		batch = batch[:0]
		clear(queued)
		return nil
	}
	stage("Syncing media", 0, len(items))
	for _, item := range items {
		fingerprint := mediaFingerprint(item)
		if queued[fingerprint] {
			if err := flush(); err != nil {
				return err
			}
		}
		if err := process(item); err != nil {
			if !errors.Is(err, errLinksNeeded) || resolve == nil {
				return err
			}
			batch = append(batch, item)
			queued[fingerprint] = true
			if len(batch) == icloud.ClassicBatchSize {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed {
		return errors.New("one or more items could not be reconciled")
	}
	return nil
}

// fullyReconciled confirms the hash match leaves no outstanding reconciliation.
func fullyReconciled(items icloud.Snapshot, state albumState, members map[string]bool) bool {
	if len(state.Pending) != 0 || len(items) != len(state.Items) || len(unreferenced(state)) != 0 {
		return false
	}
	for _, item := range items {
		saved := state.Items[item.ID]
		if saved.Absent != 0 || !members[saved.AssetID] || saved.MediaFingerprint != mediaFingerprint(item) {
			return false
		}
	}
	return true
}

// reconcileItem uploads or reuses an item before retiring its old membership.
func (e *Engine) reconcileItem(ctx context.Context, store stateStore, a Album, state albumState, members map[string]bool, reusable map[string]itemState, i icloud.Item, r *Result) error {
	prior := state.Items[i.ID]
	wanted := itemFingerprint(i)
	media := mediaFingerprint(i)
	next := prior
	beforeUploads := r.Uploaded
	if !matchesItem(next, wanted, media) {
		next = state.Pending[i.ID]
		if !matchesItem(next, wanted, media) && reusable[media].AssetID != "" {
			next = reusable[media]
		}
	}
	if matchesItem(next, wanted, media) && !members[next.AssetID] {
		existing, err := e.remote.asset(ctx, next.AssetID)
		if missingAsset(err) {
			next.AssetID = ""
		} else if err != nil {
			return err
		} else {
			kind := "IMAGE"
			if i.Video {
				kind = "VIDEO"
			}
			if err := compatible(existing, kind, next.MotionID, !i.Video && !i.Live); err != nil {
				return err
			}
		}
	}
	if !matchesItem(next, wanted, media) {
		if i.Media.URL == "" {
			return errLinksNeeded
		}
		var err error
		next, err = e.importItem(ctx, store, a, state, i, next, r)
		if err != nil {
			return err
		}
		next.MediaFingerprint = media
		state.Pending[i.ID] = next
		if err := store.save(ctx, a.ID, state); err != nil {
			return err
		}
	}
	next.Fingerprint, next.MediaFingerprint, next.Absent = wanted, media, 0
	if r.Uploaded == beforeUploads {
		r.Reused++
	}
	wasMember := members[next.AssetID]
	if !wasMember {
		attached, err := e.remote.membership(ctx, state.RemoteID, next.AssetID, true)
		if err != nil {
			return fmt.Errorf("attach managed membership: %w", err)
		}
		members[next.AssetID] = true
		if attached {
			state.Owned[next.AssetID] = true
			r.Attached++
		}
	}
	reusable[media] = next
	if _, pending := state.Pending[i.ID]; wasMember && !pending && next == prior {
		return nil
	}
	state.Items[i.ID] = next
	delete(state.Pending, i.ID)
	return store.save(ctx, a.ID, state)
}

// matchesItem accepts either a previous listing match or the same selected media.
func matchesItem(item itemState, listing, media string) bool {
	return item.AssetID != "" && (item.Fingerprint == listing || item.MediaFingerprint == media)
}

// missingAsset recognizes statuses returned by the asset read for a missing ID.
func missingAsset(err error) bool { return errors.Is(err, statusError(404)) }

// previewChanges estimates work without downloading or applying changes.
func previewChanges(items icloud.Snapshot, state albumState, members map[string]bool, r *Result) {
	for _, i := range items {
		prior := state.Items[i.ID]
		if !matchesItem(prior, itemFingerprint(i), mediaFingerprint(i)) || !members[prior.AssetID] {
			r.Planned++
		}
	}
	for id, entry := range state.Items {
		if entry.Absent >= 2 {
			delete(state.Items, id)
		}
	}
	for _, id := range unreferenced(state) {
		if members[id] {
			r.Detached++
		}
	}
}

// unreferenced returns only tool-owned memberships without any retained source entry.
func unreferenced(state albumState) []string {
	referenced := make(map[string]bool)
	for _, item := range state.Items {
		referenced[item.AssetID] = true
	}
	var ids []string
	for id := range state.Owned {
		if !referenced[id] {
			ids = append(ids, id)
		}
	}
	return ids
}
