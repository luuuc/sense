package blast_test

// A SwiftUI view keeps a service alive through the model it observes. The
// view names the model and the model names the service, so a search for the
// service finds neither the view nor a reason to look at it.

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/model"
)

// addBodiedType writes a type with a member named `body`, in a file of its own.
func (f *fixtureDB) addBodiedType(t *testing.T, path, language, name string) int64 {
	t.Helper()
	fid, err := f.adapter.WriteFile(context.Background(), &model.File{
		Path: path, Language: language, Hash: path, Symbols: 1, IndexedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
	was := f.fileID
	f.fileID = fid
	defer func() { f.fileID = was }()
	id := f.addSymbol(t, name)
	f.addSymbolWith(t, "body", model.KindMethod, &id)
	return id
}

// inSwift makes the fixture's file a Swift one: the views are looked for only
// when the subject is Swift.
func inSwift(t *testing.T, f *fixtureDB) *fixtureDB {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE sense_files SET language = 'swift'`); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixtureDB) addView(t *testing.T, path, name string) int64 {
	t.Helper()
	return f.addBodiedType(t, path, "swift", name)
}

func TestViewIsRetainedThroughTheModelItHolds(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbolWith(t, "FeatureFlagger", model.KindInterface, nil)
	viewModel := fix.addSymbol(t, "SettingsModel")
	view := fix.addView(t, "SettingsView.swift", "SettingsView")
	fix.addEdge(t, viewModel, service, model.EdgeComposes, 0.9)
	fix.addEdge(t, view, viewModel, model.EdgeComposes, 0.9)

	res := computeRetention(t, fix, service)

	if len(res.RetainedViaInterfaces) != 1 || res.RetainedCount != 1 {
		t.Fatalf("want the view alone, got %d of %d", len(res.RetainedViaInterfaces), res.RetainedCount)
	}
	got := res.RetainedViaInterfaces[0]
	if got.Symbol.ID != view || got.Via.ID != viewModel || got.Carrier.ID != viewModel {
		t.Errorf("view %d via %d carrier %d, want %d via %d", got.Symbol.ID, got.Via.ID, got.Carrier.ID, view, viewModel)
	}
	if len(got.Chain) != 2 || got.Chain[0].ID != viewModel || got.Chain[1].ID != service {
		t.Errorf("chain = %+v, want the model then the service", got.Chain)
	}
}

func TestOnlyViewsOneModelAwayAreAdded(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbol(t, "Service")
	viewModel := fix.addSymbol(t, "Model")
	fix.addEdge(t, viewModel, service, model.EdgeComposes, 0.9)

	direct := fix.addView(t, "Direct.swift", "DirectView")
	fix.addEdge(t, direct, service, model.EdgeComposes, 0.9)
	fix.addEdge(t, direct, viewModel, model.EdgeComposes, 0.9)
	coordinator := fix.addSymbol(t, "Coordinator")
	fix.addEdge(t, coordinator, viewModel, model.EdgeComposes, 0.9)
	far := fix.addView(t, "Far.swift", "FarView")
	fix.addEdge(t, far, coordinator, model.EdgeComposes, 0.9)
	request := fix.addBodiedType(t, "request.go", "go", "Request")
	fix.addEdge(t, request, viewModel, model.EdgeComposes, 0.9)

	if got := computeRetention(t, fix, service).RetainedViaInterfaces; len(got) != 0 {
		t.Errorf("a direct holder, a class with no body, a view further out and a Go type are not added, got %+v", got)
	}
}

func TestViewsComeBeforeMayRetainHolders(t *testing.T) {
	fix, subject, carrier, _, holder := launderedFixture(t)
	inSwift(t, fix)
	view := fix.addView(t, "CarrierView.swift", "CarrierView")
	fix.addEdge(t, view, carrier, model.EdgeComposes, 0.9)

	got := computeRetention(t, fix, subject).RetainedViaInterfaces
	if len(got) != 2 || got[0].Symbol.ID != view || got[1].Symbol.ID != holder {
		t.Errorf("order = %+v, want the view then the may-retain holder", got)
	}
}

// An uncertain view is still a view: it comes after the certain ones and before
// the other uncertain holders, on every page. No other language is reordered.
func TestUncertainViewsComeBeforeOtherMayRetainHolders(t *testing.T) {
	for _, tc := range []struct {
		language string
		want     []string
	}{
		{"swift", []string{"SureView", "MaybeView", "Holder"}},
		{"go", []string{"Holder", "MaybeView"}},
	} {
		t.Run(tc.language, func(t *testing.T) {
			fix := newFixtureDB(t)
			service, carrier := fix.addSymbol(t, "Service"), fix.addSymbol(t, "Carrier")
			contract := fix.addSymbolWith(t, "Contract", model.KindInterface, nil)
			fix.addEdge(t, carrier, service, model.EdgeComposes, 0.9)
			fix.addEdge(t, carrier, contract, model.EdgeInherits, 0.9)
			fix.addEdge(t, fix.addSymbol(t, "Holder"), contract, model.EdgeComposes, 0.9)
			fix.addEdge(t, fix.addView(t, "Maybe.swift", "MaybeView"), contract, model.EdgeComposes, 0.9)
			fix.addEdge(t, fix.addView(t, "Sure.swift", "SureView"), carrier, model.EdgeComposes, 0.9)
			if _, err := fix.db.Exec(`UPDATE sense_files SET language = ? WHERE id = ?`, tc.language, fix.fileID); err != nil {
				t.Fatal(err)
			}

			var got []string
			for offset := range tc.want {
				res, err := blast.Compute(context.Background(), fix.db, []int64{service},
					blast.Options{MaxResults: 1, RetainedOffset: offset})
				if err != nil {
					t.Fatal(err)
				}
				if res.RetainedCount != len(tc.want) {
					t.Fatalf("count = %d, want %d", res.RetainedCount, len(tc.want))
				}
				for _, h := range res.RetainedViaInterfaces {
					got = append(got, h.Symbol.Name)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestViewPagesFollowOneOrder(t *testing.T) {
	fix, subject, carrier, _, holder := launderedFixture(t)
	inSwift(t, fix)
	view := fix.addView(t, "CarrierView.swift", "CarrierView")
	fix.addEdge(t, view, carrier, model.EdgeComposes, 0.9)

	var seen []int64
	for offset := range 2 {
		res, err := blast.Compute(context.Background(), fix.db, []int64{subject},
			blast.Options{MaxResults: 1, RetainedOffset: offset})
		if err != nil {
			t.Fatal(err)
		}
		if res.RetainedCount != 2 || len(res.RetainedViaInterfaces) != 1 {
			t.Fatalf("offset %d: %d of %d rows", offset, len(res.RetainedViaInterfaces), res.RetainedCount)
		}
		seen = append(seen, res.RetainedViaInterfaces[0].Symbol.ID)
	}
	if seen[0] != view || seen[1] != holder {
		t.Errorf("pages = %v, want %d then %d", seen, view, holder)
	}
}

// rows lists a ring as "view via model" lines, ordered.
func rows(t *testing.T, fix *fixtureDB, subject int64) []string {
	t.Helper()
	var out []string
	for _, h := range computeRetention(t, fix, subject).RetainedViaInterfaces {
		out = append(out, h.Symbol.Name+" via "+h.Via.Name)
	}
	slices.Sort(out)
	return out
}

// A model stores a service without a field of its own when a struct nested in
// it does (`Dependencies`), or a superclass does.
func TestModelStoresAServiceThroughItsParts(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbol(t, "Storage")
	hold := func(holder, held int64) { fix.addEdge(t, holder, held, model.EdgeComposes, 0.9) }

	toggle := fix.addSymbol(t, "ToggleModel")
	dependencies := fix.addSymbolWith(t, "Dependencies", model.KindClass, &toggle)
	hold(dependencies, service)
	hold(toggle, dependencies)
	hold(fix.addView(t, "ToggleRow.swift", "ToggleRow"), toggle)

	base := fix.addSymbol(t, "BaseModel")
	hold(base, service)
	middle, leaf := fix.addSymbol(t, "MiddleModel"), fix.addSymbol(t, "LeafModel")
	fix.addEdge(t, middle, base, model.EdgeInherits, 0.9)
	fix.addEdge(t, leaf, middle, model.EdgeInherits, 0.9)
	hold(fix.addView(t, "LeafView.swift", "LeafView"), leaf)

	// Holding a model that holds another model is one too far.
	outer := fix.addSymbol(t, "OuterModel")
	hold(outer, base)
	hold(fix.addView(t, "OuterView.swift", "OuterView"), outer)

	want := []string{"LeafView via LeafModel", "ToggleRow via ToggleModel"}
	if got := rows(t, fix, service); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A view generic over its model's protocol names no class. The model that
// adopts the protocol inherits its storage, so nothing but that chain finds
// the view. It may hold another model, so the row stays a may-retain one.
func TestViewTypedByAModelsProtocolMayRetain(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbol(t, "Storage")
	base, form := fix.addSymbol(t, "BaseModel"), fix.addSymbol(t, "FormModel")
	contract := fix.addSymbolWith(t, "FormModelProtocol", model.KindInterface, nil)
	fix.addEdge(t, base, service, model.EdgeComposes, 0.9)
	fix.addEdge(t, form, base, model.EdgeInherits, 0.9)
	fix.addEdge(t, form, contract, model.EdgeInherits, 0.9)
	fix.addEdge(t, fix.addView(t, "Form.swift", "Form"), contract, model.EdgeComposes, 0.9)

	if got := rows(t, fix, service); !slices.Equal(got, []string{"Form via FormModelProtocol"}) {
		t.Errorf("got %q", got)
	}
}

// Apps type their fields as a protocol so tests can pass a double. Asked about
// the one class behind it, the ring lists what holds the protocol. A second
// implementer, or a type from outside the repo, makes that a guess.
func TestOnlyImplementationIsHeldThroughItsProtocol(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other func(fix *fixtureDB, contract int64)
		want  bool
	}{
		{"alone", func(*fixtureDB, int64) {}, true},
		{"beside a mock", func(fix *fixtureDB, contract int64) {
			fix.addEdge(t, fix.addSymbol(t, "MockBookmarks"), contract, model.EdgeInherits, 0.9)
		}, true},
		{"beside another", func(fix *fixtureDB, contract int64) {
			fix.addEdge(t, fix.addSymbol(t, "RemoteBookmarks"), contract, model.EdgeInherits, 0.9)
		}, false},
		{"beside an outside type", func(fix *fixtureDB, contract int64) {
			if _, err := fix.adapter.WriteEdge(context.Background(), &model.Edge{
				TargetID: contract, Kind: model.EdgeInherits, FileID: fix.fileID, Confidence: 1,
			}); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := inSwift(t, newFixtureDB(t))
			service := fix.addSymbol(t, "LocalBookmarks")
			contract := fix.addSymbolWith(t, "Bookmarks", model.KindInterface, nil)
			viewModel := fix.addSymbol(t, "ListModel")
			fix.addEdge(t, service, contract, model.EdgeInherits, 0.9)
			fix.addEdge(t, viewModel, contract, model.EdgeComposes, 0.9)
			fix.addEdge(t, fix.addView(t, "List.swift", "ListView"), viewModel, model.EdgeComposes, 0.9)
			tc.other(fix, contract)

			got := slices.Contains(rows(t, fix, service), "ListView via ListModel")
			if got != tc.want {
				t.Errorf("view listed = %v, want %v", got, tc.want)
			}
		})
	}
}

// Another language keeps the ring it had, whatever its types are called.
func TestNoViewsForASubjectOfAnotherLanguage(t *testing.T) {
	fix := newFixtureDB(t)
	service, viewModel := fix.addSymbol(t, "Service"), fix.addSymbol(t, "Model")
	fix.addEdge(t, viewModel, service, model.EdgeComposes, 0.9)
	fix.addEdge(t, fix.addView(t, "View.swift", "View"), viewModel, model.EdgeComposes, 0.9)
	if got := rows(t, fix, service); len(got) != 0 {
		t.Errorf("got %q for a Go subject", got)
	}
}

// What the protocol's holders are hidden behind counts for the class too: a
// field typed as Importing keeps the bookmarks alive through its importer.
func TestOnlyImplementationIsHeldBehindItsProtocolsHolders(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service, importer, holder := fix.addSymbol(t, "LocalBookmarks"), fix.addSymbol(t, "Importer"), fix.addSymbol(t, "ImportQueue")
	contract := fix.addSymbolWith(t, "Bookmarks", model.KindInterface, nil)
	importing := fix.addSymbolWith(t, "Importing", model.KindInterface, nil)
	fix.addEdge(t, service, contract, model.EdgeInherits, 0.9)
	fix.addEdge(t, importer, contract, model.EdgeComposes, 0.9)
	fix.addEdge(t, importer, importing, model.EdgeInherits, 0.9)
	fix.addEdge(t, holder, importing, model.EdgeComposes, 0.9)

	want := []string{"ImportQueue via Importing", "Importer via Bookmarks"}
	if got := rows(t, fix, service); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A view often holds several models. The one shown is the one that stores the
// class itself, before one that stores its protocol, whichever was indexed
// first; between equals, the first.
func TestViewShowsTheModelNearestTheService(t *testing.T) {
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbol(t, "LocalBookmarks")
	contract := fix.addSymbolWith(t, "Bookmarks", model.KindInterface, nil)
	loose := fix.addSymbol(t, "ProtocolModel")
	first, second := fix.addSymbol(t, "FirstModel"), fix.addSymbol(t, "SecondModel")
	view := fix.addView(t, "List.swift", "ListView")
	fix.addEdge(t, service, contract, model.EdgeInherits, 0.9)
	fix.addEdge(t, loose, contract, model.EdgeComposes, 0.9)
	for _, m := range []int64{first, second} {
		fix.addEdge(t, m, service, model.EdgeComposes, 0.9)
	}
	for _, m := range []int64{second, loose, first} {
		fix.addEdge(t, view, m, model.EdgeComposes, 0.9)
	}
	if got := rows(t, fix, service); !slices.Contains(got, "ListView via FirstModel") {
		t.Errorf("got %q", got)
	}
}

// Two types of one name leave the index to pick the nearer, at 0.8. A row
// with such a link anywhere on its path is listed after the certain ones, and
// a view that also holds a certain model is shown through that one.
func TestViewBehindAGuessedLinkIsNotCertain(t *testing.T) {
	const guessed = 0.8
	fix := inSwift(t, newFixtureDB(t))
	service := fix.addSymbol(t, "Storage")
	unsure, sure := fix.addSymbol(t, "UnsureModel"), fix.addSymbol(t, "SureModel")
	fix.addEdge(t, unsure, service, model.EdgeComposes, guessed)
	fix.addEdge(t, sure, service, model.EdgeComposes, 1)
	hold := func(name string, conf float64, models ...int64) {
		view := fix.addView(t, name+".swift", name)
		for _, m := range models {
			fix.addEdge(t, view, m, model.EdgeComposes, conf)
		}
	}
	hold("FarGuess", 1, unsure)
	hold("NearGuess", guessed, sure)
	hold("Both", 1, unsure, sure)

	got := map[string]bool{}
	var order []string
	for _, h := range computeRetention(t, fix, service).RetainedViaInterfaces {
		got[h.Symbol.Name+" via "+h.Via.Name] = h.ThroughModel()
		order = append(order, h.Symbol.Name)
	}
	want := map[string]bool{"Both via SureModel": true, "FarGuess via UnsureModel": false, "NearGuess via SureModel": false}
	if !maps.Equal(got, want) {
		t.Errorf("certain = %v, want %v", got, want)
	}
	if len(order) == 0 || order[0] != "Both" {
		t.Errorf("order = %q, want the certain row first", order)
	}
}
