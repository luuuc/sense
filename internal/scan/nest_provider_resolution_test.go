package scan_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/luuuc/sense/internal/scan"
)

// A Nest spec file overriding a provider ({ provide: T, useClass: Fake }) is a
// test mock, not the app's wiring. A production @Inject(T) must not bind into
// it, while a production provider of the same shape is bound normally.
func TestNestInjectionNeverBindsIntoSpecMocks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"src/svc.ts":        "export class Svc {\n  constructor(@Inject(MAILER) m: Mailer) {}\n}\n",
		"src/svc.spec.ts":   "const m = { provide: MAILER, useClass: FakeMailer };\nexport class FakeMailer {}\n",
		"src/app.module.ts": "const p = { provide: CLOCK, useClass: RealClock };\nexport class RealClock {}\nexport class Uses {\n  constructor(@Inject(CLOCK) c: Clock) {}\n}\n",
	} {
		writeFile(t, filepath.Join(root, rel), content)
	}
	if _, err := scan.Run(context.Background(), quietOpts(root)); err != nil {
		t.Fatalf("scan: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	bound := func(source, target string) string {
		var path string
		_ = db.QueryRow(`
			SELECT f.path FROM sense_edges e
			JOIN sense_symbols s ON e.source_id = s.id
			JOIN sense_symbols tg ON e.target_id = tg.id
			JOIN sense_files f ON tg.file_id = f.id
			WHERE s.qualified = ? AND tg.qualified = ?`, source, target).Scan(&path)
		return path
	}
	if got := bound("Svc", "nest-provider:MAILER"); got != "" {
		t.Errorf("production Svc bound into the spec mock at %s", got)
	}
	if got := bound("Uses", "nest-provider:CLOCK"); got != "src/app.module.ts" {
		t.Errorf("Uses -> nest-provider:CLOCK bound at %q, want src/app.module.ts", got)
	}
}
