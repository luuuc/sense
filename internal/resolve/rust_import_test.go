package resolve_test

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/resolve"
)

// A two-crate workspace: app (src/lib.rs root) and core_lib. Two functions
// named make_user and two RoomService types live in different modules, so a
// name-keyed lookup can only pick; the use path says which one.
func rustWorkspaceRefs() []model.SymbolRef {
	rs := func(id, file int64, q, path string, k model.SymbolKind) model.SymbolRef {
		return model.SymbolRef{ID: id, Qualified: q, FileID: file, Path: path, Language: "rust", Kind: k}
	}
	return []model.SymbolRef{
		rs(1, 1, "run", "app/src/lib.rs", model.KindFunction),
		rs(2, 1, "helpers", "app/src/lib.rs", model.KindModule),
		rs(3, 1, "helpers::inline_fn", "app/src/lib.rs", model.KindFunction),
		rs(10, 2, "make_user", "app/src/fixtures.rs", model.KindFunction),
		rs(11, 3, "make_user", "app/src/tests/support.rs", model.KindFunction),
		rs(20, 4, "RoomService", "app/src/service/mod.rs", model.KindClass),
		rs(21, 4, "RoomService::create", "app/src/service/mod.rs", model.KindMethod),
		rs(22, 5, "RoomService", "core_lib/src/room.rs", model.KindClass),
		rs(23, 5, "RoomService::create", "core_lib/src/room.rs", model.KindMethod),
		rs(30, 6, "handle", "app/src/api/handlers.rs", model.KindFunction),
		rs(31, 7, "connect", "app/src/api/db.rs", model.KindFunction),
		rs(40, 8, "spawn", "app/src/runtime.rs", model.KindFunction),
		rs(50, 9, "Reexported", "app/src/models/user.rs", model.KindClass),
		rs(60, 10, "it_works", "app/tests/it.rs", model.KindFunction),
		rs(61, 10, "support", "app/tests/it.rs", model.KindModule),
		rs(62, 11, "broadcast", "app/tests/support/mod.rs", model.KindFunction),
		rs(70, 12, "Error", "app/src/error.rs", model.KindClass),
		rs(71, 12, "Error::denied", "app/src/error.rs", model.KindMethod),
		rs(80, 13, "watch", "app/src/http/room/playback.rs", model.KindFunction),
		rs(81, 14, "watch", "app/src/grpc/streaming.rs", model.KindFunction),
		rs(82, 15, "routes", "app/src/http/mod.rs", model.KindFunction),
		rs(83, 16, "join", "app/src/http/room/members.rs", model.KindFunction),
		rs(84, 17, "join", "app/src/http/room/legacy.rs", model.KindFunction),
		rs(85, 18, "room_root", "app/src/http/room/mod.rs", model.KindFunction),
	}
}

func rustWorkspace() *resolve.Index {
	return resolve.NewIndex(rustWorkspaceRefs()).WithRustCrates([]resolve.RustCrate{
		{Name: "app", Dir: "app"},
		{Name: "core_lib", Dir: "core_lib"},
	}, map[string]bool{"tokio": true, "thiserror": true})
}

func importReq(from int64, path, target string) resolve.Request {
	return resolve.Request{
		Target: target, Kind: model.EdgeCalls, SourceFileID: from,
		BaseConfidence: extract.ConfidenceStatic, TargetImportPath: path,
	}
}

func TestRustUsePathBindsInTheDefiningModule(t *testing.T) {
	ix := rustWorkspace()
	cases := []struct {
		name         string
		from         int64
		path, target string
		want         int64
	}{
		{"crate path to a module file", 1, "crate::fixtures::make_user", "make_user", 10},
		{"mod.rs module", 6, "crate::service::RoomService::create", "RoomService::create", 21},
		{"workspace crate by name", 1, "core_lib::room::RoomService::create", "RoomService::create", 23},
		{"super from a nested module", 6, "super::db::connect", "db::connect", 31},
		{"self-relative sibling module", 1, "fixtures::make_user", "make_user", 10},
		{"inline module of the source file", 1, "helpers::inline_fn", "inline_fn", 3},
	}
	for _, c := range cases {
		r, ok := ix.Resolve(importReq(c.from, c.path, c.target))
		if !ok || r.SymbolID != c.want {
			t.Errorf("%s: got (%+v, %v), want id %d", c.name, r, ok, c.want)
			continue
		}
		if r.Confidence != extract.ConfidenceStatic {
			t.Errorf("%s: confidence %v, want %v", c.name, r.Confidence, extract.ConfidenceStatic)
		}
	}
}

// A path into a crate the workspace does not contain names code outside the
// repo: it must not land on a same-named repo function (runtime.rs's spawn).
func TestRustExternalUsePathIsDropped(t *testing.T) {
	for _, path := range []string{"tokio::spawn", "std::thread::spawn"} {
		r, ok := rustWorkspace().Resolve(importReq(1, path, "spawn"))
		if ok || !r.External {
			t.Errorf("%s: got (%+v, %v), want an external drop", path, r, ok)
		}
	}
}

// A module that does not define the name (a `pub use` re-export, an impl in
// another file) declines, and the request resolves as it did before the lane.
func TestRustUsePathMissFallsBack(t *testing.T) {
	without := resolve.NewIndex(rustWorkspaceRefs())
	for _, path := range []string{"crate::models::Reexported", "crate::nowhere::Reexported"} {
		got, gotOK := rustWorkspace().Resolve(importReq(1, path, "Reexported"))
		want, wantOK := without.Resolve(importReq(1, "", "Reexported"))
		if got != want || gotOK != wantOK {
			t.Errorf("%s: got (%+v, %v), want the legacy (%+v, %v)", path, got, gotOK, want, wantOK)
		}
	}
}

// With no crate table (no Cargo.toml) the lane never claims an edge.
func TestRustUsePathWithoutCratesIsInert(t *testing.T) {
	ix := resolve.NewIndex(rustWorkspaceRefs())
	got, gotOK := ix.Resolve(importReq(1, "tokio::spawn", "spawn"))
	want, wantOK := ix.Resolve(importReq(1, "", "spawn"))
	if got != want || gotOK != wantOK {
		t.Errorf("got (%+v, %v), want legacy (%+v, %v)", got, gotOK, want, wantOK)
	}
}

// An integration test (tests/it.rs) is its own crate root: it reaches the
// library by the crate's name, and a crate:: path from it is not the library's,
// so the lane leaves it to the legacy lanes instead of calling it external.
func TestRustUsePathFromOutsideSrc(t *testing.T) {
	ix := rustWorkspace()
	if r, ok := ix.Resolve(importReq(10, "app::fixtures::make_user", "make_user")); !ok || r.SymbolID != 10 {
		t.Errorf("crate-name path from tests/: got (%+v, %v), want id 10", r, ok)
	}
	got, gotOK := ix.Resolve(importReq(10, "crate::helper", "helper"))
	if got.External {
		t.Errorf("crate:: from tests/ was dropped as external: %+v %v", got, gotOK)
	}
	// `mod support;` in tests/it.rs, then `use support::broadcast`.
	if r, ok := ix.Resolve(importReq(10, "support::broadcast", "broadcast")); !ok || r.SymbolID != 62 {
		t.Errorf("tests/ local module: got (%+v, %v), want id 62 via the legacy lanes", r, ok)
	}
}

// `use thiserror::Error;` imports a derive macro, and the file's own
// `enum Error` lives in the type namespace beside it: a call on Error is the
// local type's, never the external path's.
func TestRustLocalDefinitionWinsOverItsImport(t *testing.T) {
	r, ok := rustWorkspace().Resolve(importReq(12, "thiserror::Error::denied", "Error::denied"))
	if !ok || r.SymbolID != 71 {
		t.Errorf("got (%+v, %v), want the local Error::denied (71)", r, ok)
	}
}

// A head no Cargo.toml declares as an outside dependency is not proof of
// anything (a `[lib] name` or a renamed path dependency the table missed), so
// the lane declines and the legacy lanes bind it, as they did before.
func TestRustUndeclaredHeadIsNotExternal(t *testing.T) {
	ix := rustWorkspace()
	got, gotOK := ix.Resolve(importReq(1, "engine::runtime::spawn", "spawn"))
	want, wantOK := resolve.NewIndex(rustWorkspaceRefs()).Resolve(importReq(1, "", "spawn"))
	if got != want || gotOK != wantOK {
		t.Errorf("got (%+v, %v), want legacy (%+v, %v)", got, gotOK, want, wantOK)
	}
}

// `room::watch` from http/mod.rs names module http::room; room/mod.rs does
// not define watch but re-exports it (`pub use playback::*`). One definition
// among room's direct child modules is that re-export: bind it, never the
// grpc watch. Two candidates are a guess, so the lane declines.
func TestRustReexportFromAChildModule(t *testing.T) {
	ix := rustWorkspace()
	r, ok := ix.Resolve(importReq(15, "room::watch", "room::watch"))
	if !ok || r.SymbolID != 80 || r.Confidence != extract.ConfidenceConvention {
		t.Errorf("got (%+v, %v), want id 80 at convention", r, ok)
	}
	got, gotOK := ix.Resolve(importReq(15, "room::join", "room::join"))
	want, wantOK := resolve.NewIndex(rustWorkspaceRefs()).Resolve(importReq(15, "", "room::join"))
	if got != want || gotOK != wantOK {
		t.Errorf("two child candidates: got (%+v, %v), want legacy (%+v, %v)", got, gotOK, want, wantOK)
	}
}

// A bare name the file does not import is its own module's item (Rust has
// no other way to see it): `self::name` binds in the source file, certain
// even when other files define the same name.
func TestRustBareNameBindsInItsOwnModule(t *testing.T) {
	r, ok := rustWorkspace().Resolve(importReq(13, "self::watch", "watch"))
	if !ok || r.SymbolID != 80 || r.Confidence != extract.ConfidenceStatic {
		t.Errorf("got (%+v, %v), want id 80 at static", r, ok)
	}
}

// A bare name its own file does not define (a macro made it, or it is a
// prelude constructor) is never another file's same-named function: Rust has
// no way to see that one without an import. The edge is dropped, not guessed.
func TestRustBareNameNotInItsModuleIsDropped(t *testing.T) {
	r, ok := rustWorkspace().Resolve(importReq(14, "self::make_user", "make_user"))
	if ok {
		t.Errorf("got (%+v, %v), want a drop: make_user lives in other files only", r, ok)
	}
}
