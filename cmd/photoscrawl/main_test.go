package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openclaw/crawlkit/output"
	"github.com/openclaw/photoscrawl/internal/archive"
	"github.com/openclaw/photoscrawl/internal/place"
	_ "modernc.org/sqlite"
)

func TestPlaceContextRawDispatchParsesInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(path, []byte("{invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), []string{place.RawContextCommand, "--input", path})
	if output.IsUsage(err) {
		t.Fatalf("raw context command returned a usage error: %v", err)
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) || !strings.HasPrefix(err.Error(), "read place input:") {
		t.Fatalf("raw context error = %v, want an input JSON parse error", err)
	}
}

func TestCommandContextSecondInterruptTerminates(t *testing.T) {
	if os.Getenv("PHOTOSCRAWL_TEST_SIGNAL_CHILD") == "1" {
		ctx, stop := commandContext()
		defer stop()
		fmt.Println("ready")
		<-ctx.Done()
		fmt.Println("canceled")
		fmt.Printf("signal-cause=%t\n", context.Cause(ctx) != context.Canceled)
		select {}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestCommandContextSecondInterruptTerminates$")
	cmd.Env = append(os.Environ(), "PHOTOSCRAWL_TEST_SIGNAL_CHILD=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatal("child did not install signal handling")
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() || scanner.Text() != "canceled" {
		t.Fatal("first interrupt did not cancel the context")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if !scanner.Scan() || scanner.Text() != "signal-cause=true" {
		t.Fatal("first interrupt lost its signal-specific cancellation cause")
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || ctx.Err() != nil {
			t.Fatalf("second interrupt did not terminate child: %v", err)
		}
		status, ok := exit.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
			t.Fatalf("child exit = %v, want SIGINT termination", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second interrupt was swallowed")
	}
}

func TestWriteVersion(t *testing.T) {
	previous := version
	version = "0.1.0-test"
	t.Cleanup(func() { version = previous })

	var out bytes.Buffer
	if err := writeVersion(&out); err != nil {
		t.Fatalf("writeVersion failed: %v", err)
	}
	if got := out.String(); got != "0.1.0-test\n" {
		t.Fatalf("version output = %q", got)
	}
}

func TestUsageListsPhotoAssistCommands(t *testing.T) {
	err := usage()
	for _, command := range []string{"sheet", "similar", "forgotten", "share-check"} {
		if !strings.Contains(err.Error(), command) {
			t.Fatalf("usage does not list %q: %v", command, err)
		}
	}
}

func TestRankRejectsLimitFlag(t *testing.T) {
	err := run(context.Background(), []string{"rank", "--limit", "1"})
	if !output.IsUsage(err) || !strings.Contains(err.Error(), "flag provided but not defined: -limit") {
		t.Fatalf("rank --limit error = %v, want usage error", err)
	}
}

func TestInitExistingArchiveDoesNotRequireSnapshotScratchSpace(t *testing.T) {
	database := filepath.Join(t.TempDir(), "photos.sqlite")
	if _, err := archive.Init(context.Background(), archive.Paths{Database: database}); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocked)
	if err := run(context.Background(), []string{"init", "--db", database, "--json"}); err != nil {
		t.Fatalf("init of a quiescent archive required snapshot scratch space: %v", err)
	}
}

func TestStatusFullCheckUsesSnapshotScratchSpace(t *testing.T) {
	database := filepath.Join(t.TempDir(), "photos.sqlite")
	if _, err := archive.Init(context.Background(), archive.Paths{Database: database}); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"status", "--db", database, "--full-check", "--json"}); err != nil {
		t.Fatalf("status --full-check: %v", err)
	}
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocked)
	err := run(context.Background(), []string{"status", "--db", database, "--full-check", "--json"})
	if err == nil || output.IsUsage(err) || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("status --full-check error = %v, want snapshot scratch-space failure", err)
	}
}

func TestJoinedQueryPreservesLauncherArguments(t *testing.T) {
	if got := joinedQuery("hello", []string{"world", "photos"}); got != "hello world photos" {
		t.Fatalf("joined query = %q", got)
	}
	if got := joinedQuery("", []string{"hello", "world"}); got != "hello world" {
		t.Fatalf("positional query = %q", got)
	}
}

func TestPlaceBackfillRunReturnsCanceledDuringRetrySleep(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "photos.sqlite")
	outDir := filepath.Join(dir, "backfill")
	if err := writePlaceBackfillRetryFixture(dbPath, outDir); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		started := time.Now()
		go func() {
			errCh <- run(ctx, []string{"place-backfill", "--db", dbPath, "--out", outDir, "--json"})
		}()
		synctest.Wait()
		if _, err := os.Stat(filepath.Join(outDir, "identities.json")); err != nil {
			t.Fatalf("backfill did not finish retry setup: %v", err)
		}
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("place-backfill run error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("cancellation waited for retry timer: %s", elapsed)
		}
	})
}

func writePlaceBackfillRetryFixture(dbPath, outDir string) error {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`
create table asset (id text primary key, creation_date text);
create table location_observation (
  asset_id text,
  latitude real,
  longitude real,
  horizontal_accuracy real
);
insert into asset values ('asset:1', '2026-05-30T12:00:00Z');
insert into location_observation values ('asset:1', 52.379189, 4.899431, 8.5);
`); err != nil {
		return err
	}
	for _, name := range []string{"outputs", "errors", "attempts", "logs"} {
		if err := os.MkdirAll(filepath.Join(outDir, name), 0o700); err != nil {
			return err
		}
	}
	manifest := []byte(`[{"index":0,"latitude":52.379189,"longitude":4.899431,"accuracy_meters":8.5}]`)
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), manifest, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "attempts", "000000.jsonl"), []byte("{}\n"), 0o600)
}

func TestClassifyCompletionFlagsFailBeforeDatabaseMutation(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		args []string
		want string
	}{
		{name: "invalid_env", env: "bad", want: "positive integer"},
		{name: "empty_flag", env: "512", args: []string{"--local-model-max-tokens="}, want: "positive integer"},
		{name: "invalid_flag", args: []string{"--local-model-max-tokens=0"}, want: "positive integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS", tc.env)
			database := filepath.Join(t.TempDir(), "must-not-exist.sqlite")
			args := append([]string{"classify", "--db", database}, tc.args...)
			err := run(context.Background(), args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v", err)
			}
			if _, err := os.Stat(database); !os.IsNotExist(err) {
				t.Fatalf("database mutated: %v", err)
			}
		})
	}
}

func TestClassifyCompletionFlagOverridesInvalidEnvironment(t *testing.T) {
	t.Setenv("PHOTOSCRAWL_LOCAL_MODEL_MAX_TOKENS", "bad")
	directory := t.TempDir()
	err := run(context.Background(), []string{"classify", "--db", directory, "--local-model-max-tokens=4096"})
	if err == nil || strings.Contains(err.Error(), "positive integer") || strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("flag did not override environment: %v", err)
	}
}

func TestExecuteModelUploadFlags(t *testing.T) {
	db := filepath.Join(t.TempDir(), "untouched.sqlite")
	for _, extra := range [][]string{
		{"--all"}, {"--local-model", "example"}, {"--allow-icloud-downloads"},
		{"--token=synthetic-invalid-argument"}, {"--allow-model-upload=synthetic-invalid-argument"},
		{"--format", "synthetic-invalid-argument"}, {"--token-env", "SYNTHETIC_KEY", "unexpected"},
	} {
		err := run(t.Context(), append([]string{"execute-model-upload", "--db", db}, extra...))
		if !output.IsUsage(err) || strings.Contains(err.Error(), "synthetic-invalid-argument") {
			t.Fatal("expected a safe usage error")
		}
	}
	err := run(t.Context(), []string{"execute-model-upload", "--db", db, "--json", "--manifest", "missing", "--token-env", "SYNTHETIC_KEY"})
	if err == nil || !strings.Contains(err.Error(), "--allow-model-upload") {
		t.Fatal("expected explicit consent error")
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("invalid or unconsented command opened archive")
	}
}

func TestModelUploadPartialResultKeepsFailure(t *testing.T) {
	var out bytes.Buffer
	failed := errors.New("remote model HTTP 401")
	result := archive.ModelUploadResult{Attempted: 2, Classified: 1}
	err := writeModelUploadResult(&out, output.JSON, result, failed)
	var reported archive.ModelUploadResult
	if !errors.Is(err, failed) || json.Unmarshal(out.Bytes(), &reported) != nil || reported != result || strings.Contains(out.String(), failed.Error()) {
		t.Fatal("partial upload must report safe counts and exit with the original error")
	}
}

func TestScopeValidationBeforeArchiveAccess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ command, options string }{
		{"init", "db"}, {"status", "db"}, {"crawl", "library provider db"}, {"import-apple", "library"},
		{"find", "person from to place query media rank exclude-ids-file"},
		{"rank", "person from to place query media rank exclude-ids-file ids-file group"},
		{"classify", "reservation local-model local-model-api local-model-url"},
		{"plan-model-upload", "ids-file model endpoint output"},
		{"execute-model-upload", "manifest manifest-sha256 token-env token-file"},
		{"reserve-classification", "ids-file output"}, {"release-classification", "reservation"},
		{"junk", "kind older-than exclude-ids-file"}, {"forgotten", "from to exclude-ids-file"},
		{"similar", "id exclude-ids-file"}, {"sheet", "ids-file files-file"}, {"share-check", "ids-file exclude-ids-file"},
		{"timeline", "from to"}, {"search", "query"}, {"open", "id"}, {"evidence", "row-id"}, {"neighbors", "id"}, {"export", "id output"},
		{"place-card", "input"}, {"place-context", "input"}, {place.RawContextCommand, "input"}, {"place-backfill", "out"},
		{"eval-card", "library out cache-dir prompt models ollama-url sample"},
	} {
		for name := range strings.FieldsSeq(tc.options) {
			for _, values := range [][]string{nil, {""}, {" \t "}, {"--json"}} {
				args := append([]string{tc.command, "--" + name}, values...)
				err := run(t.Context(), args)
				if !output.IsUsage(err) || !strings.Contains(err.Error(), name) {
					t.Fatalf("%q: %v", args, err)
				}
			}
		}
	}
	for _, args := range [][]string{{"find", "--person=Alex", "--person="}, {"classify", "--reservation=", "--reservation=cohort"}, {"eval-card", "--models=, ,"}} {
		if err := run(t.Context(), args); !output.IsUsage(err) {
			t.Fatalf("%q: %v", args, err)
		}
	}
}

func TestAllCommandHelp(t *testing.T) {
	_, commands, _ := strings.Cut(usage().Error(), "<")
	for command := range strings.SplitSeq(strings.TrimSuffix(commands, ">"), "|") {
		if err := run(t.Context(), []string{command, "--help"}); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
}
