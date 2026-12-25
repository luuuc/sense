package mcpserver

import (
	"context"
	"database/sql"
	"time"

	"github.com/luuuc/sense/internal/mcpio"
)

// computeFreshness builds the freshness footer. stale is how many files the
// index is behind, nil when unknown.
func computeFreshness(ctx context.Context, db *sql.DB, stale *int) *mcpio.Freshness {
	var lastScanStr sql.NullString
	row := db.QueryRowContext(ctx, `SELECT MAX(indexed_at) FROM sense_files`)
	if err := row.Scan(&lastScanStr); err != nil || !lastScanStr.Valid {
		return nil
	}

	lastScan, err := time.Parse(time.RFC3339Nano, lastScanStr.String)
	if err != nil {
		return nil
	}

	ageSeconds := int64(time.Since(lastScan).Seconds())
	lastScanFmt := lastScan.UTC().Format(time.RFC3339)

	return &mcpio.Freshness{
		LastScan:        &lastScanFmt,
		IndexAgeSeconds: &ageSeconds,
		StaleFilesSeen:  stale,
	}
}
