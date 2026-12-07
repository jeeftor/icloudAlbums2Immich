package icloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

const cloudDatabase = "/database/1/com.apple.photos.cloud/production"

type cloudRecord struct {
	Name    string                                     `json:"recordName"`
	Type    string                                     `json:"recordType"`
	Deleted bool                                       `json:"deleted"`
	Error   string                                     `json:"serverErrorCode"`
	Fields  map[string]struct{ Value json.RawMessage } `json:"fields"`
}

type cloudPage struct {
	Records      []cloudRecord
	Continuation string `json:"continuationMarker"`
	Error        string `json:"serverErrorCode"`
	More         bool   `json:"moreComing"`
}

type cloudAccess struct {
	Endpoint string
	Zone     json.RawMessage
}

var errQueryUnavailable = errors.New("CloudKit album index unavailable")

// cloudKit resolves the public zone and converts a terminal read to an inventory.
func (c Client) cloudKit(ctx context.Context, token string) (Snapshot, error) {
	var response struct {
		Results []struct {
			Error  string                                    `json:"serverErrorCode"`
			Zone   json.RawMessage                           `json:"zoneID"`
			Access struct{ Token, DatabasePartition string } `json:"anonymousPublicAccess"`
		}
	}
	query := url.Values{"sharing_url_key": {token}, "remapEnums": {"true"}}
	resolve := "https://ckdatabasews.icloud.com" + cloudDatabase + "/public/records/resolve?" + query.Encode()
	status, err := c.post(ctx, resolve, map[string]any{"shortGUIDs": []map[string]string{{"value": token}}}, &response)
	if err != nil {
		return nil, err
	}
	if status != 200 || len(response.Results) != 1 {
		return nil, errors.New("CloudKit did not resolve the public album")
	}
	r := response.Results[0]
	partition, parseErr := url.Parse(r.Access.DatabasePartition)
	var zone struct{ ZoneName string }
	if r.Error != "" || r.Access.Token == "" || parseErr != nil || !AppleURL(r.Access.DatabasePartition) ||
		!strings.HasSuffix(partition.Hostname(), ".icloud.com") || json.Unmarshal(r.Zone, &zone) != nil || zone.ZoneName == "" {
		return nil, errors.New("CloudKit album is unavailable or malformed")
	}
	query.Set("publicAccessAuthToken", r.Access.Token)
	access := cloudAccess{Endpoint: "https://" + partition.Host + cloudDatabase + "/shared/", Zone: r.Zone}
	c.progress("Reading CloudKit inventory", 0, 0)
	records, err := c.cloudQuery(ctx, access, query)
	if errors.Is(err, errQueryUnavailable) {
		c.progress("Reading CloudKit change feed", 0, 0)
		records, err = c.cloudChanges(ctx, access, query)
	}
	if err != nil {
		return nil, err
	}
	c.progress("Matching CloudKit media", 0, 0)
	return cloudInventory(records)
}

// cloudQuery follows every continuation marker from the album index.
func (c Client) cloudQuery(ctx context.Context, access cloudAccess, query url.Values) ([]cloudRecord, error) {
	query = cloneQuery(query)
	query.Set("getCurrentSyncToken", "true")
	const pageSize = 100
	body := map[string]any{
		"zoneID": access.Zone, "resultsLimit": pageSize,
		"query": map[string]any{
			"recordType": "CPLAssetAndMasterByAssetDateWithoutHiddenOrDeleted",
			"filterBy":   []map[string]any{{"fieldName": "direction", "comparator": "EQUALS", "fieldValue": map[string]string{"value": "DESCENDING", "type": "STRING"}}},
		},
	}
	var records []cloudRecord
	seen := make(map[string]bool)
	for pageNumber := 0; pageNumber < 500; pageNumber++ {
		var page cloudPage
		status, err := c.post(ctx, access.Endpoint+"records/query?"+query.Encode(), body, &page)
		if pageNumber == 0 && (status == 400 || status == 404 || status == 422 || (status == 200 && err == nil && page.Error != "")) {
			return nil, errQueryUnavailable
		}
		if err != nil {
			return nil, err
		}
		if status != 200 || page.Error != "" || page.Records == nil {
			return nil, errors.New("incomplete CloudKit query page")
		}
		records = append(records, page.Records...)
		if page.Continuation == "" {
			if page.More || (pageNumber == 0 && len(page.Records) >= pageSize) {
				return nil, errQueryUnavailable
			}
			return records, nil
		}
		if seen[page.Continuation] {
			return nil, errors.New("repeated CloudKit continuation marker")
		}
		seen[page.Continuation] = true
		body["continuationMarker"] = page.Continuation
	}
	return nil, errors.New("CloudKit query did not reach the end")
}

// cloudChanges reads a full zone feed when Apple's album index is unavailable.
func (c Client) cloudChanges(ctx context.Context, access cloudAccess, query url.Values) ([]cloudRecord, error) {
	zone := map[string]any{"zoneID": access.Zone, "desiredRecordTypes": []string{"CPLAsset", "CPLMaster"}, "resultsLimit": 200}
	var records []cloudRecord
	seen := make(map[string]bool)
	for range 500 {
		var response struct {
			Zones []struct {
				Records   []cloudRecord
				SyncToken string
				More      *bool  `json:"moreComing"`
				Error     string `json:"serverErrorCode"`
			}
			Error string `json:"serverErrorCode"`
		}
		status, err := c.post(ctx, access.Endpoint+"changes/zone?"+query.Encode(), map[string]any{"zones": []any{zone}}, &response)
		if err != nil {
			return nil, err
		}
		if status != 200 || response.Error != "" || len(response.Zones) != 1 {
			return nil, errors.New("incomplete CloudKit zone response")
		}
		page := response.Zones[0]
		if page.Error != "" || page.More == nil || page.Records == nil {
			return nil, errors.New("incomplete CloudKit zone page")
		}
		records = append(records, page.Records...)
		if !*page.More {
			return records, nil
		}
		if page.SyncToken == "" || seen[page.SyncToken] {
			return nil, errors.New("invalid CloudKit zone continuation")
		}
		seen[page.SyncToken] = true
		zone["syncToken"] = page.SyncToken
	}
	return nil, errors.New("CloudKit zone feed did not reach the end")
}

// cloneQuery copies the query before adding endpoint-specific parameters.
func cloneQuery(v url.Values) url.Values {
	copy := make(url.Values, len(v))
	for key, value := range v {
		copy[key] = value
	}
	return copy
}

// cloudField reads a typed field from the CloudKit record envelope.
func cloudField[T any](r cloudRecord, key string) (value T) {
	_ = json.Unmarshal(r.Fields[key].Value, &value)
	return value
}

// removed reports CloudKit tombstones and hidden records.
func (r cloudRecord) removed() bool {
	if r.Deleted {
		return true
	}
	for _, key := range []string{"isDeleted", "isExpunged", "isHidden"} {
		if cloudField[bool](r, key) || cloudField[int](r, key) != 0 {
			return true
		}
	}
	return false
}

// cloudInventory resolves the final form of each asset and its master.
func cloudInventory(records []cloudRecord) (Snapshot, error) {
	current := make(map[string]cloudRecord)
	foundAsset := false
	for _, record := range records {
		if record.Error != "" || record.Name == "" {
			return nil, errors.New("invalid CloudKit record")
		}
		foundAsset = foundAsset || record.Type == "CPLAsset"
		if record.removed() {
			delete(current, record.Name)
			continue
		}
		current[record.Name] = record
	}
	items := make(Snapshot, 0)
	masters := 0
	for _, record := range current {
		switch record.Type {
		case "CPLMaster":
			masters++
		case "CPLAsset":
			ref := cloudField[struct{ RecordName string }](record, "masterRef")
			master := current[ref.RecordName]
			if master.Type != "CPLMaster" {
				return nil, errors.New("CloudKit asset is missing its master record")
			}
			item, err := cloudItem(record, master)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		case "":
			return nil, errors.New("CloudKit record is missing its type")
		}
	}
	if len(items) == 0 && masters > 0 {
		// A zone can retain masters after tombstoning its last asset.
		if !foundAsset {
			return nil, errors.New("CloudKit returned masters without an asset inventory")
		}
	}
	if len(items) == 0 && len(current) > 0 && masters == 0 {
		return nil, errors.New("CloudKit returned records without a recognizable asset inventory")
	}
	return items, nil
}

// cloudItem chooses compatible still and motion renditions from one asset.
func cloudItem(asset, master cloudRecord) (Item, error) {
	itemType := cloudField[string](master, "itemType")
	video := isVideo(itemType) || isVideo(cloudField[string](master, "resOriginalFileType"))
	base := cloudField[string](master, "filenameEnc")
	if decoded, err := base64.StdEncoding.DecodeString(base); err == nil && len(decoded) > 0 {
		base = string(decoded)
	}
	base = strings.TrimSuffix(path.Base(base), path.Ext(base))
	if base == "" || base == "." {
		base = asset.Name
	}
	fields := []string{"resOriginalRes", "resJPEGFullRes", "resJPEGLargeRes", "resJPEGMedRes", "resJPEGSmallRes"}
	if video {
		fields = []string{"resOriginalRes", "resVidFullRes", "resVidLargeRes", "resVidMedRes", "resVidSmallRes"}
	}
	media := cloudResource([]cloudRecord{master, asset}, fields, base, itemType, video)
	if media == nil {
		return Item{}, fmt.Errorf("CloudKit %s resource unavailable", "primary")
	}
	millis := cloudField[int64](asset, "assetDate")
	if millis == 0 {
		millis = cloudField[int64](master, "originalCreationDate")
	}
	item := Item{ID: asset.Name, Video: video, Media: *media}
	if millis != 0 {
		item.Created = time.UnixMilli(millis).UTC()
	}
	if !video {
		motionFields := []string{"resOriginalVidComplRes", "resVidComplRes", "resVidFullRes"}
		item.Motion = cloudResource([]cloudRecord{master, asset}, motionFields, base, "com.apple.quicktime-movie", true)
		item.Live = item.Motion != nil || strings.Contains(strings.ToLower(itemType), "live")
		for _, record := range []cloudRecord{asset, master} {
			item.Live = item.Live || cloudField[bool](record, "isLivePhoto") ||
				cloudField[int](record, "isLivePhoto") != 0 || cloudField[int](record, "mediaSubtypes")&8 != 0 ||
				cloudField[int](record, "livePhoto") != 0 || strings.Contains(strings.ToLower(cloudField[string](record, "mediaSubtype")), "live")
		}
	}
	return item, nil
}

// cloudResource returns the first viable original or derivative with a stable identity.
func cloudResource(records []cloudRecord, fields []string, base, fallbackType string, video bool) *Resource {
	for _, field := range fields {
		for _, record := range records {
			data := cloudField[struct {
				DownloadURL  string
				FileChecksum string
				Fingerprint  string
				FileSize     number
			}](record, field)
			if data.DownloadURL == "" {
				continue
			}
			prefix := strings.TrimSuffix(field, "Res")
			fileType := cloudField[string](record, prefix+"FileType")
			if fileType == "" {
				fileType = fallbackType
			}
			if strings.HasPrefix(field, "resJPEG") {
				fileType = "public.jpeg"
			}
			rawURL := strings.ReplaceAll(data.DownloadURL, "${f}", url.PathEscape(fileType))
			if !AppleURL(rawURL) {
				continue
			}
			fingerprint := data.FileChecksum
			if fingerprint == "" {
				fingerprint = data.Fingerprint
			}
			if fingerprint == "" {
				fingerprint = cloudField[string](record, prefix+"Fingerprint")
			}
			if fingerprint == "" {
				continue
			}
			return &Resource{URL: rawURL, Fingerprint: fingerprint, Filename: base + extension(fileType, video), Size: int64(data.FileSize)}
		}
	}
	return nil
}
