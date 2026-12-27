// What a Swift subject adds to the retention closure. A SwiftUI view rarely
// names the service it keeps alive: it holds a model, and the model stores the
// service. The view names the model, the model names the service, and a search
// for the service finds neither the view nor a reason to look at it.
//
// Every query here runs for a Swift subject only (see loadSwiftUIRing), so no
// other language's ring can change.

package blast

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/luuuc/sense/internal/model"
)

// swiftUIRing is the views that hold the subject through one model, and how.
type swiftUIRing struct {
	// swift is false for a subject of any other language, whose ring stays as
	// it is.
	swift bool
	// models store the subject. contracts store a protocol only the subject
	// implements, so a value of that protocol is the subject.
	models, contracts map[int64]struct{}
	// behind is everything that carries the subject as one of those protocols.
	behind map[int64]struct{}
	// next is the hop from each model toward the subject.
	next map[int64]int64
	// views maps each view to the model it holds.
	views map[int64]int64
	// links is how surely the index bound each hop between two of these types.
	links map[holderPair]float64
}

// guessedLink is the confidence of an edge bound to the nearest of several
// types of one name. A row with such a link, or a weaker one, is no certainty.
const guessedLink = 0.8

// loadSwiftUIRing finds the views one model away from the subject. It stops
// at the first model: a view further out holds a coordinator that holds a
// model, and following those lists most of an app for any service.
func loadSwiftUIRing(ctx context.Context, db *sql.DB, subject model.Symbol, seedIDs, directComposerIDs []int64, excludeGrouped map[int64]struct{}) (swiftUIRing, error) {
	r := swiftUIRing{next: map[int64]int64{}, views: map[int64]int64{}}
	if !inLanguage(ctx, db, subject, "swift") {
		return r, nil // best-effort, like the other advisory lookups
	}
	r.swift = true
	var err error
	if r.models, err = r.modelsStoring(ctx, db, seedIDs); err != nil {
		return r, fmt.Errorf("blast: models: %w", err)
	}
	if err := r.loadContracts(ctx, db, seedIDs); err != nil {
		return r, fmt.Errorf("blast: contracts: %w", err)
	}
	grouped := make(map[int64]struct{}, len(excludeGrouped)+len(directComposerIDs)+len(seedIDs))
	maps.Copy(grouped, excludeGrouped)
	for _, id := range append(slices.Clone(directComposerIDs), seedIDs...) {
		grouped[id] = struct{}{}
	}
	if err := r.loadViews(ctx, db, grouped); err != nil {
		return r, fmt.Errorf("blast: views through a model: %w", err)
	}
	return r, nil
}

// loadContracts finds what holds the subject through a protocol it alone
// implements.
func (r *swiftUIRing) loadContracts(ctx context.Context, db *sql.DB, seedIDs []int64) error {
	contracts, err := soleContracts(ctx, db, seedIDs)
	if err != nil {
		return err
	}
	for _, c := range contracts {
		r.next[c] = seedIDs[0]
	}
	if r.contracts, err = r.modelsStoring(ctx, db, contracts); err != nil {
		return err
	}
	return r.loadBehind(ctx, db, contracts)
}

// loadBehind follows the holders of the subject's own protocols as the closure
// follows its direct ones, so that asking about the class finds what asking
// about the protocol does.
func (r *swiftUIRing) loadBehind(ctx context.Context, db *sql.DB, contracts []int64) error {
	if len(contracts) == 0 {
		return nil
	}
	holders, err := inboundComposers(ctx, db, contracts)
	if err != nil {
		return err
	}
	carriers, hops, _, err := carrierClosure(ctx, db, contracts, holders)
	if err != nil {
		return err
	}
	for _, c := range contracts {
		delete(carriers, c) // a protocol satisfies nothing; its holders do
	}
	r.behind = carriers
	for from, to := range hops {
		if _, known := r.next[from]; !known {
			r.next[from] = to
		}
	}
	return nil
}

// modelsStoring returns the types that store one of services: in a field of
// their own, in a field of a type nested in them (`struct Dependencies`), or
// in a field they inherit from a superclass.
func (r *swiftUIRing) modelsStoring(ctx context.Context, db *sql.DB, services []int64) (map[int64]struct{}, error) {
	found := map[int64]struct{}{}
	add := func(pairs []holderPair) (added []int64) {
		slices.SortFunc(pairs, func(a, b holderPair) int { return int(a.target - b.target) })
		for _, p := range pairs {
			if _, known := r.next[p.source]; known || slices.Contains(services, p.source) {
				continue
			}
			r.next[p.source], found[p.source] = p.target, struct{}{}
			added = append(added, p.source)
		}
		return added
	}
	direct, err := inboundHolderPairs(ctx, db, services, false)
	if err != nil {
		return nil, err
	}
	enclosing, err := queryHolderPairs(ctx, db, add(direct), func(placeholders string) string {
		return `SELECT DISTINCT e.source_id, e.target_id FROM sense_edges e
		        JOIN sense_symbols nested ON nested.id = e.target_id
		        WHERE e.target_id IN (` + placeholders + `)
		          AND e.kind = 'composes' AND e.source_id = nested.parent_id`
	})
	if err != nil {
		return nil, err
	}
	add(enclosing)
	for level := sortedIDSet(found); len(level) > 0; {
		subclasses, err := queryHolderPairs(ctx, db, level, func(placeholders string) string {
			return `SELECT DISTINCT e.source_id, e.target_id FROM sense_edges e
			        WHERE e.target_id IN (` + placeholders + `)
			          AND e.kind = 'inherits' AND e.source_id IS NOT NULL`
		})
		if err != nil {
			return nil, err
		}
		level = add(subclasses)
	}
	return found, nil
}

// soleContracts returns the protocols the subject alone implements. An app
// types its fields as the protocol so that a test can pass a double, and
// production code only ever puts the one class there. An implementer with no
// symbol is a type from outside the repo, and counts.
func soleContracts(ctx context.Context, db *sql.DB, seedIDs []int64) ([]int64, error) {
	adopted, err := forwardInterfacePairs(ctx, db, seedIDs)
	if err != nil {
		return nil, err
	}
	var sole []int64
	for _, p := range adopted {
		if slices.Contains(sole, p.target) {
			continue
		}
		shared, err := hasOtherImplementer(ctx, db, p.target, seedIDs)
		if err != nil {
			return nil, err
		}
		if !shared {
			sole = append(sole, p.target)
		}
	}
	slices.Sort(sole)
	return sole, nil
}

func hasOtherImplementer(ctx context.Context, db *sql.DB, contract int64, seedIDs []int64) (bool, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT COALESCE(s.id, 0), COALESCE(s.name, ''), f.path FROM sense_edges e
		LEFT JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_files f ON f.id = COALESCE(s.file_id, e.file_id)
		WHERE e.target_id = ? AND e.kind = 'inherits'`, contract)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var name, path string
		if err := rows.Scan(&id, &name, &path); err != nil {
			return false, err
		}
		if !slices.Contains(seedIDs, id) && !isTestPath(path) && !isTestDouble(name) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// isTestDouble reports whether a type is named as a stand-in. Swift keeps
// these beside production code, compiled out of the release build, so their
// path does not tell.
func isTestDouble(name string) bool {
	for _, word := range []string{"Mock", "Stub", "Fake", "Spy", "Dummy", "Preview"} {
		if strings.HasPrefix(name, word) || strings.HasSuffix(name, word) {
			return true
		}
	}
	return false
}

// loadViews records the SwiftUI views that hold a model: types with a `body`,
// not already listed as holding the subject itself.
func (r *swiftUIRing) loadViews(ctx context.Context, db *sql.DB, grouped map[int64]struct{}) error {
	held, err := inboundHolderPairs(ctx, db, append(sortedIDSet(r.models), sortedIDSet(r.contracts)...), false)
	if err != nil {
		return err
	}
	if err := r.loadLinks(ctx, db, held); err != nil {
		return err
	}
	model := map[int64]int64{}
	for _, p := range held {
		if _, skip := grouped[p.source]; skip {
			continue
		}
		if cur, ok := model[p.source]; !ok || r.nearer(p.source, p.target, cur) {
			model[p.source] = p.target
		}
	}
	return queryIDStringRows(ctx, db, slices.Sorted(maps.Keys(model)), viewsQuery, func(id int64, _ string) {
		r.views[id] = model[id]
	})
}

func viewsQuery(placeholders string) string {
	return `SELECT DISTINCT s.parent_id, s.name FROM sense_symbols s
	        JOIN sense_files f ON f.id = s.file_id
	        WHERE s.parent_id IN (` + placeholders + `)
	          AND s.name = '` + model.SwiftUIViewBody + `' AND f.language = 'swift'`
}

// loadLinks reads the confidence of every hop from a view in held to the
// subject. A hop onto a protocol follows its conformance backwards.
func (r *swiftUIRing) loadLinks(ctx context.Context, db *sql.DB, held []holderPair) error {
	sources := map[int64]struct{}{}
	for _, p := range held {
		sources[p.source] = struct{}{}
	}
	for from, to := range r.next {
		sources[from], sources[to] = struct{}{}, struct{}{}
	}
	r.links = map[holderPair]float64{}
	ids := sortedIDSet(sources)
	const chunk = 500
	for batch := range slices.Chunk(ids, chunk) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := db.QueryContext(ctx, `SELECT source_id, target_id, MAX(confidence) FROM sense_edges
			WHERE source_id IN (?`+strings.Repeat(",?", len(batch)-1)+`)
			  AND kind IN ('composes', 'includes', 'inherits') GROUP BY source_id, target_id`, args...)
		if err != nil {
			return err
		}
		if err := r.scanLinks(rows); err != nil {
			return err
		}
	}
	return nil
}

func (r *swiftUIRing) scanLinks(rows *sql.Rows) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p holderPair
		var confidence float64
		if err := rows.Scan(&p.source, &p.target, &confidence); err != nil {
			return err
		}
		r.links[p] = confidence
	}
	return rows.Err()
}

// guessed reports whether a link on the way from view through model to the
// subject could be another type of the same name.
func (r *swiftUIRing) guessed(view, model int64) bool {
	from, to := view, model
	for range retentionMaxLevels + 2 {
		if max(r.links[holderPair{source: from, target: to}], r.links[holderPair{source: to, target: from}]) <= guessedLink {
			return true
		}
		next, more := r.next[to]
		if !more {
			return false
		}
		from, to = to, next
	}
	return true // no end in sight: nothing to be certain of
}

// nearer reports whether model a is the better one to show for view than b: a
// certain one before a guess, one that stores the subject before one that
// stores its protocol, then the lowest ID.
func (r *swiftUIRing) nearer(view, a, b int64) bool {
	if ga, gb := r.guessed(view, a), r.guessed(view, b); ga != gb {
		return gb
	}
	_, aStores := r.models[a]
	_, bStores := r.models[b]
	if aStores != bStores {
		return aStores
	}
	return a < b
}

// withModels returns the carriers with the models added, and what is behind
// the subject's own protocols, so that a holder typed by a protocol one of them
// adopts is found. A carrier set of another language comes back as it is.
func (r *swiftUIRing) withModels(carriers map[int64]struct{}) map[int64]struct{} {
	if len(r.models)+len(r.behind) == 0 {
		return carriers
	}
	out := maps.Clone(carriers)
	maps.Copy(out, r.models)
	maps.Copy(out, r.behind)
	return out
}

// withHops returns the containment tree with the models' hops added.
func (r *swiftUIRing) withHops(parents map[int64]int64) map[int64]int64 {
	if len(r.next) == 0 {
		return parents
	}
	out := maps.Clone(r.next)
	maps.Copy(out, parents)
	return out
}

// addViews adds the views to the holders kept. One already kept as a
// may-retain holder is certain after all.
func (r *swiftUIRing) addViews(kept []int64, routes map[int64]retainedRoute) ([]int64, map[int64]retainedRoute) {
	if len(r.views) == 0 {
		return kept, routes
	}
	if routes == nil {
		routes = make(map[int64]retainedRoute, len(r.views))
	}
	for _, view := range slices.Sorted(maps.Keys(r.views)) {
		if !slices.Contains(kept, view) {
			kept = append(kept, view)
		}
		routes[view] = retainedRoute{via: r.views[view], carrier: r.views[view], guess: r.guessed(view, r.views[view])}
	}
	return kept, routes
}

// markViews marks which of the holders kept are SwiftUI views, so that the
// uncertain ones are listed before the other uncertain holders.
func (r *swiftUIRing) markViews(ctx context.Context, db *sql.DB, kept []int64, routes map[int64]retainedRoute) error {
	if !r.swift {
		return nil
	}
	err := queryIDStringRows(ctx, db, kept, viewsQuery, func(id int64, _ string) {
		route := routes[id]
		route.view = true
		routes[id] = route
	})
	if err != nil {
		return fmt.Errorf("blast: views among the holders: %w", err)
	}
	return nil
}
