package archive

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openclaw/photoscrawl/internal/photos"
)

const (
	metadataClassifierSource       = "archive_metadata"
	metadataClassifierModelID      = "photoscrawl.archive-metadata.v1"
	metadataClassifierInputVersion = "asset-resource-album.v1"
)

const (
	defaultPreviewTimeout       = 2 * time.Minute
	classificationLeaseDuration = 15 * time.Minute
)

type ClassifyOptions struct {
	ReservationFile      string
	All                  bool
	Limit                int
	LocalModel           string
	LocalModelAPI        string
	LocalModelCompletion CompletionConfig
	LocalModelURL        string
	AllowICloudDownloads bool
	PreviewMaxDimension  int
	PreviewTimeout       time.Duration
	Now                  func() time.Time
	previewExporter      func(context.Context, string, string, int, bool) error
}

type ClassifyResult struct {
	Database                      string                  `json:"database"`
	Classifier                    string                  `json:"classifier"`
	ModelID                       string                  `json:"model_id"`
	InputVersion                  string                  `json:"input_version"`
	Limit                         int                     `json:"limit"`
	Processed                     int                     `json:"processed"`
	MetadataClassified            int                     `json:"metadata_classified"`
	WaitingForLocalContent        int                     `json:"waiting_for_local_content"`
	VisualObservationsWritten     int                     `json:"visual_observations_written"`
	LocalModel                    string                  `json:"local_model,omitempty"`
	ModelRunID                    string                  `json:"model_run_id,omitempty"`
	ContentClassified             int                     `json:"content_classified"`
	ContentObservationsWritten    int                     `json:"content_observations_written"`
	ContentClassificationFailures int                     `json:"content_classification_failures"`
	LocalModelAPI                 string                  `json:"local_model_api,omitempty"`
	LocalModelRequestedEndpoint   string                  `json:"local_model_requested_endpoint,omitempty"`
	LocalModelResponseEndpoints   []string                `json:"local_model_response_endpoints,omitempty"`
	LocalModelNetworkScope        string                  `json:"local_model_network_scope,omitempty"`
	TransmitsImageBytes           bool                    `json:"transmits_image_bytes,omitempty"`
	LocalModelHTTPRequestAttempts int                     `json:"local_model_http_request_attempts,omitempty"`
	LocalModelDiagnostics         []CompletionDiagnostics `json:"local_model_diagnostics,omitempty"`
	LocalModelHTTPResponses       int                     `json:"local_model_http_responses,omitempty"`
	ICloudDownloadsAllowed        bool                    `json:"icloud_downloads_allowed,omitempty"`
	ICloudPreviewsDownloaded      int                     `json:"icloud_previews_downloaded,omitempty"`
	ICloudPreviewDownloadFailures int                     `json:"icloud_preview_download_failures,omitempty"`
}

type classifyInput struct {
	QueueID          string
	AssetID          string
	InputFingerprint string
	ClaimOwner       string
	LocalIdentifier  string
	SourceLibraryID  string
	NeedsDownload    bool
	MediaType        string
	MediaSubtypes    string
	CreationDate     string
	Width            int64
	Height           int64
	Favorite         bool
	Hidden           bool
	BurstIdentifier  string
	MetadataJSON     string
	Resources        []classifyResource
	Albums           []classifyAlbum
}

type classifyResource struct {
	ID               string
	ResourceType     string
	UTI              string
	OriginalFilename string
	LocalPath        string
	AvailableLocally bool
	NeedsDownload    bool
}

type classifyAlbum struct {
	AlbumTitle string
	AlbumKind  string
	FolderPath string
}

type visualObservation struct {
	ObservationType string
	Label           string
	Confidence      float64
}

func Classify(ctx context.Context, paths Paths, opts ClassifyOptions) (result ClassifyResult, returnErr error) {
	var reservation *RecoveryReservation
	if opts.ReservationFile != "" {
		if strings.TrimSpace(opts.LocalModel) == "" {
			return ClassifyResult{}, errors.New("reserved classification requires --local-model")
		}
		value, err := loadRecoveryReservation(opts.ReservationFile, paths.Database)
		if err != nil {
			return ClassifyResult{}, err
		}
		reservation = &value
	}

	completion, err := opts.LocalModelCompletion.normalized()
	if err != nil {
		return ClassifyResult{}, err
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	if reservation != nil && !now().UTC().Before(reservation.ExpiresAt) {
		return ClassifyResult{}, errors.New("classification reservation expired")
	}
	limit := opts.Limit
	if opts.All {
		limit = 0
	} else if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}

	open := openArchiveStore
	if reservation != nil {
		open = openRecoveryArchive
	}
	db, err := open(ctx, paths.Database)
	if err != nil {
		return ClassifyResult{}, err
	}
	defer db.Close()
	claimOwner, err := newClassificationClaimOwner()
	if err != nil {
		return ClassifyResult{}, err
	}
	if reservation != nil {
		claimOwner = reservation.Owner + ":worker:" + claimOwner
		defer func() {
			if err := returnReservedClaims(db.DB(), *reservation, claimOwner); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("return reserved claims: %w", err))
			}
		}()
	} else {
		defer releaseClassificationClaims(db.DB(), claimOwner)
	}

	result = ClassifyResult{
		Database:               paths.Database,
		Classifier:             metadataClassifierSource,
		ModelID:                metadataClassifierModelID,
		InputVersion:           metadataClassifierInputVersion,
		Limit:                  limit,
		ICloudDownloadsAllowed: opts.AllowICloudDownloads,
	}
	localModel := strings.TrimSpace(opts.LocalModel)
	var classifier *localModelClassifier
	if localModel != "" {
		localClassifier, err := newLocalModelClassifier(ctx, localModel, opts.LocalModelURL, opts.LocalModelAPI)
		if err != nil {
			return ClassifyResult{}, err
		}
		localClassifier.completion = completion
		classifier = &localClassifier
		result.Classifier = metadataClassifierSource + "+" + localModelClassifierSource
		result.ModelID = localModel
		result.LocalModel = localModel
		result.LocalModelAPI = localClassifier.api
		result.LocalModelRequestedEndpoint = localClassifier.endpointURL
		result.LocalModelNetworkScope = "loopback"
		result.TransmitsImageBytes = true
		result.ModelRunID = stableID("model_run", localModelClassifierSource, localModel, localModelPromptVersion, now().UTC().Format(time.RFC3339Nano))
	}

	if reservation == nil {
		if err := db.WithTx(ctx, func(tx *sql.Tx) error { return expireClassificationReservations(ctx, tx, now().UTC()) }); err != nil {
			return ClassifyResult{}, err
		}
	}
	responseEndpoints := map[string]struct{}{}
	claimedInputs := 0
	for limit == 0 || claimedInputs < limit {
		var input *classifyInput
		err = db.WithTx(ctx, func(tx *sql.Tx) error {
			var err error
			if reservation != nil {
				input, err = claimReservedInput(ctx, tx, *reservation, claimOwner, now().UTC())
			} else {
				input, err = claimClassifyInput(ctx, tx, claimOwner, now().UTC(), classifier != nil, classifier != nil && opts.AllowICloudDownloads)
			}
			return err
		})
		if err != nil {
			return ClassifyResult{}, err
		}
		if input == nil {
			break
		}
		claimedInputs++
		var contentResult *localModelResult
		var contentErr error
		contentAttempted := false
		imagePath, hasImage := input.contentImagePath()
		temporaryPreview := ""
		if classifier != nil && !hasImage && opts.AllowICloudDownloads && input.MediaType == "image" {
			previewPath, err := prepareClassificationPreview(ctx, paths, input, opts)
			if err != nil {
				contentErr = err
				result.ICloudPreviewDownloadFailures++
			} else {
				temporaryPreview = previewPath
				result.ICloudPreviewsDownloaded++
				imagePath, hasImage = input.contentImagePath()
			}
		}
		if classifier != nil && hasImage {
			modelResult, err := classifier.classify(ctx, imagePath)
			contentAttempted = modelResult.HTTPRequests > 0
			result.LocalModelHTTPRequestAttempts += modelResult.HTTPRequests
			result.LocalModelHTTPResponses += modelResult.HTTPResponses
			if modelResult.Diagnostics.Usage != nil || modelResult.Diagnostics.FinishReason != "" {
				result.LocalModelDiagnostics = append(result.LocalModelDiagnostics, modelResult.Diagnostics)
			}
			for _, endpoint := range modelResult.ResponseEndpoints {
				responseEndpoints[endpoint] = struct{}{}
			}
			if err != nil {
				contentErr = err
			} else {
				contentResult = &modelResult
			}
		}
		err := db.WithTx(ctx, func(tx *sql.Tx) (txErr error) {
			applied := false
			defer func() {
				if txErr == nil && applied && reservation != nil {
					txErr = preserveReservationResult(ctx, tx, *input, *reservation)
				}
			}()
			current, err := lockCurrentClassificationClaim(ctx, tx, *input, now().UTC())
			if err != nil || !current {
				return err
			}
			if reservation != nil && !contentAttempted {
				// Invocation cleanup returns unattempted failures to the cohort.
				result.WaitingForLocalContent++
				return nil
			}
			applied = true
			// A locality-only crawl can preserve this claim while changing paths.
			// Derive availability from the current archive when committing metadata.
			metadataInput := *input
			metadataInput.Resources, err = loadClassifyResources(ctx, tx, input.AssetID)
			if err != nil {
				return err
			}
			metadataInput.NeedsDownload, err = classificationNeedsDownload(ctx, tx, input.AssetID)
			if err != nil {
				return err
			}
			observations := classifyFromMetadata(metadataInput)
			written, err := writeMetadataClassification(ctx, tx, metadataInput, observations, now().UTC())
			if err != nil {
				return err
			}
			result.Processed++
			result.MetadataClassified++
			result.VisualObservationsWritten += written
			contentUnavailable := classifier != nil && contentErr == nil && !hasImage && input.hasUnavailableLocalModelContent(hasImage)
			if !input.hasLocalContent() && !contentUnavailable {
				result.WaitingForLocalContent++
			}
			if classifier != nil && contentErr != nil {
				// A cancelled run is not a classification failure: leave the
				// queue row untouched so the next run retries the asset. Check
				// the run's own context, because an http.Client timeout also
				// matches context.DeadlineExceeded and is a per-asset failure.
				if ctx.Err() != nil {
					return contentErr
				}
				result.ContentClassificationFailures++
				return updateClassificationQueue(ctx, tx, input.QueueID, "content_failed", truncateReason(contentErr.Error()), now().UTC())
			}
			if classifier == nil || !hasImage {
				if contentUnavailable {
					return updateClassificationQueue(ctx, tx, input.QueueID, "content_unavailable", "local_model_no_image_content", now().UTC())
				}
				return nil
			}
			contentWritten, err := writeLocalModelClassification(ctx, tx, *input, *classifier, *contentResult, now().UTC())
			if err != nil {
				return err
			}
			result.ContentClassified++
			result.ContentObservationsWritten += contentWritten
			return nil
		})
		if temporaryPreview != "" {
			// The invocation owns the whole directory it created.
			removeErr := os.RemoveAll(filepath.Dir(temporaryPreview))
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) && err == nil {
				err = fmt.Errorf("remove classification preview: %w", removeErr)
			}
		}
		if err != nil {
			return ClassifyResult{}, err
		}
	}
	if classifier != nil {
		result.LocalModelResponseEndpoints = sortedMapKeys(responseEndpoints)
		err := db.WithTx(ctx, func(tx *sql.Tx) error {
			return writeModelRun(ctx, tx, result.ModelRunID, *classifier, responseEndpoints, claimedInputs, result.LocalModelHTTPRequestAttempts, result.LocalModelHTTPResponses, result.ContentClassified, result.ContentClassificationFailures, result.LocalModelDiagnostics, now().UTC())
		})
		if err != nil {
			return ClassifyResult{}, err
		}
	}
	return result, nil
}

func claimClassifyInput(ctx context.Context, tx *sql.Tx, owner string, claimedAt time.Time, includeMetadataClassified, retryUnavailableImages bool) (*classifyInput, error) {
	retryUnavailable := 0
	if retryUnavailableImages {
		retryUnavailable = 1
	}
	leaseExpiresAt := claimedAt.Add(classificationLeaseDuration)
	retryFailed := 0
	if includeMetadataClassified {
		retryFailed = 1
	}
	var queueID string
	err := tx.QueryRowContext(ctx, `
update classification_queue
set claim_owner = ?, claim_expires_at = ?
where id = (
  select q.id
  from classification_queue q
  join asset a on a.id = q.asset_id
  where (q.state in (`+classifyQueueStates(includeMetadataClassified)+`)
         or (? <> 0 and q.state = 'content_failed' and julianday(q.updated_at) <= julianday(?))
         or (? <> 0 and q.state = 'content_unavailable' and a.media_type = 'image'))
    and a.deleted_at is null
    and (q.claim_owner = '' or q.claim_expires_at is null
         or julianday(q.claim_expires_at) <= julianday(?))
  order by case q.state when 'pending' then 0 else 1 end, a.creation_date desc, q.id
  limit 1
)
returning id
`, owner, leaseExpiresAt.Format(time.RFC3339Nano), retryFailed, claimedAt.Add(-failedContentRetryCooldown).Format(time.RFC3339Nano), retryUnavailable, claimedAt.Format(time.RFC3339Nano)).Scan(&queueID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim classification queue: %w", err)
	}
	return loadClaimedClassifyInput(ctx, tx, queueID, owner)
}

func loadClaimedClassifyInput(ctx context.Context, tx *sql.Tx, queueID, owner string) (*classifyInput, error) {
	var input classifyInput
	var needsDownload, favorite, hidden int
	err := tx.QueryRowContext(ctx, `
select q.id, q.asset_id, q.input_fingerprint, q.claim_owner,
       a.local_identifier, q.source_library_id, q.needs_download,
       a.media_type, a.media_subtypes, a.creation_date, a.width, a.height,
       a.favorite, a.hidden, a.burst_identifier, a.metadata_json
from classification_queue q
join asset a on a.id = q.asset_id
where q.id = ? and q.claim_owner = ?
`, queueID, owner).Scan(
		&input.QueueID,
		&input.AssetID,
		&input.InputFingerprint,
		&input.ClaimOwner,
		&input.LocalIdentifier,
		&input.SourceLibraryID,
		&needsDownload,
		&input.MediaType,
		&input.MediaSubtypes,
		&input.CreationDate,
		&input.Width,
		&input.Height,
		&favorite,
		&hidden,
		&input.BurstIdentifier,
		&input.MetadataJSON,
	)
	if err != nil {
		return nil, fmt.Errorf("load claimed classification input: %w", err)
	}
	input.NeedsDownload = needsDownload != 0
	input.Favorite = favorite != 0
	input.Hidden = hidden != 0
	input.Resources, err = loadClassifyResources(ctx, tx, input.AssetID)
	if err != nil {
		return nil, err
	}
	input.Albums, err = loadClassifyAlbums(ctx, tx, input.AssetID)
	if err != nil {
		return nil, err
	}
	return &input, nil
}

func newClassificationClaimOwner() (string, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("create classification claim: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

func lockCurrentClassificationClaim(ctx context.Context, tx *sql.Tx, input classifyInput, now time.Time) (bool, error) {
	result, err := tx.ExecContext(ctx, `
update classification_queue
set claim_expires_at = claim_expires_at
where id = ? and claim_owner = ? and input_fingerprint = ?
  and julianday(claim_expires_at) > julianday(?)
`, input.QueueID, input.ClaimOwner, input.InputFingerprint, now.Format(time.RFC3339Nano))
	if err != nil {
		return false, fmt.Errorf("validate classification claim: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows == 1, nil
}

func releaseClassificationClaims(db *sql.DB, owner string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = db.ExecContext(ctx, `
update classification_queue
set claim_owner = '', claim_expires_at = null
where claim_owner = ?
`, owner)
}

func prepareClassificationPreview(ctx context.Context, paths Paths, input *classifyInput, opts ClassifyOptions) (_ string, err error) {
	exporter := opts.previewExporter
	if exporter == nil {
		exporter = photos.ExportImagePreview
	}
	maxDimension := opts.PreviewMaxDimension
	if maxDimension <= 0 {
		maxDimension = 1600
	}
	cacheDir := paths.ClassificationPreviewCacheDir()
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("create classification preview cache: %w", err)
	}
	// Each invocation owns its preview file. Two concurrent classify runs can
	// select the same queue row, and a shared asset-derived name would let one
	// run delete or read the other's half-written preview.
	previewDir, err := os.MkdirTemp(cacheDir, "run-")
	if err != nil {
		return "", fmt.Errorf("create classification preview directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(previewDir)
		}
	}()
	if err := os.Chmod(previewDir, 0o700); err != nil {
		return "", fmt.Errorf("protect classification preview directory: %w", err)
	}
	previewName := strings.TrimPrefix(stableID("classification_preview", input.AssetID), "classification_preview:") + ".jpg"
	previewPath := filepath.Join(previewDir, previewName)
	timeout := opts.PreviewTimeout
	if timeout <= 0 {
		timeout = defaultPreviewTimeout
	}
	// PhotoKit can stall an iCloud download indefinitely; bound each preview so
	// one stuck asset fails instead of hanging the whole run.
	previewCtx, cancelPreview := context.WithTimeout(ctx, timeout)
	err = exporter(previewCtx, input.LocalIdentifier, previewPath, maxDimension, true)
	timedOut := ctx.Err() == nil && errors.Is(previewCtx.Err(), context.DeadlineExceeded)
	cancelPreview()
	if err != nil {
		if timedOut {
			return "", fmt.Errorf("download PhotoKit preview: timed out after %s", timeout)
		}
		return "", fmt.Errorf("download PhotoKit preview: %w", err)
	}
	info, statErr := os.Stat(previewPath)
	if statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", errors.New("download PhotoKit preview: exporter returned no image")
	}
	input.Resources = append(input.Resources, classificationPreviewResource(previewPath))
	return previewPath, nil
}

func classificationPreviewResource(path string) classifyResource {
	return classifyResource{
		ResourceType:     "classification_preview",
		UTI:              "public.jpeg",
		OriginalFilename: filepath.Base(path),
		LocalPath:        path,
		AvailableLocally: true,
	}
}

// A failed content classification (an iCloud download that never finishes, or
// unparseable model output) waits this long before another attempt, so a few
// stubborn assets are not retried on every pass. A recrawl that changes the
// asset re-queues it as pending right away.
const failedContentRetryCooldown = 7 * 24 * time.Hour

func classifyQueueStates(includeMetadataClassified bool) string {
	if includeMetadataClassified {
		return "'pending', 'metadata_classified'"
	}
	return "'pending'"
}

func loadClassifyResources(ctx context.Context, tx *sql.Tx, assetID string) ([]classifyResource, error) {
	rows, err := tx.QueryContext(ctx, `
select id, resource_type, uti, original_filename, local_path, available_locally, needs_download
from asset_resource
where asset_id = ?
  and deleted_at is null
order by resource_type, original_filename
`, assetID)
	if err != nil {
		return nil, fmt.Errorf("load classification resources: %w", err)
	}
	defer rows.Close()

	resources := []classifyResource{}
	for rows.Next() {
		var resource classifyResource
		var availableLocally, needsDownload int
		if err := rows.Scan(&resource.ID, &resource.ResourceType, &resource.UTI, &resource.OriginalFilename, &resource.LocalPath, &availableLocally, &needsDownload); err != nil {
			return nil, err
		}
		resource.AvailableLocally = availableLocally != 0
		resource.NeedsDownload = needsDownload != 0
		resources = append(resources, resource)
	}
	return resources, rows.Err()
}

func loadClassifyAlbums(ctx context.Context, tx *sql.Tx, assetID string) ([]classifyAlbum, error) {
	rows, err := tx.QueryContext(ctx, `
select album_title, album_kind, folder_path
from album_membership
where asset_id = ?
order by folder_path, album_title, album_kind
`, assetID)
	if err != nil {
		return nil, fmt.Errorf("load classification albums: %w", err)
	}
	defer rows.Close()

	albums := []classifyAlbum{}
	for rows.Next() {
		var album classifyAlbum
		if err := rows.Scan(&album.AlbumTitle, &album.AlbumKind, &album.FolderPath); err != nil {
			return nil, err
		}
		albums = append(albums, album)
	}
	return albums, rows.Err()
}

func classifyFromMetadata(input classifyInput) []visualObservation {
	out := []visualObservation{}
	add := func(kind, label string, confidence float64) {
		label = strings.TrimSpace(label)
		if label == "" {
			return
		}
		out = append(out, visualObservation{ObservationType: kind, Label: label, Confidence: confidence})
	}

	add("media_type", input.MediaType, 1)
	add("content_availability", pickLabel(input.hasLocalContent(), "local_content_available", "local_content_unavailable"), 1)
	if input.Width > 0 && input.Height > 0 {
		switch {
		case input.Width > input.Height:
			add("geometry", "landscape", 1)
		case input.Height > input.Width:
			add("geometry", "portrait", 1)
		default:
			add("geometry", "square", 1)
		}
	}
	if strings.TrimSpace(input.BurstIdentifier) != "" {
		add("capture_mode", "burst_member", 1)
	}
	for _, resource := range input.Resources {
		add("resource_type", resource.ResourceType, 1)
		add("resource_uti", resource.UTI, 1)
	}

	keywords := input.keywordText()
	if strings.Contains(keywords, "screenshot") || strings.Contains(keywords, "screen shot") {
		add("document_signal", "screenshot_candidate", 0.75)
	}
	if containsAny(keywords, "receipt", "invoice", "bill", "statement") {
		add("document_signal", "receipt_candidate", 0.65)
	}
	if containsAny(keywords, "document", "passport", "ticket", "boarding pass", "menu") {
		add("document_signal", "document_candidate", 0.6)
	}
	return dedupeVisualObservations(out)
}

func writeMetadataClassification(ctx context.Context, tx *sql.Tx, input classifyInput, observations []visualObservation, classifiedAt time.Time) (int, error) {
	written, err := writeMetadataObservations(ctx, tx, input, observations, classifiedAt)
	if err != nil {
		return written, err
	}
	state := "metadata_classified"
	reason := "local_metadata_observations"
	if !input.hasLocalContent() {
		reason = "local_metadata_observations_waiting_for_content"
	}
	if err := updateClassificationQueue(ctx, tx, input.QueueID, state, reason, classifiedAt); err != nil {
		return written, err
	}
	return written, nil
}

func writeMetadataObservations(ctx context.Context, tx *sql.Tx, input classifyInput, observations []visualObservation, classifiedAt time.Time) (int, error) {
	if err := clearMetadataObservations(ctx, tx, input.AssetID); err != nil {
		return 0, err
	}
	evidenceID := stableID("evidence", input.AssetID, "classification_input", metadataClassifierSource, metadataClassifierInputVersion)
	evidenceJSON, err := jsonText(map[string]any{
		"classifier":         metadataClassifierSource,
		"model_id":           metadataClassifierModelID,
		"input_version":      metadataClassifierInputVersion,
		"media_type":         input.MediaType,
		"media_subtypes":     input.MediaSubtypes,
		"creation_date":      input.CreationDate,
		"favorite":           input.Favorite,
		"hidden":             input.Hidden,
		"resource_count":     len(input.Resources),
		"album_count":        len(input.Albums),
		"width":              input.Width,
		"height":             input.Height,
		"has_local_content":  input.hasLocalContent(),
		"needs_download":     input.NeedsDownload,
		"classified_at":      classifiedAt.Format(time.RFC3339Nano),
		"metadata_only":      true,
		"content_not_opened": true,
	})
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, evidenceUpsertSQL, evidenceID, input.AssetID, "classification_input", metadataClassifierSource, input.AssetID+"/classification/archive_metadata", evidenceJSON); err != nil {
		return 0, fmt.Errorf("write classification evidence: %w", err)
	}

	written := 0
	for _, observation := range observations {
		observationID := stableID("visual_observation", input.AssetID, metadataClassifierSource, observation.ObservationType, observation.Label)
		if _, err := tx.ExecContext(ctx, `
insert into visual_observation(id, asset_id, observation_type, label, confidence, bounding_box_json, source, model_id, evidence_id)
values (?, ?, ?, ?, ?, '{}', ?, ?, ?)
`, observationID, input.AssetID, observation.ObservationType, observation.Label, observation.Confidence, metadataClassifierSource, metadataClassifierModelID, evidenceID); err != nil {
			return written, fmt.Errorf("write visual observation: %w", err)
		}
		if err := insertObservationFTS(ctx, tx, observationID, input.AssetID, observation.Label, strings.Join(nonEmpty(observation.ObservationType, observation.Label, metadataClassifierSource), " ")); err != nil {
			return written, fmt.Errorf("write observation fts: %w", err)
		}
		written++
	}

	return written, nil
}

func updateClassificationQueue(ctx context.Context, tx *sql.Tx, queueID, state, reason string, updatedAt time.Time) error {
	if _, err := tx.ExecContext(ctx, `
update classification_queue
set state = ?, reason = ?, updated_at = ?
where id = ?
`, state, reason, updatedAt.Format(time.RFC3339Nano), queueID); err != nil {
		return fmt.Errorf("update classification queue: %w", err)
	}
	return nil
}

func clearMetadataObservations(ctx context.Context, tx *sql.Tx, assetID string) error {
	if strings.TrimSpace(assetID) == "" {
		return errors.New("asset id is required")
	}
	if _, err := tx.ExecContext(ctx, `
delete from observation_fts
where rowid in (
    select mapped.fts_rowid
    from observation_fts_rowid mapped
    join visual_observation visual on visual.id = mapped.observation_id
    where visual.asset_id = ? and visual.source = ? and visual.model_id = ?
  )
`, assetID, metadataClassifierSource, metadataClassifierModelID); err != nil {
		return fmt.Errorf("clear metadata observation fts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
delete from observation_fts_rowid
where observation_id in (
  select id from visual_observation
  where asset_id = ? and source = ? and model_id = ?
)
`, assetID, metadataClassifierSource, metadataClassifierModelID); err != nil {
		return fmt.Errorf("clear metadata observation FTS mappings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
delete from visual_observation
where asset_id = ? and source = ? and model_id = ?
`, assetID, metadataClassifierSource, metadataClassifierModelID); err != nil {
		return fmt.Errorf("clear metadata visual observations: %w", err)
	}
	return nil
}

func (input classifyInput) hasLocalContent() bool {
	for _, resource := range input.Resources {
		if resource.AvailableLocally || strings.TrimSpace(resource.LocalPath) != "" {
			return true
		}
	}
	return false
}

func (input classifyInput) hasUnavailableLocalModelContent(hasImage bool) bool {
	if hasImage {
		return false
	}
	if input.MediaType != "image" {
		return true
	}
	// An iCloud/shared asset without downloadable content must leave the queue.
	return !input.NeedsDownload
}

func (input classifyInput) keywordText() string {
	parts := []string{input.MediaType, input.MediaSubtypes, input.MetadataJSON}
	for _, resource := range input.Resources {
		parts = append(parts, resource.ResourceType, resource.UTI, resource.OriginalFilename)
	}
	for _, album := range input.Albums {
		parts = append(parts, album.AlbumTitle, album.AlbumKind, album.FolderPath)
	}
	return strings.ToLower(strings.Join(parts, " "))
}

func dedupeVisualObservations(observations []visualObservation) []visualObservation {
	seen := map[string]bool{}
	out := make([]visualObservation, 0, len(observations))
	for _, observation := range observations {
		key := observation.ObservationType + "\x00" + observation.Label
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, observation)
	}
	return out
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func pickLabel(condition bool, ifTrue, ifFalse string) string {
	if condition {
		return ifTrue
	}
	return ifFalse
}
