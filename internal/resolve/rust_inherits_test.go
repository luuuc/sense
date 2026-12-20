package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// Rust implements traits and nothing else. `impl std::error::Error for X`
// reaches the resolver as "Error"; the repo's own `enum Error` is not what it
// names, so the edge is dropped. A repo trait of the name still binds.
func TestRustInheritsBindsOnlyATrait(t *testing.T) {
	rs := func(id, file int64, q, p string, k model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: q, FileID: file, Path: p, Language: "rust", Kind: k}
	}
	ix := resolve.NewIndex([]model.SymbolRef{
		rs(1, 1, "AppError", "src/http_error.rs", model.KindClass),
		rs(2, 2, "Error", "src/error.rs", model.KindClass),
		rs(3, 3, "MediaProvider", "src/traits.rs", model.KindInterface),
	})
	req := func(target string) resolve.Request {
		return resolve.Request{Target: target, Kind: model.EdgeInherits, SourceFileID: 1,
			SourceQualified: "AppError", BaseConfidence: extract.ConfidenceStatic}
	}
	if r, ok := ix.Resolve(req("Error")); ok {
		t.Errorf("impl Error bound the enum Error: %+v", r)
	}
	if r, ok := ix.Resolve(req("MediaProvider")); !ok || r.SymbolID != 3 {
		t.Errorf("impl MediaProvider: got (%+v, %v), want the trait", r, ok)
	}
}

// Nothing outside Rust can extend a Rust type. windmill's TypeScript client
// writes `class ApiError extends Error` (the JS builtin), and the backend's
// Rust `struct Error` was the only indexed "Error", so the edge bound across
// languages. A TypeScript class of the name still binds.
func TestInheritsNeverCrossesIntoRust(t *testing.T) {
	ix := resolve.NewIndex([]model.SymbolRef{
		{ID: 1, Qualified: "ApiError", FileID: 1, Path: "client/src/core/ApiError.ts", Language: "typescript", Kind: model.KindClass},
		{ID: 2, Qualified: "Error", FileID: 2, Path: "backend/client/src/lib.rs", Language: "rust", Kind: model.KindClass},
		{ID: 3, Qualified: "BaseError", FileID: 3, Path: "client/src/core/BaseError.ts", Language: "typescript", Kind: model.KindClass},
	})
	req := func(target string) resolve.Request {
		return resolve.Request{Target: target, Kind: model.EdgeInherits, SourceFileID: 1,
			SourceQualified: "ApiError", BaseConfidence: extract.ConfidenceStatic}
	}
	if r, ok := ix.Resolve(req("Error")); ok {
		t.Errorf("TypeScript extends Error bound the Rust struct Error: %+v", r)
	}
	if r, ok := ix.Resolve(req("BaseError")); !ok || r.SymbolID != 3 {
		t.Errorf("extends BaseError: got (%+v, %v), want the TypeScript class", r, ok)
	}
}
