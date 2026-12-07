package syncapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
	"golang.org/x/sys/unix"
)

type appleCooldown struct {
	Until    time.Time
	Failures int
}

// cooldownPath keys operational throttling by the redacted source identity.
func (e *Engine) cooldownPath(link string) string {
	return filepath.Join(e.cfg.DataDir, "apple-cooldown-"+sourceIdentity(link)+".json")
}

// readCooldown reads the deadline without creating or editing sync state.
func readCooldown(path string) (appleCooldown, error) {
	var cooldown appleCooldown
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cooldown, nil
	}
	if err != nil {
		return cooldown, fmt.Errorf("read Apple cooldown: %w", err)
	}
	if err := json.Unmarshal(raw, &cooldown); err != nil {
		return cooldown, fmt.Errorf("decode Apple cooldown: %w", err)
	}
	return cooldown, nil
}

// lockCooldown serializes updates made by the dashboard and separate CLI processes.
func lockCooldown(path string) (*os.File, error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(directory, "apple-cooldown.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock Apple cooldown: %w", err)
	}
	return file, nil
}

// recordThrottle stores an Apple deadline or calculates the next local cooldown.
func recordThrottle(path string, limited *icloud.ThrottleError) (time.Time, error) {
	lock, err := lockCooldown(path)
	if err != nil {
		return time.Time{}, err
	}
	defer lock.Close()
	cooldown, err := readCooldown(path)
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now().UTC()
	until := limited.RetryAt
	failures := min(max(0, cooldown.Failures), 3)
	if !until.After(now) {
		delay := 10 * time.Minute * time.Duration(1<<failures)
		delay += rand.N(delay / 10)
		until = now.Add(min(delay, time.Hour))
	}
	if until.Before(cooldown.Until) {
		until = cooldown.Until
	}
	raw, err := json.Marshal(appleCooldown{Until: until, Failures: min(failures+1, 3)})
	if err != nil {
		return time.Time{}, err
	}
	if err := writeAtomicFile(path, raw, true); err != nil {
		return time.Time{}, fmt.Errorf("save Apple cooldown: %w", err)
	}
	return until, nil
}

// clearCooldown resets a successful source's streak while preserving any newer throttle.
func clearCooldown(path string, previous appleCooldown) error {
	lock, err := lockCooldown(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := readCooldown(path)
	if err != nil {
		return err
	}
	if current.Failures != previous.Failures || !current.Until.Equal(previous.Until) {
		return nil
	}
	return os.Remove(path)
}
