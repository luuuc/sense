package search_test

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/luuuc/sense/internal/embed"
	"github.com/luuuc/sense/internal/search"
)

// TestRetrievalRanks is the proof for a change to how texts are embedded: for
// each query of a fixed set it prints where the symbol that answers it ranks
// among all stored vectors, by exact cosine, with the query embedded as a search
// embeds it. Compare its output before and after the change.
//
// It runs only when SENSE_RETRIEVAL_INDEX names an index embedded by this build
// and SENSE_RETRIEVAL_QUERIES a JSON list of {"query", "target"}; see
// improvement-loop/bench/lib/embed_oracle.py.
func TestRetrievalRanks(t *testing.T) {
	index, queriesPath := os.Getenv("SENSE_RETRIEVAL_INDEX"), os.Getenv("SENSE_RETRIEVAL_QUERIES")
	if index == "" || queriesPath == "" {
		t.Skip("SENSE_RETRIEVAL_INDEX and SENSE_RETRIEVAL_QUERIES are not set")
	}
	var queries []struct{ Query, Target string }
	data, err := os.ReadFile(queriesPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &queries); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+index+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT s.qualified, e.vector FROM sense_embeddings e JOIN sense_symbols s ON s.id = e.symbol_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	var vectors [][]float32
	for rows.Next() {
		var name string
		var blob []byte
		if err := rows.Scan(&name, &blob); err != nil {
			t.Fatal(err)
		}
		vec := make([]float32, len(blob)/4)
		for i := range vec {
			vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
		}
		names, vectors = append(names, name), append(vectors, vec)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	model, err := embed.NewBundledEmbedder(0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = model.Close() }()

	dot := func(a, b []float32) (sum float64) {
		for i := range a {
			sum += float64(a[i]) * float64(b[i])
		}
		return sum
	}
	var top1, top10 int
	var reciprocal float64
	for _, q := range queries {
		vec, err := search.EmbedQuery(context.Background(), model, q.Query)
		if err != nil {
			t.Fatal(err)
		}
		// A name can be declared more than once: the best of them counts.
		best, found := math.Inf(-1), false
		for i, name := range names {
			if name == q.Target {
				best, found = max(best, dot(vec, vectors[i])), true
			}
		}
		if !found {
			t.Fatalf("%s has no stored vector", q.Target)
		}
		rank := 1
		for i, name := range names {
			if name != q.Target && dot(vec, vectors[i]) > best {
				rank++
			}
		}
		if rank == 1 {
			top1++
		}
		if rank <= 10 {
			top10++
		}
		reciprocal += 1 / float64(rank)
		t.Logf("rank %5d  cosine %.3f  %s  <-  %s", rank, best, q.Target, q.Query)
	}
	t.Logf("%d queries over %d vectors: first %d, in the first ten %d, mean reciprocal rank %.3f",
		len(queries), len(vectors), top1, top10, reciprocal/float64(len(queries)))
}
