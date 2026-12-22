package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const uploadPlanVersion = 2
const uploadPlanMaxImageBytes = 16 << 20

// UploadPlan is a preview, not an authorization or an executable upload ticket.
type UploadPlan struct {
	Version          int               `json:"version"`
	Executable       bool              `json:"executable"`
	Database         string            `json:"database"`
	DatabaseIdentity string            `json:"database_identity"`
	Model            string            `json:"model"`
	Endpoint         string            `json:"endpoint"`
	CreatedAt        time.Time         `json:"created_at"`
	ExpiresAt        time.Time         `json:"expires_at"`
	Assets           []UploadPlanAsset `json:"assets"`
}

type UploadPlanAsset struct {
	RequestedID      string `json:"requested_id"`
	AssetID          string `json:"asset_id"`
	LocalIdentifier  string `json:"local_identifier"`
	SourceLibraryID  string `json:"source_library_id"`
	InputFingerprint string `json:"input_fingerprint"`
	Disposition      string `json:"disposition"`
	Reason           string `json:"reason,omitempty"`
	ResourceID       string `json:"resource_id,omitempty"`
	ResourceKind     string `json:"resource_kind,omitempty"`
	ResourcePath     string `json:"resource_path,omitempty"`
	ImageBytes       int64  `json:"image_bytes,omitempty"`
	ImageSHA256      string `json:"image_sha256,omitempty"`
	UploadBytes      int64  `json:"upload_bytes,omitempty"`
	UploadSHA256     string `json:"upload_sha256,omitempty"`
	MediaType        string `json:"media_type,omitempty"`
}

type UploadPlanOptions struct {
	IDsFile, Model, Endpoint, Output string
	Now                              func() time.Time
}

type UploadPlanResult struct {
	Manifest       string    `json:"manifest"`
	ManifestSHA256 string    `json:"manifest_sha256"`
	Host           string    `json:"host"`
	Upload         int       `json:"upload"`
	Skipped        int       `json:"skipped"`
	Unavailable    int       `json:"unavailable"`
	ExpiresAt      time.Time `json:"expires_at"`
}

func PlanModelUpload(ctx context.Context, paths Paths, opts UploadPlanOptions) (result UploadPlanResult, returnErr error) {
	restore, err := localResourceGuard()
	if err != nil {
		return UploadPlanResult{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, restore()) }()

	if strings.TrimSpace(opts.IDsFile) == "" || strings.TrimSpace(opts.Output) == "" {
		return UploadPlanResult{}, errors.New("--ids-file and --output are required")
	}
	model := strings.TrimSpace(opts.Model)
	if !validUploadModel(model) {
		return UploadPlanResult{}, errors.New("an explicit model ID is required (up to 256 bytes)")
	}
	endpoint, err := plannedUploadEndpoint(opts.Endpoint)
	if err != nil {
		return UploadPlanResult{}, err
	}
	ids, err := readUploadSelection(opts.IDsFile)
	if err != nil {
		return UploadPlanResult{}, err
	}
	if len(ids) == 0 || len(ids) > 1000 {
		return UploadPlanResult{}, errors.New("select between 1 and 1000 explicit asset IDs")
	}
	filename, err := archiveFilename(paths.Database)
	if err != nil {
		return UploadPlanResult{}, err
	}
	if err := verifyLocalPath(filename); err != nil {
		return UploadPlanResult{}, err
	}
	identity, err := uploadArchiveIdentity(filename)
	if err != nil {
		return UploadPlanResult{}, err
	}
	db, err := openArchiveReadOnly(ctx, filename)
	if err != nil {
		return UploadPlanResult{}, err
	}
	defer db.Close()
	tx, err := db.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return UploadPlanResult{}, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	plan := UploadPlan{Version: uploadPlanVersion, Database: filename, DatabaseIdentity: identity, Model: model, Endpoint: endpoint, CreatedAt: now, ExpiresAt: now.Add(time.Hour), Assets: make([]UploadPlanAsset, 0, len(ids))}
	seen := map[string]bool{}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return UploadPlanResult{}, err
		}
		asset, _, err := planUploadAsset(ctx, tx, id)
		if err != nil {
			return UploadPlanResult{}, err
		}
		if seen[asset.AssetID] {
			return UploadPlanResult{}, errors.New("selection contains duplicate aliases for one asset")
		}
		seen[asset.AssetID] = true
		plan.Assets = append(plan.Assets, asset)
	}
	if !plan.sameArchive() {
		return UploadPlanResult{}, errors.New("archive changed during planning")
	}
	output, err := filepath.Abs(opts.Output)
	if err != nil {
		return UploadPlanResult{}, err
	}
	file, publish, cleanup, err := createPrivateManifest(output)
	if err != nil {
		return UploadPlanResult{}, err
	}
	defer cleanup()
	digest := sha256.New()
	encoder := json.NewEncoder(io.MultiWriter(file, digest))
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(plan); err != nil {
		return UploadPlanResult{}, err
	}
	if err := file.Sync(); err != nil {
		return UploadPlanResult{}, err
	}
	if err := file.Close(); err != nil {
		return UploadPlanResult{}, err
	}
	if err := publish(); err != nil {
		return UploadPlanResult{}, err
	}
	destination, _ := url.Parse(endpoint)
	result = UploadPlanResult{Manifest: output, ManifestSHA256: hex.EncodeToString(digest.Sum(nil)), Host: destination.Host, ExpiresAt: plan.ExpiresAt}
	for _, asset := range plan.Assets {
		switch asset.Disposition {
		case "upload":
			result.Upload++
		case "skipped":
			result.Skipped++
		case "unavailable":
			result.Unavailable++
		}
	}
	return result, nil
}

func (plan UploadPlan) sameArchive() bool {
	identity, err := uploadArchiveIdentity(plan.Database)
	return err == nil && identity == plan.DatabaseIdentity
}

func validUploadModel(model string) bool {
	return model != "" && model == strings.TrimSpace(model) && len(model) <= 256 && !strings.ContainsAny(model, "\r\n\x00")
}

func plannedUploadEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("invalid remote endpoint")
	}
	if parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(raw, "#") || parsed.Opaque != "" || strings.Contains(parsed.Host, "%") {
		return "", errors.New("remote endpoint must be HTTPS without credentials, query or fragment")
	}
	for _, r := range parsed.Host {
		if r < '!' || r > '~' {
			return "", errors.New("use an ASCII or punycode endpoint host")
		}
	}
	escapedPath := strings.TrimRight(parsed.EscapedPath(), "/")
	if !strings.HasSuffix(escapedPath, "/chat/completions") {
		if escapedPath == "" {
			escapedPath += "/v1"
		}
		escapedPath += "/chat/completions"
	}
	parsed.Path, err = url.PathUnescape(escapedPath)
	if err != nil {
		return "", errors.New("invalid endpoint path")
	}
	parsed.RawPath = escapedPath
	return parsed.String(), nil
}

func planUploadAsset(ctx context.Context, db *sql.Tx, id string) (UploadPlanAsset, []byte, error) {
	var asset UploadPlanAsset
	asset.RequestedID = id
	var media string
	var hidden bool
	var deleted sql.NullString
	rows, err := db.QueryContext(ctx, `select a.id,a.local_identifier,a.source_library_id,a.media_type,a.hidden,a.deleted_at,coalesce(q.input_fingerprint,'') from asset a left join classification_queue q on q.asset_id=a.id where a.id=? or a.local_identifier=?`, id, id)
	if err != nil {
		return asset, nil, err
	}
	count := 0
	for rows.Next() {
		count++
		if err = rows.Scan(&asset.AssetID, &asset.LocalIdentifier, &asset.SourceLibraryID, &media, &hidden, &deleted, &asset.InputFingerprint); err != nil {
			rows.Close()
			return asset, nil, err
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return asset, nil, err
	}
	if count != 1 {
		return asset, nil, errors.New("each selected ID must resolve to exactly one asset")
	}
	if deleted.Valid || hidden || media != "image" {
		asset.Disposition = "skipped"
		asset.Reason = "deleted_hidden_or_non_image"
		return asset, nil, nil
	}
	if strings.TrimSpace(asset.InputFingerprint) == "" {
		asset.Disposition = "unavailable"
		asset.Reason = "missing_classification_fingerprint"
		return asset, nil, nil
	}
	resources, err := loadClassifyResources(ctx, db, asset.AssetID)
	if err != nil {
		return asset, nil, err
	}
	for _, resource := range resources {
		if resource.LocalPath == "" {
			continue
		}
		candidate, data, err := inspectUploadResource(asset, resource)
		if err != nil {
			return asset, nil, err
		}
		if candidate.Disposition == "upload" {
			return candidate, data, nil
		}
	}
	asset.Disposition = "unavailable"
	asset.Reason = "no_supported_local_image"
	return asset, nil, nil
}

func inspectUploadResource(asset UploadPlanAsset, resource classifyResource) (planned UploadPlanAsset, imageData []byte, returnErr error) {
	restore, err := localResourceGuard()
	if err != nil {
		return asset, nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, restore()) }()

	path := resource.LocalPath
	if err := verifyLocalPath(path); err != nil {
		asset.Disposition = "unavailable"
		asset.Reason = "not_local_storage"
		return asset, nil, nil
	}
	asset.ResourceID = resource.ID
	asset.ResourceKind = resource.ResourceType
	asset.ResourcePath = path
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > uploadPlanMaxImageBytes {
		asset.Disposition = "unavailable"
		asset.Reason = "not_a_bounded_regular_image"
		return asset, nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		asset.Disposition = "unavailable"
		asset.Reason = "image_unreadable"
		return asset, nil, nil
	}
	defer file.Close()
	if err := verifyLocalFile(file); err != nil {
		asset.Disposition = "unavailable"
		asset.Reason = "not_local_storage"
		return asset, nil, nil
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return asset, nil, errors.New("image identity changed during planning")
	}
	data, err := io.ReadAll(io.LimitReader(file, uploadPlanMaxImageBytes+1))
	if err != nil {
		asset.Disposition = "unavailable"
		asset.Reason = "image_unreadable"
		return asset, nil, nil
	}
	after, err := file.Stat()
	current, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !os.SameFile(info, current) || int64(len(data)) != info.Size() || !after.ModTime().Equal(info.ModTime()) || len(data) > uploadPlanMaxImageBytes {
		return asset, nil, errors.New("image changed during planning")
	}
	asset.MediaType = http.DetectContentType(data)
	var strip func([]byte) []byte
	switch asset.MediaType {
	case "image/jpeg":
		strip = stripUploadJPEG
	case "image/png":
		strip = stripUploadPNG
	default:
		asset.Disposition = "unavailable"
		asset.Reason = "unsupported_image_format"
		return asset, nil, nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width) > 16777216/int64(config.Height) {
		asset.Disposition = "unavailable"
		asset.Reason = "invalid_or_oversized_image"
		return asset, nil, nil
	}
	upload := strip(data)
	if len(upload) == 0 || len(upload) > uploadPlanMaxImageBytes {
		asset.Disposition = "unavailable"
		asset.Reason = "invalid_image"
		return asset, nil, nil
	}
	if _, _, err := image.Decode(bytes.NewReader(upload)); err != nil {
		asset.Disposition = "unavailable"
		asset.Reason = "invalid_image"
		return asset, nil, nil
	}
	asset.ImageSHA256 = uploadDigest(data)
	asset.ImageBytes = int64(len(data))
	asset.UploadSHA256 = uploadDigest(upload)
	asset.UploadBytes = int64(len(upload))
	asset.Disposition = "upload"
	return asset, upload, nil
}

func uploadDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readUploadSelection(path string) ([]string, error) {
	const limit = 1 << 20
	if err := verifyLocalPath(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("selection must be a regular file up to 1 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if err := verifyPrivateFile(file); err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("selection changed identity")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("selection exceeds 1 MiB")
	}
	input := strings.TrimSpace(string(data))
	var ids []string
	if isJSONListInput(input) {
		if err := json.Unmarshal(data, &ids); err != nil {
			return nil, errors.New("selection must be a JSON string array or one ID per line")
		}
	} else {
		for _, line := range strings.Split(input, "\n") {
			if strings.TrimSpace(line) != "" {
				ids = append(ids, line)
			}
		}
	}
	for i, id := range ids {
		ids[i] = strings.TrimSpace(id)
		if ids[i] == "" {
			return nil, errors.New("selection contains an empty ID")
		}
	}
	return ids, nil
}
