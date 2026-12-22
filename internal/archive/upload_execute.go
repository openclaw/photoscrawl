package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type ModelUploadOptions struct {
	Manifest, ManifestSHA256 string
	TokenEnv, TokenFile      string
	AllowModelUpload         bool
	Notice                   io.Writer
}

type ModelUploadResult struct {
	Attempted   int `json:"attempted"`
	Classified  int `json:"classified"`
	Skipped     int `json:"skipped"`
	Unavailable int `json:"unavailable"`
}

func (r ModelUploadResult) String() string {
	return fmt.Sprintf("attempted=%d classified=%d skipped=%d unavailable=%d", r.Attempted, r.Classified, r.Skipped, r.Unavailable)
}

func ExecuteModelUpload(ctx context.Context, paths Paths, opts ModelUploadOptions) (ModelUploadResult, error) {
	transport := remoteTransport()
	defer transport.CloseIdleConnections()
	return executeModelUpload(ctx, paths, opts, transport)
}

func executeModelUpload(ctx context.Context, paths Paths, opts ModelUploadOptions, transport http.RoundTripper) (result ModelUploadResult, returnErr error) {
	if !opts.AllowModelUpload {
		return result, errors.New("remote images require explicit --allow-model-upload on every invocation")
	}
	restore, err := localResourceGuard()
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, restore()) }()

	plan, err := loadUploadPlan(paths.Database, opts)
	if err != nil {
		return result, err
	}
	token, err := uploadToken(opts)
	if err != nil {
		return result, err
	}
	encoded, _ := json.Marshal(plan)
	endpoint, _ := url.Parse(plan.Endpoint)
	if bytes.Contains(encoded, []byte(token)) || strings.Contains(endpoint.Path, token) {
		return result, errors.New("credential must be separate from the upload plan")
	}

	db, err := openArchiveStoreWithValidation(ctx, plan.Database, func(db *sql.DB) error {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, asset := range plan.Assets {
			if _, err := revalidateUpload(ctx, tx, asset); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return result, errors.New("upload plan no longer matches the archive or local images; plan again")
	}
	defer db.Close()

	for _, asset := range plan.Assets {
		switch asset.Disposition {
		case "skipped":
			result.Skipped++
		case "unavailable":
			result.Unavailable++
		}
	}
	if result.Skipped+result.Unavailable == len(plan.Assets) {
		return result, nil
	}
	if opts.Notice == nil {
		return result, errors.New("missing remote destination notice")
	}
	if _, err := fmt.Fprintf(opts.Notice, "Sending images to %s after removing embedded photo metadata. Visible details such as street signs and retained ICC colour profiles, which can identify devices or authors, still reach the host.\n", endpoint.Host); err != nil {
		return result, errors.New("could not display remote destination")
	}
	for _, asset := range plan.Assets {
		if asset.Disposition == "upload" {
			if err := result.uploadOne(ctx, db.DB(), plan, asset, token, transport); err != nil {
				return result, err
			}
			result.Classified++
		}
	}
	return result, nil
}

func loadUploadPlan(database string, opts ModelUploadOptions) (UploadPlan, error) {
	var plan UploadPlan
	data, err := readPrivateUploadFile(opts.Manifest, 16<<20)
	if err != nil {
		return plan, errors.New("--manifest must be a private local upload plan")
	}
	sum := sha256.Sum256(data)
	if opts.ManifestSHA256 != hex.EncodeToString(sum[:]) {
		return plan, errors.New("--manifest-sha256 must match the reviewed upload plan")
	}
	if json.Unmarshal(data, &plan) != nil {
		return plan, errors.New("invalid upload plan")
	}
	canonical, err := json.MarshalIndent(plan, "", "  ")
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) || plan.Version != uploadPlanVersion || plan.Executable || len(plan.Assets) == 0 || len(plan.Assets) > 1000 {
		return plan, errors.New("expected an unmodified version 2 upload preview; plan again")
	}
	filename, err := archiveFilename(database)
	if err != nil || filename != plan.Database || verifyLocalPath(filename) != nil || !plan.sameArchive() {
		return plan, errors.New("plan requires the original local archive; plan again")
	}
	endpoint, err := plannedUploadEndpoint(plan.Endpoint)
	if err != nil || endpoint != plan.Endpoint || !validUploadModel(plan.Model) {
		return plan, errors.New("invalid HTTPS endpoint or model in upload plan")
	}
	if !plan.ExpiresAt.Equal(plan.CreatedAt.Add(time.Hour)) || !plan.current() {
		return plan, errors.New("upload plan expired or invalid; plan again")
	}
	seen := make(map[string]bool)
	for _, asset := range plan.Assets {
		if seen[asset.AssetID] || asset.AssetID == "" || strings.TrimSpace(asset.RequestedID) == "" {
			return plan, errors.New("invalid or duplicate selection in upload plan")
		}
		seen[asset.AssetID] = true
	}
	return plan, nil
}

func (p UploadPlan) current() bool {
	now := time.Now()
	return !now.Before(p.CreatedAt) && now.Before(p.ExpiresAt)
}

func revalidateUpload(ctx context.Context, tx *sql.Tx, expected UploadPlanAsset) ([]byte, error) {
	actual, data, err := planUploadAsset(ctx, tx, expected.RequestedID)
	if err != nil || actual != expected {
		return nil, errors.New("selection or local resource changed; plan again")
	}
	return data, nil
}

var uploadEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var bearerValue = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

func uploadToken(opts ModelUploadOptions) (string, error) {
	const limit = 8192
	var token string
	switch {
	case opts.TokenFile != "" && opts.TokenEnv == "":
		data, err := readPrivateUploadFile(opts.TokenFile, limit)
		if err != nil {
			return "", errors.New("--token-file requires an owner-private local file")
		}
		token = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	case opts.TokenFile == "" && uploadEnvName.MatchString(opts.TokenEnv):
		token = os.Getenv(opts.TokenEnv)
	default:
		return "", errors.New("specify exactly one of --token-env NAME or --token-file PATH")
	}
	if len(token) > limit || !bearerValue.MatchString(token) {
		return "", errors.New("missing or invalid remote bearer credential")
	}
	return token, nil
}

func readPrivateUploadFile(path string, limit int64) ([]byte, error) {
	bad := errors.New("invalid private upload file")
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, bad
	}
	parent, err = filepath.Abs(parent)
	if err != nil || verifyManifestAncestors(parent) != nil {
		return nil, bad
	}
	path = filepath.Join(parent, filepath.Base(path))
	if verifyLocalPath(path) != nil || verifyManifestDestination(path) != nil {
		return nil, bad
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, bad
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, bad
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || verifyPrivateFile(file) != nil {
		return nil, bad
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	after, statErr := file.Stat()
	if err != nil || statErr != nil || int64(len(data)) != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, bad
	}
	return data, nil
}
