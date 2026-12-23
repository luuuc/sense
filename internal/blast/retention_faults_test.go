package blast

// Fault-injection coverage for the retention closure's error returns: every
// SQL helper propagates query failures, row-scan failures, and iteration
// failures up through loadRetention. A healthy database never reaches these
// branches; the fault driver (symbols_faults_test.go) forces them.

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/sqlite"
)

// openRetentionFaultDB seeds the minimal laundering shape (subject, carrier,
// rare interface + member, holder) on the fault driver so every retention
// query executes.
func openRetentionFaultDB(t *testing.T) (*sql.DB, model.Symbol, []int64) {
	t.Helper()
	return openRetentionFaultDBSeeded(t, false)
}

// openRetentionFaultDBSeeded is openRetentionFaultDB with a switch for the
// purity path: withTestSatisfier adds a second satisfier declared in a test
// file, so the refusal (and the name hydration it triggers) actually runs and
// its failure modes can be armed.
func openRetentionFaultDBSeeded(t *testing.T, withTestSatisfier bool) (*sql.DB, model.Symbol, []int64) {
	t.Helper()
	ctx := context.Background()
	dbPath := t.TempDir() + "/retention.db"
	adapter, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	var subject model.Symbol
	var composerIDs []int64
	var testSatisfierID int64
	err = adapter.InTx(ctx, func() error {
		f, err := adapter.WriteFile(ctx, &model.File{
			Path: "widget.go", Language: "go", Hash: "h1", Symbols: 5, IndexedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		write := func(name string, kind model.SymbolKind, parent *int64) int64 {
			id, werr := adapter.WriteSymbol(ctx, &model.Symbol{
				FileID: f, Name: name, Qualified: name, Kind: kind,
				ParentID: parent, LineStart: 1, LineEnd: 2,
			})
			if werr != nil {
				err = werr
			}
			return id
		}
		subjectID := write("Widget", model.KindClass, nil)
		carrier := write("Carrier", model.KindClass, nil)
		iface := write("RareIface", model.KindInterface, nil)
		write("VisitRareThing", model.KindMethod, &iface)
		holder := write("Holder", model.KindClass, nil)
		screen := write("Screen", model.KindClass, nil)
		if err != nil {
			return err
		}
		edge := func(src, tgt int64, kind model.EdgeKind) {
			if _, werr := adapter.WriteEdge(ctx, &model.Edge{
				SourceID: &src, TargetID: tgt, Kind: kind, FileID: f, Confidence: 0.9,
			}); werr != nil {
				err = werr
			}
		}
		edge(screen, carrier, model.EdgeComposes) // one model away: a Swift subject's view query runs
		edge(carrier, subjectID, model.EdgeComposes)
		edge(carrier, iface, model.EdgeInherits)
		edge(holder, iface, model.EdgeComposes)
		if withTestSatisfier {
			tf, ferr := adapter.WriteFile(ctx, &model.File{
				Path: "widget_test.go", Language: "go", Hash: "h2", Symbols: 1, IndexedAt: time.Now().UTC(),
			})
			if ferr != nil {
				return ferr
			}
			fake, werr := adapter.WriteSymbol(ctx, &model.Symbol{
				FileID: tf, Name: "FakeCarrier", Qualified: "FakeCarrier",
				Kind: model.KindClass, LineStart: 1, LineEnd: 2,
			})
			if werr != nil {
				return werr
			}
			edge(fake, subjectID, model.EdgeComposes)
			edge(fake, iface, model.EdgeInherits)
			// The closure's level 1 is the caller-supplied composer list (in
			// production, inboundComposers finds it), so the fake must be in
			// it or purity has nothing to refuse.
			testSatisfierID = fake
		}
		if err != nil {
			return err
		}
		subject = model.Symbol{ID: subjectID, Name: "Widget", Qualified: "Widget", Kind: model.KindClass, FileID: f}
		composerIDs = []int64{carrier}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if testSatisfierID != 0 {
		composerIDs = append(composerIDs, testSatisfierID)
	}

	blastFaultOnce.Do(func() {
		probe, perr := sql.Open("sqlite", ":memory:")
		if perr != nil {
			panic(perr)
		}
		base := probe.Driver()
		_ = probe.Close()
		sql.Register("sqlite-blastfault", &blastFaultDriver{base: base})
	})
	db, err := sql.Open("sqlite-blastfault", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open fault db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db, subject, composerIDs
}

func runRetention(t *testing.T, db *sql.DB, subject model.Symbol, composerIDs []int64) error {
	t.Helper()
	noSelf := func(model.Symbol) bool { return false }
	_, err := loadRetention(context.Background(), db, subject, []int64{subject.ID},
		composerIDs, map[int64]struct{}{}, map[int64]struct{}{}, noSelf, retentionPage{limit: 100})
	return err
}

// TestRetentionPropagatesQueryFaults arms an outright query failure on each
// distinct retention query and expects loadRetention to surface it.
func TestRetentionPropagatesQueryFaults(t *testing.T) {
	cases := map[string]string{
		"level1_embedders":    `e.kind IN ('includes')`,
		"level1_kind_filter":  `AND kind != 'interface'`,
		"deeper_levels":       `e.kind IN ('composes','includes')`,
		"forward_interfaces":  `e.kind = 'inherits'`,
		"sole_members":        `AND kind = 'method'`,
		"name_frequency":      `GROUP BY name`,
		"hydration":           `docstring, complexity, snippet`,
		"via_satisfier_count": `COUNT(DISTINCT e.source_id)`,
	}
	for name, sub := range cases {
		t.Run(name, func(t *testing.T) {
			db, subject, composerIDs := openRetentionFaultDB(t)
			armBlastQueryFault(sub)
			t.Cleanup(disarmBlastFaults)
			if err := runRetention(t, db, subject, composerIDs); err == nil {
				t.Fatalf("expected propagated query error for %s", name)
			}
		})
	}
}

// A Swift subject runs queries no other language's does.
func TestSwiftUIRingPropagatesFaults(t *testing.T) {
	swift := func(t *testing.T) (*sql.DB, model.Symbol, []int64) {
		db, subject, composers := openRetentionFaultDB(t)
		for _, q := range []string{
			`UPDATE sense_files SET language = 'swift'`,
			// The subject adopts a protocol, so its implementers are looked up.
			`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence)
			 SELECT s.id, i.id, 'inherits', s.file_id, 1 FROM sense_symbols s, sense_symbols i
			 WHERE s.name = 'Widget' AND i.name = 'RareIface'`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		return db, subject, composers
	}
	for name, sub := range map[string]string{
		"nested types": `nested.parent_id`,
		"subclasses":   `e.kind = 'inherits' AND e.source_id IS NOT NULL`,
		"implementers": `COALESCE(s.id, 0)`,
		"views":        `s.name = 'body'`,
	} {
		t.Run(name, func(t *testing.T) {
			db, subject, composers := swift(t)
			armBlastQueryFault(sub)
			t.Cleanup(disarmBlastFaults)
			if err := runRetention(t, db, subject, composers); err == nil {
				t.Fatal("expected the query error")
			}
		})
	}
	t.Run("implementer rows", func(t *testing.T) {
		db, subject, composers := swift(t)
		armBlastRowsFault(`COALESCE(s.id, 0)`, blastRowsScan)
		t.Cleanup(disarmBlastFaults)
		if err := runRetention(t, db, subject, composers); err == nil {
			t.Fatal("expected the rows error")
		}
	})
	t.Run("holders", func(t *testing.T) {
		db, subject, _ := swift(t)
		armBlastQueryFault(`e.kind IN ('composes','includes')`)
		t.Cleanup(disarmBlastFaults)
		r := swiftUIRing{next: map[int64]int64{}}
		if _, err := r.modelsStoring(context.Background(), db, []int64{subject.ID}); err == nil {
			t.Error("models: expected the query error")
		}
		if err := r.loadViews(context.Background(), db, nil); err != nil {
			t.Errorf("no model, no query: %v", err)
		}
	})
	t.Run("links", func(t *testing.T) {
		db, subject, _ := swift(t)
		held := []holderPair{{source: subject.ID, target: subject.ID}}
		armBlastQueryFault(`MAX(confidence)`)
		t.Cleanup(disarmBlastFaults)
		r := swiftUIRing{}
		if err := r.loadLinks(context.Background(), db, held); err == nil {
			t.Error("expected the query error")
		}
		disarmBlastFaults()
		armBlastRowsFault(`MAX(confidence)`, blastRowsScan)
		if err := r.loadLinks(context.Background(), db, held); err == nil {
			t.Error("expected the rows error")
		}
	})
	t.Run("references", func(t *testing.T) {
		db, subject, _ := swift(t)
		armBlastQueryFault(`e.kind = 'calls'`)
		t.Cleanup(disarmBlastFaults)
		s := &bfsState{childSet: map[int64]struct{}{}}
		if got := s.swiftReferences(context.Background(), db, subject, []int64{subject.ID}, nil); got != nil {
			t.Errorf("a failed lookup marks nothing, got %v", got)
		}
	})
	t.Run("views through a model", func(t *testing.T) {
		for _, sub := range []string{`e.kind IN ('composes','includes')`, `MAX(confidence)`} {
			db, subject, _ := swift(t)
			armBlastQueryFault(sub)
			r := swiftUIRing{models: map[int64]struct{}{subject.ID: {}}}
			err := r.loadViews(context.Background(), db, nil)
			disarmBlastFaults()
			if err == nil {
				t.Errorf("%s: expected the query error", sub)
			}
		}
	})
	t.Run("models of a contract", func(t *testing.T) {
		db, subject, _ := swift(t)
		// Only the subject implements the protocol, so its holders are looked up.
		if _, err := db.Exec(`DELETE FROM sense_edges WHERE kind = 'inherits' AND source_id != ?`, subject.ID); err != nil {
			t.Fatal(err)
		}
		armBlastQueryFault(`e.kind IN ('composes','includes')`)
		t.Cleanup(disarmBlastFaults)
		r := swiftUIRing{next: map[int64]int64{}}
		if err := r.loadContracts(context.Background(), db, []int64{subject.ID}); err == nil {
			t.Error("expected the query error")
		}
	})
	t.Run("views among the holders", func(t *testing.T) {
		db, subject, _ := swift(t)
		armBlastQueryFault(`s.name = 'body'`)
		t.Cleanup(disarmBlastFaults)
		r := swiftUIRing{swift: true}
		if err := r.markViews(context.Background(), db, []int64{subject.ID}, nil); err == nil {
			t.Error("expected the query error")
		}
	})
	t.Run("ring", func(t *testing.T) {
		db, subject, _ := swift(t)
		armBlastQueryFault(`e.kind IN ('composes','includes')`)
		t.Cleanup(disarmBlastFaults)
		if _, err := loadSwiftUIRing(context.Background(), db, subject, []int64{subject.ID}, nil, nil); err == nil {
			t.Error("expected the query error")
		}
	})
	t.Run("behind a protocol", func(t *testing.T) {
		for _, sub := range []string{`kind = 'composes'`, `e.kind IN ('includes')`} {
			db, subject, _ := swift(t)
			armBlastQueryFault(sub)
			r := swiftUIRing{next: map[int64]int64{}}
			err := r.loadBehind(context.Background(), db, []int64{subject.ID})
			disarmBlastFaults()
			if err == nil {
				t.Errorf("%s: expected the query error", sub)
			}
		}
	})
	t.Run("protocols", func(t *testing.T) {
		db, subject, _ := swift(t)
		armBlastQueryFault(`s.kind = 'interface'`)
		t.Cleanup(disarmBlastFaults)
		if _, err := loadSwiftUIRing(context.Background(), db, subject, []int64{subject.ID}, nil, nil); err == nil {
			t.Error("expected the query error")
		}
	})
}

// TestRetentionPropagatesRowFaults drives the row-scan and rows.Err branches
// of the chunked query helpers.
func TestRetentionPropagatesRowFaults(t *testing.T) {
	cases := map[string]struct {
		sub  string
		kind blastRowsFaultMode
	}{
		"pair_scan":      {`e.kind IN ('composes','includes')`, blastRowsBadValue},
		"pair_iteration": {`e.kind IN ('composes','includes')`, blastRowsNext},
		"member_scan":    {`AND kind = 'method'`, blastRowsScan},
		"member_iter":    {`AND kind = 'method'`, blastRowsNext},
		"freq_scan":      {`GROUP BY name`, blastRowsScan},
		"freq_iter":      {`GROUP BY name`, blastRowsNext},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			db, subject, composerIDs := openRetentionFaultDB(t)
			armBlastRowsFault(c.sub, c.kind)
			t.Cleanup(disarmBlastFaults)
			if err := runRetention(t, db, subject, composerIDs); err == nil {
				t.Fatalf("expected propagated rows error for %s", name)
			}
		})
	}
}

// TestRetentionCancelledContext: a context cancelled between the level-1
// fetch and the fixpoint loop surfaces as the loop's cancellation error.
func TestRetentionCancelledContext(t *testing.T) {
	db, subject, composerIDs := openRetentionFaultDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	noSelf := func(model.Symbol) bool { return false }
	_, err := loadRetention(ctx, db, subject, []int64{subject.ID},
		composerIDs, map[int64]struct{}{}, map[int64]struct{}{}, noSelf, retentionPage{limit: 100})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
}

// TestEdgeTableGroupsPropagateFaults drives the three error wraps in
// loadEdgeTableGroups: the shared composer fetch, the composition group's
// hydration, and the retention closure.
func TestEdgeTableGroupsPropagateFaults(t *testing.T) {
	cases := map[string]string{
		"composer_fetch":      `kind = 'composes'`,
		"composition_hydrate": `docstring, complexity, snippet`,
		"retention":           `e.kind IN ('includes')`,
	}
	for name, sub := range cases {
		t.Run(name, func(t *testing.T) {
			db, subject, _ := openRetentionFaultDB(t)
			armBlastQueryFault(sub)
			t.Cleanup(disarmBlastFaults)
			s := &bfsState{childSet: map[int64]struct{}{}}
			noSelf := func(model.Symbol) bool { return false }
			_, _, err := s.loadEdgeTableGroups(context.Background(), db, subject,
				[]int64{subject.ID}, map[int64]struct{}{subject.ID: {}}, nil, nil, noSelf, Options{MaxResults: 100})
			if err == nil {
				t.Fatalf("expected propagated error for %s", name)
			}
		})
	}
}

// TestComputePropagatesEdgeTableGroupFault covers Compute's error return for
// the edge-table-group stage end to end.
func TestComputePropagatesEdgeTableGroupFault(t *testing.T) {
	db, subject, _ := openRetentionFaultDB(t)
	armBlastQueryFault(`kind = 'composes'`)
	t.Cleanup(disarmBlastFaults)
	if _, err := Compute(context.Background(), db, []int64{subject.ID}, Options{MaxHops: 1}); err == nil {
		t.Fatal("Compute: expected propagated edge-table-group error, got nil")
	}
}

// TestRetentionExcludedNamesPropagateFault: the purity refusal hydrates the
// refused satisfiers' names, and a failure there must surface rather than
// yield a ring whose disclosure silently lost its names.
func TestRetentionExcludedNamesPropagateFault(t *testing.T) {
	db, subject, composerIDs := openRetentionFaultDBSeeded(t, true)
	armBlastQueryFault(`docstring, complexity, snippet`)
	t.Cleanup(disarmBlastFaults)

	noSelf := func(model.Symbol) bool { return false }
	_, err := loadRetention(context.Background(), db, subject, []int64{subject.ID},
		composerIDs, map[int64]struct{}{}, map[int64]struct{}{}, noSelf, retentionPage{limit: 100})
	if err == nil {
		t.Fatal("expected the excluded-satisfier hydration fault to propagate")
	}
}

// TestRetentionFingerprintDegradesOnFault: the page fingerprint is
// best-effort. An unreadable index generation yields an EMPTY fingerprint,
// never a failed blast and never a fabricated stamp that would let two
// incomparable pages look unionable.
func TestRetentionFingerprintDegradesOnFault(t *testing.T) {
	db, subject, composerIDs := openRetentionFaultDB(t)
	armBlastQueryFault(`MAX(indexed_at)`)
	t.Cleanup(disarmBlastFaults)

	noSelf := func(model.Symbol) bool { return false }
	out, err := loadRetention(context.Background(), db, subject, []int64{subject.ID},
		composerIDs, map[int64]struct{}{}, map[int64]struct{}{}, noSelf, retentionPage{limit: 100})
	if err != nil {
		t.Fatalf("a fingerprint fault must not fail the blast: %v", err)
	}
	if out.fingerprint != "" {
		t.Errorf("fingerprint = %q, want empty when the generation is unreadable", out.fingerprint)
	}
	if len(out.holders) == 0 {
		t.Error("the ring itself must survive a fingerprint fault")
	}
}
