package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
)

// duckdbExtensions is the list of DuckDB extensions required by WeKnora's
// data analysis tool. `spatial` is used for layer metadata (st_read_meta)
// so we can enumerate sheet names from Excel files, while `excel` provides
// the dedicated read_xlsx reader with proper type inference.
var duckdbExtensions = []string{"spatial", "excel"}

const (
	// The extension CDN (extensions.duckdb.org) is a public endpoint that
	// intermittently resets long downloads ("Failed to read connection"),
	// and DuckDB's client does not retry: one reset fails the image build.
	// Bounded retries here turn that transient failure into a slow build.
	installAttempts   = 3
	installRetryDelay = 5 * time.Second
	// A stalled CDN connection must not hang the image build forever; fail
	// the attempt and let the retry start a fresh download.
	installAttemptTimeout = 5 * time.Minute
)

// installExtension runs INSTALL with bounded retries and exponential
// backoff; INSTALL is idempotent, so a retry after a partial download is
// safe.
func installExtension(ctx context.Context, sqlDB *sql.DB, ext string) error {
	var lastErr error
	for attempt := 1; attempt <= installAttempts; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, installAttemptTimeout)
		_, err := sqlDB.ExecContext(attemptCtx, fmt.Sprintf("INSTALL %s;", ext))
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		log.Printf("duckdb: INSTALL %s attempt %d/%d failed: %v", ext, attempt, installAttempts, err)
		if attempt < installAttempts {
			timer := time.NewTimer(installRetryDelay << (attempt - 1))
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("install %s aborted: %w (last error: %v)", ext, ctx.Err(), lastErr)
			case <-timer.C:
			}
		}
	}
	return fmt.Errorf("failed to install %s extension after %d attempts: %w", ext, installAttempts, lastErr)
}

func downloadExtensions() {
	ctx := context.Background()

	sqlDB, err := sql.Open("duckdb", ":memory:")
	if err != nil {
		panic(err)
	}
	defer sqlDB.Close()

	for _, ext := range duckdbExtensions {
		if err := installExtension(ctx, sqlDB, ext); err != nil {
			panic(err)
		}
		if _, err := sqlDB.ExecContext(ctx, fmt.Sprintf("LOAD %s;", ext)); err != nil {
			panic(fmt.Errorf("failed to load %s extension: %w", ext, err))
		}
	}
}

func main() {
	downloadExtensions()
}
