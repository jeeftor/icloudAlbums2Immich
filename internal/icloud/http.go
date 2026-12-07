package icloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrThrottled identifies an Apple request limited by the upstream service.
var ErrThrottled = errors.New("Apple is limiting requests")

type statusError int

func (s statusError) Error() string { return fmt.Sprintf("Apple returned HTTP %d", s) }

// RateLimitError reports Apple throttling for an HTTP status, if present.
func RateLimitError(status int) error {
	if status == http.StatusTooManyRequests || status == 509 {
		return fmt.Errorf("%w (HTTP %d). Try again later", ErrThrottled, status)
	}
	return nil
}

const maxMetadataRetryWait = 2 * time.Minute

// metadataRetryWait reads both Retry-After formats and falls back to a short cooldown.
func metadataRetryWait(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); seconds > int64(maxMetadataRetryWait/time.Second) {
		return maxMetadataRetryWait + time.Second
	} else if err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(date))
	}
	return 30 * time.Second
}

// waitForApple pauses requests while allowing cancellation to end the wait.
func waitForApple(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return ctx.Err()
	}
}

// post sends an Apple request and keeps signed URLs out of error messages.
func (c Client) post(ctx context.Context, endpoint string, body any, result any) (int, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	if !AppleURL(endpoint) {
		return 0, errors.New("unexpected Apple endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return 0, errors.New("invalid Apple endpoint")
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "https://www.icloud.com")
	if strings.Contains(endpoint, "/database/1/") {
		req.Header.Set("Origin", "https://photos.icloud.com")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept", "application/json")
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for attempt := 0; ; attempt++ {
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, errors.New("Apple request failed")
		}
		if limited := RateLimitError(resp.StatusCode); limited != nil {
			resp.Body.Close()
			delay := metadataRetryWait(resp.Header.Get("Retry-After"))
			if attempt > 0 || delay > maxMetadataRetryWait {
				return resp.StatusCode, limited
			}
			c.progress("Apple is limiting requests. Waiting to retry", 0, 0)
			if err := waitForApple(ctx, delay); err != nil {
				return 0, err
			}
			req = req.Clone(ctx)
			req.Body = io.NopCloser(bytes.NewReader(data))
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 && resp.StatusCode != 330 {
			return resp.StatusCode, statusError(resp.StatusCode)
		}
		dec := json.NewDecoder(io.LimitReader(resp.Body, 64<<20))
		if err := dec.Decode(result); err != nil {
			return resp.StatusCode, errors.New("Apple returned malformed JSON")
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return resp.StatusCode, errors.New("Apple returned trailing JSON")
		}
		return resp.StatusCode, nil
	}
}
