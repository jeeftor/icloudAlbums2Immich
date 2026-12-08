package syncapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type remoteAlbum struct {
	ID          string
	AlbumName   string
	Description string
}

type asset struct {
	ID               string
	Type             string
	LivePhotoVideoID string
	IsTrashed        bool
	Visibility       string
}

type immich struct {
	http      *http.Client
	base, key string
}

type statusError int

// Error describes a failed Immich response without exposing request data.
func (e statusError) Error() string { return fmt.Sprintf("Immich returned HTTP %d", int(e)) }

// request handles typed responses and keeps credentials scoped to the configured endpoint.
func (c immich) request(ctx context.Context, method, endpoint, contentType string, body io.Reader, length int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+endpoint, body)
	if err != nil {
		return errors.New("invalid Immich request")
	}
	req.Header.Set("x-api-key", c.key)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if length > 0 {
		req.ContentLength = length
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Immich request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return statusError(resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out); err != nil {
		return errors.New("Immich returned malformed JSON")
	}
	return nil
}

// json sends a typed JSON request to Immich.
func (c immich) json(ctx context.Context, method, endpoint string, in, out any) error {
	if in == nil {
		return c.request(ctx, method, endpoint, "", nil, 0, out)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.request(ctx, method, endpoint, "application/json", bytes.NewReader(body), int64(len(body)), out)
}

// findAlbum resolves exactly one album with the stable marker, preferring its saved ID.
func (c immich) findAlbum(ctx context.Context, saved, marker string) (remoteAlbum, error) {
	hasMarker := func(a remoteAlbum) bool {
		for _, line := range strings.Split(a.Description, "\n") {
			if strings.TrimSpace(line) == marker {
				return true
			}
		}
		return false
	}
	if saved != "" {
		var album remoteAlbum
		err := c.json(ctx, http.MethodGet, "/albums/"+url.PathEscape(saved), nil, &album)
		switch {
		case err == nil && album.ID == saved && hasMarker(album):
			return album, nil
		case err != nil && !errors.Is(err, statusError(404)):
			return remoteAlbum{}, err
		}
	}
	var albums []remoteAlbum
	if err := c.json(ctx, http.MethodGet, "/albums", nil, &albums); err != nil {
		return remoteAlbum{}, err
	}
	if albums == nil {
		return remoteAlbum{}, errors.New("Immich returned an incomplete album list")
	}
	var found remoteAlbum
	for _, a := range albums {
		if !hasMarker(a) {
			continue
		}
		if found.ID != "" || a.ID == "" {
			return remoteAlbum{}, errors.New("Immich album marker is ambiguous")
		}
		found = a
	}
	return found, nil
}

// writeAlbum creates the managed album or patches only its changed fields.
func (c immich) writeAlbum(ctx context.Context, album remoteAlbum, name, description string) (remoteAlbum, error) {
	method, endpoint := http.MethodPost, "/albums"
	id := album.ID
	if id != "" {
		method, endpoint = http.MethodPatch, endpoint+"/"+url.PathEscape(id)
	}
	fields := make(map[string]string)
	if id == "" || album.AlbumName != name {
		fields["albumName"] = name
	}
	if id == "" || album.Description != description {
		fields["description"] = description
	}
	var result remoteAlbum
	err := c.json(ctx, method, endpoint, fields, &result)
	if err == nil && (result.ID == "" || (id != "" && id != result.ID)) {
		err = errors.New("Immich returned an invalid album ID")
	}
	return result, err
}

// updateAlbumBacklink edits only the dashboard URL line managed for this album.
func updateAlbumBacklink(description, id, origin string) (string, string) {
	const label = "Sync dashboard: "
	suffix := albumDashboardPath(id)
	backlink := ""
	if origin != "" {
		backlink = origin + suffix
	}
	lines := strings.Split(description, "\n")
	for i, line := range lines {
		text := strings.TrimSuffix(line, "\r")
		urlText, hasLabel := strings.CutPrefix(text, label)
		oldOrigin, hasFragment := strings.CutSuffix(urlText, suffix)
		if !hasLabel || !hasFragment || !validHTTPURL(oldOrigin, true) {
			continue
		}
		if backlink == "" {
			lines = append(lines[:i], lines[i+1:]...)
		} else if urlText != backlink {
			lines[i] = label + backlink + line[len(text):]
		}
		return strings.Join(lines, "\n"), backlink
	}
	if backlink == "" {
		return description, backlink
	}
	if description != "" && !strings.HasSuffix(description, "\n") {
		description += "\n"
	}
	return description + label + backlink, backlink
}

// members reads all pages of an Immich v3 album's membership.
func (c immich) members(ctx context.Context, id string) (map[string]bool, error) {
	result := make(map[string]bool)
	if id == "" {
		return result, nil
	}
	seen := make(map[string]bool)
	body := map[string]any{
		"size":   250,
		"filter": map[string]any{"albumIds": map[string][]string{"any": {id}}},
	}
	for range 500 {
		var response struct {
			Assets struct {
				Items    []asset
				Cursor   string `json:"nextCursor"`
				NextPage string
			}
		}
		if err := c.json(ctx, http.MethodPost, "/search/metadata", body, &response); err != nil {
			return nil, err
		}
		if response.Assets.Items == nil {
			return nil, errors.New("Immich returned an incomplete membership page")
		}
		for _, a := range response.Assets.Items {
			if a.ID == "" || result[a.ID] {
				return nil, errors.New("Immich returned an invalid membership page")
			}
			result[a.ID] = true
		}
		cursor := response.Assets.Cursor
		if cursor == "" {
			if response.Assets.NextPage != "" {
				return nil, errors.New("Immich returned page pagination without a cursor")
			}
			return result, nil
		}
		if seen[cursor] {
			return nil, errors.New("Immich repeated a membership cursor")
		}
		seen[cursor] = true
		body["cursor"] = cursor
	}
	return nil, errors.New("Immich membership search did not reach the end")
}

// membership checks the per-asset result of one idempotent membership update.
func (c immich) membership(ctx context.Context, id, assetID string, add bool) (bool, error) {
	method := http.MethodDelete
	if add {
		method = http.MethodPut
	}
	var response []struct {
		ID      string
		Success bool
		Error   string
	}
	err := c.json(ctx, method, "/albums/"+url.PathEscape(id)+"/assets", map[string][]string{"ids": {assetID}}, &response)
	if err != nil {
		return false, err
	}
	if len(response) != 1 || response[0].ID != assetID {
		return false, errors.New("Immich did not confirm the membership result")
	}
	r := response[0]
	if r.Success {
		return true, nil
	}
	if (add && r.Error == "duplicate") || (!add && r.Error == "not_found") {
		return false, nil
	}
	return false, fmt.Errorf("Immich rejected membership update (%s)", r.Error)
}

// asset retrieves an asset and its Live Photo linkage.
func (c immich) asset(ctx context.Context, id string) (asset, error) {
	var a asset
	err := c.json(ctx, http.MethodGet, "/assets/"+url.PathEscape(id), nil, &a)
	if err == nil && a.ID != id {
		err = errors.New("Immich returned an unexpected asset ID")
	}
	return a, err
}

// duplicate looks up a checksum before upload, so a pre-existing still keeps its motion link.
func (c immich) duplicate(ctx context.Context, checksum string) (string, error) {
	var body struct {
		Results []struct {
			ID, Action, Reason, AssetID string
			IsTrashed                   bool
		}
	}
	err := c.json(ctx, http.MethodPost, "/assets/bulk-upload-check", map[string]any{
		"assets": []map[string]string{{"id": checksum, "checksum": checksum}},
	}, &body)
	if err != nil {
		return "", err
	}
	if len(body.Results) != 1 || body.Results[0].ID != checksum {
		return "", errors.New("Immich did not confirm checksum lookup")
	}
	result := body.Results[0]
	switch {
	case result.Action == "accept":
		return "", nil
	case result.Action == "reject" && result.Reason == "duplicate" && result.AssetID != "":
		if result.IsTrashed {
			return "", errors.New("incompatible duplicate in Immich trash")
		}
		return result.AssetID, nil
	default:
		return "", errors.New("Immich rejected checksum lookup")
	}
}

// upload streams a multipart upload from disk.
func (c immich) upload(ctx context.Context, file *os.File, size int64, filename string, stamp time.Time, motionID string, hidden bool) (asset, bool, error) {
	var prefix, suffix bytes.Buffer
	writer := multipart.NewWriter(&prefix)
	date := stamp.Format(time.RFC3339Nano)
	if stamp.IsZero() {
		date = time.Unix(0, 0).UTC().Format(time.RFC3339)
	}
	fields := map[string]string{"fileCreatedAt": date, "fileModifiedAt": date}
	if motionID != "" {
		fields["livePhotoVideoId"] = motionID
	}
	if hidden {
		fields["visibility"] = "hidden"
	}
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			return asset{}, false, err
		}
	}
	if _, err := writer.CreateFormFile("assetData", filename); err != nil {
		return asset{}, false, err
	}
	fmt.Fprintf(&suffix, "\r\n--%s--\r\n", writer.Boundary())
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return asset{}, false, err
	}
	body := io.MultiReader(&prefix, file, &suffix)
	var response struct{ ID, Status string }
	err := c.request(ctx, http.MethodPost, "/assets", writer.FormDataContentType(), body, int64(prefix.Len()+suffix.Len())+size, &response)
	if err != nil {
		return asset{}, false, err
	}
	if response.ID == "" || (response.Status != "duplicate" && response.Status != "created") {
		return asset{}, false, errors.New("Immich did not confirm the upload")
	}
	return asset{ID: response.ID}, response.Status == "duplicate", nil
}
