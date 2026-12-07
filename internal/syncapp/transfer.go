package syncapp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

type download struct {
	File *os.File
	Size int64
	SHA1 string
}

// close deletes the transfer file after its upload or failure.
func (d download) close() {
	_ = d.File.Close()
	_ = os.Remove(d.File.Name())
}

// download copies one media file to disk and computes its Immich checksum.
func (e *Engine) download(ctx context.Context, resource icloud.Resource) (download, error) {
	var result download
	err := retryTransfer(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.URL, nil)
		if err != nil {
			return errors.New("invalid media request")
		}
		resp, err := e.apple.Do(req)
		if err != nil {
			return errors.New("Apple media download failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			if err := icloud.RateLimitError(resp.StatusCode); err != nil {
				return err
			}
			return statusError(resp.StatusCode)
		}
		file, err := os.CreateTemp(filepath.Join(e.cfg.DataDir, "transfers"), "transfer-*")
		if err != nil {
			return err
		}
		d := download{File: file}
		checksum := sha1.New()
		reader := io.Reader(resp.Body)
		if resource.Size > 0 {
			reader = io.LimitReader(reader, resource.Size+1)
		}
		d.Size, err = io.Copy(io.MultiWriter(file, checksum), reader)
		if err != nil || d.Size == 0 || (resource.Size > 0 && resource.Size != d.Size) {
			d.close()
			return errors.New("Apple media download was incomplete")
		}
		d.SHA1 = hex.EncodeToString(checksum.Sum(nil))
		result = d
		return nil
	})
	return result, err
}

// retryTransfer retries transient transfer failures with cancellation.
func retryTransfer(ctx context.Context, run func() error) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = run()
		if err == nil || errors.Is(err, icloud.ErrThrottled) {
			return err
		}
		var status statusError
		if errors.As(err, &status) && status >= 400 && status < 500 && status != 408 && status != 429 {
			return err
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(1<<attempt) * 200 * time.Millisecond):
			}
		}
	}
	return err
}

// compatible verifies duplicate type and existing Live Photo linkage.
func compatible(a asset, kind, motionID string, requireUnlinked bool) error {
	if a.IsTrashed || a.Type != kind || (motionID != "" && a.LivePhotoVideoID != motionID) ||
		(requireUnlinked && a.LivePhotoVideoID != "") {
		return errors.New("incompatible duplicate in Immich; existing Live Photo linkage preserved")
	}
	return nil
}

// sendMedia reuses an acceptable checksum match or uploads the file.
func (e *Engine) sendMedia(ctx context.Context, d download, r icloud.Resource, stamp time.Time, kind, motionID string, hidden, requireUnlinked bool, result *Result) (string, error) {
	var id string
	err := retryTransfer(ctx, func() error {
		existing, err := e.remote.duplicate(ctx, d.SHA1)
		if err != nil {
			return err
		}
		if existing != "" {
			id = existing
			return nil
		}
		a, reused, err := e.remote.upload(ctx, d.File, d.Size, r.Filename, stamp, motionID, hidden)
		if err != nil {
			return err
		}
		id = a.ID
		if !reused {
			result.Uploaded++
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	a, err := e.remote.asset(ctx, id)
	if err != nil {
		return "", err
	}
	if hidden && a.Visibility != "hidden" {
		return "", errors.New("incompatible motion duplicate in Immich; existing video visibility preserved")
	}
	if err := compatible(a, kind, motionID, requireUnlinked); err != nil {
		return "", err
	}
	return id, nil
}

// importItem checkpoints motion separately so a failed still can resume.
func (e *Engine) importItem(ctx context.Context, store stateStore, a Album, state albumState, item icloud.Item, prior itemState, result *Result) (itemState, error) {
	still, err := e.download(ctx, item.Media)
	if err != nil {
		return prior, fmt.Errorf("primary download: %w", err)
	}
	defer still.close()
	motionID := ""
	if item.Motion != nil {
		r := *item.Motion
		if prior.MotionFingerprint == r.Fingerprint && prior.MotionID != "" {
			a, err := e.remote.asset(ctx, prior.MotionID)
			if err == nil && compatible(a, "VIDEO", "", false) == nil {
				motionID = prior.MotionID
			} else if err != nil && !errors.Is(err, statusError(404)) {
				return prior, err
			}
		}
		if motionID == "" {
			motion, err := e.download(ctx, r)
			if err != nil {
				return prior, fmt.Errorf("motion download: %w", err)
			}
			defer motion.close()
			motionID, err = e.sendMedia(ctx, motion, r, item.Created, "VIDEO", "", true, false, result)
			if err != nil {
				return prior, fmt.Errorf("motion upload: %w", err)
			}
			prior.MotionID, prior.MotionFingerprint = motionID, r.Fingerprint
			state.Pending[item.ID] = prior
			if err := store.save(ctx, a.ID, state); err != nil {
				return prior, err
			}
		}
	}
	kind := "IMAGE"
	if item.Video {
		kind = "VIDEO"
	}
	assetID, err := e.sendMedia(ctx, still, item.Media, item.Created, kind, motionID, false, !item.Video && !item.Live, result)
	if err != nil {
		return prior, fmt.Errorf("primary upload: %w", err)
	}
	next := itemState{AssetID: assetID, Fingerprint: itemFingerprint(item), MotionID: motionID}
	if item.Motion != nil {
		next.MotionFingerprint = item.Motion.Fingerprint
	}
	return next, nil
}
