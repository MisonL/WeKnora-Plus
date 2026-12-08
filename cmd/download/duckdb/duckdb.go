package main

import (
	"context"
	"database/sql"
	"fmt"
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
)

// installExtension runs INSTALL with bounded retries and exponential
// backoff; INSTALL is idempotent, so a retry after a partial download is
// safe.
func installExtension(ctx context.Context, sqlDB *sql.DB, ext string) error {
	var lastErr error
	for attempt := 1; attempt <= installAttempts; attempt++ {
		if _, err := sqlDB.ExecContext(ctx, fmt.Sprintf("INSTALL %s;", ext)); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt < installAttempts {
			time.Sleep(installRetryDelay << (attempt - 1))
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
