package icloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type number int64

// UnmarshalJSON accepts the strings and numbers used for Shared Streams metrics.
func (n *number) UnmarshalJSON(data []byte) error {
	if string(data) == "null" || string(data) == `""` {
		return nil
	}
	value, err := strconv.ParseInt(strings.Trim(string(data), `"`), 10, 64)
	*n = number(value)
	return err
}

type rendition struct {
	Checksum string `json:"checksum"`
	Size     number `json:"fileSize"`
	Width    number `json:"width"`
	Height   number `json:"height"`
	Type     string `json:"type"`
	FileType string `json:"fileType"`
}

type classicEntry struct {
	ID          string               `json:"photoGuid"`
	Type        string               `json:"mediaAssetType"`
	Subtype     string               `json:"mediaAssetSubtype"`
	Date        string               `json:"dateCreated"`
	Filename    string               `json:"filename"`
	Live        bool                 `json:"isLivePhoto"`
	Derivatives map[string]rendition `json:"derivatives"`
}

var classicHost = regexp.MustCompile(`^p[0-9]+-sharedstreams\.icloud\.com$`)
var errMissingClassicLink = errors.New("Shared Streams did not resolve a selected rendition")

const classicBatchSize = 100
const classicFallbackSize = 25

// classicPost follows the partition move used by the Shared Streams website.
func (c Client) classicPost(ctx context.Context, host *string, token, endpoint string, data any, result any) error {
	for range 4 {
		var raw json.RawMessage
		status, err := c.post(ctx, "https://"+*host+"/"+token+"/sharedstreams/"+endpoint, data, &raw)
		if err != nil {
			return err
		}
		if status == 200 {
			if json.Unmarshal(raw, result) != nil {
				return errors.New("malformed Shared Streams response")
			}
			return nil
		}
		var move struct {
			Host string `json:"X-Apple-MMe-Host"`
		}
		if json.Unmarshal(raw, &move) != nil || !classicHost.MatchString(move.Host) || move.Host == *host {
			return errors.New("invalid Shared Streams partition move")
		}
		*host = move.Host
	}
	return errors.New("too many Shared Streams partition moves")
}

// sharedStreams reads the inventory and resolves every selected checksum.
func (c Client) sharedStreams(ctx context.Context, token string) (Snapshot, error) {
	host := "p23-sharedstreams.icloud.com"
	var stream struct {
		Photos []classicEntry `json:"photos"`
		Error  string         `json:"error"`
		Count  *int           `json:"photoCount"`
		More   bool           `json:"moreComing"`
	}
	if err := c.classicPost(ctx, &host, token, "webstream", map[string]any{"streamCtag": nil}, &stream); err != nil {
		return nil, err
	}
	if stream.Photos == nil || stream.Error != "" || stream.More || (stream.Count != nil && *stream.Count != len(stream.Photos)) {
		return nil, errors.New("incomplete Shared Streams inventory")
	}
	result := make(Snapshot, 0, len(stream.Photos))
	seen := make(map[string]bool)
	for _, entry := range stream.Photos {
		if entry.ID == "" || seen[entry.ID] {
			return nil, errors.New("invalid Shared Streams item ID")
		}
		seen[entry.ID] = true
		video := isVideo(entry.Type)
		live := !video && (entry.Live || strings.Contains(strings.ToLower(entry.Type+" "+entry.Subtype), "live"))
		media := bestClassic(entry, video, false)
		if media.Checksum == "" {
			return nil, errors.New("Shared Streams item has no suitable rendition")
		}
		date, _ := time.Parse(time.RFC3339Nano, entry.Date)
		item := Item{ID: entry.ID, Video: video, Live: live, Created: date.UTC(), Media: classicResource(entry, media, video)}
		if motion := bestClassic(entry, false, true); !video && motion.Checksum != "" {
			resource := classicResource(entry, motion, true)
			item.Live = true
			item.Motion = &resource
		}
		result = append(result, item)
	}
	if len(result) > 0 {
		c.progress("Resolving iCloud media links", 0, len(result))
	}
	var nextBatch time.Time
	batchSize := classicBatchSize
	for start := 0; start < len(result); {
		if err := waitForApple(ctx, time.Until(nextBatch)); err != nil {
			return nil, err
		}
		batch := result[start:min(start+batchSize, len(result))]
		err := c.resolveClassicLinks(ctx, &host, token, batch)
		nextBatch = time.Now().Add(500 * time.Millisecond)
		if err != nil {
			if len(batch) > classicFallbackSize && (errors.Is(err, errMissingClassicLink) ||
				errors.Is(err, statusError(http.StatusBadRequest)) || errors.Is(err, statusError(http.StatusRequestEntityTooLarge)) ||
				errors.Is(err, statusError(http.StatusUnprocessableEntity))) {
				batchSize = classicFallbackSize
				continue
			}
			return nil, fmt.Errorf("resolve media links after %d of %d items: %w", start, len(result), err)
		}
		start += len(batch)
		c.progress("Resolving iCloud media links", start, len(result))
	}
	return result, nil
}

// resolveClassicLinks validates every requested rendition before the batch can count as complete.
func (c Client) resolveClassicLinks(ctx context.Context, host *string, token string, batch Snapshot) error {
	ids := make([]string, 0, len(batch))
	for _, item := range batch {
		ids = append(ids, item.ID)
	}
	var response struct {
		Items map[string]struct {
			Host string `json:"url_location"`
			Path string `json:"url_path"`
		} `json:"items"`
	}
	if err := c.classicPost(ctx, host, token, "webasseturls", map[string]any{"photoGuids": ids}, &response); err != nil {
		return err
	}
	for i := range batch {
		for _, resource := range []*Resource{&batch[i].Media, batch[i].Motion} {
			if resource == nil {
				continue
			}
			location := response.Items[resource.Fingerprint]
			resourceURL := "https://" + location.Host + location.Path
			if !strings.HasPrefix(location.Path, "/") || !AppleURL(resourceURL) {
				return errMissingClassicLink
			}
			resource.URL = resourceURL
		}
	}
	return nil
}

// bestClassic picks a rendition by its role, original designation, and quality.
func bestClassic(entry classicEntry, video, motion bool) rendition {
	var best rendition
	var bestRank int
	var bestKey string
	for key, candidate := range entry.Derivatives {
		label := strings.ToLower(key + " " + candidate.Type + " " + candidate.FileType)
		if strings.Contains(label, "poster") || candidate.Checksum == "" {
			continue
		}
		companion := strings.Contains(label, "motion") || strings.Contains(label, "livevideo") || strings.Contains(label, "vidcompl") || (!video && isVideo(candidate.Type+" "+candidate.FileType))
		if companion != motion {
			continue
		}
		rank := 1
		if strings.Contains(label, "original") {
			rank = 2
		}
		pixels := candidate.Width * candidate.Height
		bestPixels := best.Width * best.Height
		if rank > bestRank || (rank == bestRank && (pixels > bestPixels || (pixels == bestPixels && (candidate.Size > best.Size || (candidate.Size == best.Size && key < bestKey))))) {
			best, bestRank, bestKey = candidate, rank, key
		}
	}
	return best
}

// classicResource preserves the checksum and a filename with the correct media extension.
func classicResource(entry classicEntry, r rendition, video bool) Resource {
	ext := extension(r.FileType+" "+r.Type, video)
	base := strings.TrimSuffix(path.Base(entry.Filename), path.Ext(entry.Filename))
	if base == "." || base == "" {
		base = entry.ID
	}
	return Resource{Fingerprint: r.Checksum, Filename: fmt.Sprintf("%s%s", base, ext), Size: int64(r.Size)}
}

// isVideo recognizes Apple media categories and video content types.
func isVideo(mediaType string) bool {
	t := strings.ToLower(mediaType)
	return strings.Contains(t, "video") || strings.Contains(t, "movie") || strings.Contains(t, "mpeg-4") || strings.Contains(t, "quicktime") || strings.Contains(t, "mp4")
}

// extension maps Apple type names to file extensions understood by Immich.
func extension(mediaType string, video bool) string {
	t := strings.ToLower(mediaType)
	switch {
	case strings.Contains(t, "mpeg-4") || strings.Contains(t, "mp4"):
		return ".mp4"
	case strings.Contains(t, "m4v"):
		return ".m4v"
	case video:
		return ".mov"
	case strings.Contains(t, "heic") || strings.Contains(t, "heif"):
		return ".heic"
	case strings.Contains(t, "png"):
		return ".png"
	case strings.Contains(t, "gif"):
		return ".gif"
	case strings.Contains(t, "dng"):
		return ".dng"
	case strings.Contains(t, "tiff"):
		return ".tiff"
	case strings.Contains(t, "webp"):
		return ".webp"
	default:
		return ".jpg"
	}
}
