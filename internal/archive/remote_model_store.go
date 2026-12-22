package archive

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

func (result *ModelUploadResult) uploadOne(ctx context.Context, db *sql.DB, plan UploadPlan, asset UploadPlanAsset, token string, transport http.RoundTripper) error {
	source := stableID("remote_multimodal", plan.Endpoint)
	started := time.Now().UTC().Format(time.RFC3339Nano)
	runID := stableID("model_run", source, plan.Model, asset.AssetID, started)
	metadata := map[string]any{
		"classifier": source, "model_id": plan.Model, "model_api": "openai", "prompt_version": localModelPromptVersion,
		"endpoint": plan.Endpoint, "network_scope": "remote", "local_only": false,
		"asset_id": asset.AssetID, "source_library_id": asset.SourceLibraryID, "input_fingerprint": asset.InputFingerprint,
		"resource_id": asset.ResourceID, "resource_kind": asset.ResourceKind, "media_type": asset.MediaType,
		"image_bytes": asset.ImageBytes, "image_sha256": asset.ImageSHA256,
		"upload_bytes": asset.UploadBytes, "upload_sha256": asset.UploadSHA256,
		"outcome": "pending", "cloud_transmitted": nil,
	}
	pending, err := jsonText(metadata)
	if err != nil {
		return errors.New("cannot prepare remote transmission record")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("cannot begin remote transmission record")
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
insert into model_run(id,source,model_id,prompt_version,started_at,completed_at,input_count,metadata_json)
values (?,?,?,?,?,'',1,?)`, runID, source, plan.Model, localModelPromptVersion, started, pending)
	if err != nil {
		return errors.New("cannot record remote transmission attempt")
	}
	data, err := revalidateUpload(ctx, tx, asset)
	if err != nil {
		return err
	}
	remoteCtx, cancel := context.WithTimeout(ctx, min(10*time.Minute, time.Until(plan.ExpiresAt)))
	defer cancel()
	var writeReport atomic.Pointer[httptrace.WroteRequestInfo]
	remoteCtx = httptrace.WithClientTrace(remoteCtx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		writeReport.Store(&info)
	}})
	req, err := remoteRequest(remoteCtx, plan, asset, data, token)
	if err != nil {
		return err
	}
	if !plan.current() || !plan.sameArchive() {
		return errors.New("upload plan expired or archive changed; plan again")
	}
	if err := tx.Commit(); err != nil {
		return errors.New("cannot save remote transmission attempt")
	}
	result.Attempted++
	completion, callErr := sendRemote(transport, req, plan.Model, token)
	report := writeReport.Load()
	switch {
	case report == nil:
		metadata["request_write"] = "not_observed"
	case report.Err != nil:
		metadata["request_write"] = "reported_error"
	default:
		metadata["request_write"] = "reported_complete"
	}
	if callErr == nil && report != nil && report.Err == nil {
		metadata["image_transmitted"] = true
		metadata["cloud_transmitted"] = true
		metadata["transmitted_image_bytes"] = asset.UploadBytes
		metadata["transmitted_image_sha256"] = asset.UploadSHA256
	} else if callErr == nil {
		completion = remoteCompletion{status: completion.status, outcome: "unconfirmed_write"}
		callErr = errors.New("could not confirm complete request write")
	}
	if completion.reportedModel != "" {
		metadata["reported_model_id"] = completion.reportedModel
	}
	metadata["outcome"] = completion.outcome
	metadata["http_status"] = completion.status
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if err := finishRemoteRun(saveCtx, db, plan, asset, source, runID, metadata, completion); err != nil {
		if errors.Is(err, errStaleUpload) {
			return err
		}
		return errors.New("remote request attempted; could not save classification outcome")
	}
	return callErr
}

var errStaleUpload = errors.New("image sent but selection changed during upload; observations discarded")

func finishRemoteRun(ctx context.Context, db *sql.DB, plan UploadPlan, asset UploadPlanAsset, source, runID string, metadata map[string]any, completion remoteCompletion) error {
	if !plan.sameArchive() {
		return errors.New("upload archive changed during request")
	}
	completed := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	runJSON, err := jsonText(metadata)
	if err != nil {
		return err
	}
	update, err := tx.ExecContext(ctx, `update model_run set completed_at=?, metadata_json=? where id=? and completed_at=''`, completed, runJSON, runID)
	if err != nil {
		return err
	}
	if n, err := update.RowsAffected(); err != nil || n != 1 {
		return errors.New("pending remote attempt no longer present")
	}
	commit := func() error {
		if !plan.sameArchive() {
			return errors.New("upload archive changed while saving result")
		}
		return tx.Commit()
	}
	if completion.payload == nil {
		return commit()
	}
	if _, err := revalidateUpload(ctx, tx, asset); err != nil {
		if _, err := tx.ExecContext(ctx, `update model_run set metadata_json=json_set(metadata_json,'$.outcome','input_changed') where id=?`, runID); err != nil {
			return err
		}
		if err := commit(); err != nil {
			return err
		}
		return errStaleUpload
	}
	evidenceID := stableID("evidence", asset.AssetID, "content_classification", source, plan.Model, localModelPromptVersion)
	metadata["model_run_id"] = runID
	metadata["classified_at"] = completed
	metadata["raw_response"] = completion.raw
	metadata["parsed_response"] = completion.payload
	evidenceJSON, err := jsonText(metadata)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, evidenceUpsertSQL, evidenceID, asset.AssetID, "content_classification", source, asset.AssetID+"/classification/"+source, evidenceJSON); err != nil {
		return err
	}
	if err := clearModelObservations(ctx, tx, asset.AssetID, source, plan.Model); err != nil {
		return err
	}
	if _, err := insertModelObservations(ctx, tx, asset.AssetID, source, plan.Model, localModelPromptVersion, evidenceID, completion.observations); err != nil {
		return err
	}
	return commit()
}
