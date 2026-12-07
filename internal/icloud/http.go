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

// ThrottleError carries the response status and any deadline Apple supplied.
type ThrottleError struct {
	Status  int
	RetryAt time.Time
}

// Error describes the throttle without including a request URL.
func (e *ThrottleError) Error() string {
	return fmt.Sprintf("%s (HTTP %d). Try again later", ErrThrottled, e.Status)
}

// Unwrap identifies the error as an Apple throttle.
func (e *ThrottleError) Unwrap() error { return ErrThrottled }

// RateLimitError reports Apple throttling for a response, if present.
func RateLimitError(resp *http.Response) error {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != 509 {
		return nil
	}
	e := &ThrottleError{Status: resp.StatusCode}
	value := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		const maxSeconds = uint64((1<<63 - 1) / int64(time.Second))
		e.RetryAt = time.Now().Add(time.Duration(min(seconds, maxSeconds)) * time.Second)
	} else if date, err := http.ParseTime(value); err == nil {
		e.RetryAt = date
	}
	return e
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
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("Apple request failed")
	}
	defer resp.Body.Close()
	if limited := RateLimitError(resp); limited != nil {
		return resp.StatusCode, limited
	}
	if resp.StatusCode != 200 && resp.StatusCode != 330 {
		return resp.StatusCode, fmt.Errorf("Apple returned HTTP %d", resp.StatusCode)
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
