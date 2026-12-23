package blast

import (
	"context"
	"slices"
	"testing"
)

// A path that never reaches the subject proves nothing.
func TestEndlessPathIsAGuess(t *testing.T) {
	r := swiftUIRing{
		next:  map[int64]int64{2: 3, 3: 2},
		links: map[holderPair]float64{{source: 1, target: 2}: 1, {source: 2, target: 3}: 1},
	}
	if !r.guessed(1, 2) {
		t.Error("an endless path was called certain")
	}
}

// Two declarations of the subject adopting one protocol name it once.
func TestSoleContractIsNamedOnce(t *testing.T) {
	db, subject, composers := openRetentionFaultDB(t)
	seeds := []int64{subject.ID, composers[0]}
	var contract int64
	if err := db.QueryRow(`SELECT id FROM sense_symbols WHERE name = 'RareIface'`).Scan(&contract); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM sense_edges WHERE kind = 'inherits'`); err != nil {
		t.Fatal(err)
	}
	for _, id := range seeds {
		if _, err := db.Exec(`INSERT INTO sense_edges (source_id, target_id, kind, file_id, confidence)
			SELECT id, ?, 'inherits', file_id, 1 FROM sense_symbols WHERE id = ?`, contract, id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := soleContracts(context.Background(), db, seeds)
	if err != nil || !slices.Equal(got, []int64{contract}) {
		t.Errorf("got %v, %v, want only %d", got, err, contract)
	}
}
