package icloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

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
