package rust

import "testing"

// findImported returns the calls edge to target and fails unless it carries
// the import path the file's `use` table gives it.
func findImported(t *testing.T, r *recorder, source, target, path string) {
	t.Helper()
	e := findEdge(r, source, target, "calls")
	if e == nil {
		t.Fatalf("no calls edge %s -> %s; edges: %+v", source, target, r.edges)
	}
	if e.TargetImportPath != path {
		t.Errorf("%s: TargetImportPath = %q, want %q", target, e.TargetImportPath, path)
	}
}

// A call whose head name came in through `use` carries the item's full path,
// so the resolver binds it in the module that defines it instead of picking
// among same-named functions.
func TestUsePathsAnnotateCalls(t *testing.T) {
	r := parse(t, `
use crate::helpers::make_user;
use crate::service::{MediaService, room::{RoomService as Rooms}};
use super::db::{self, Pool};
use tokio::spawn;
use std::collections::*;

fn run(svc: &MediaService) {
    make_user();
    MediaService::new();
    Rooms::create();
    db::connect();
    Pool::get();
    spawn(work());
    svc.load();
    local();
}
`)
	findImported(t, r, "run", "make_user", "crate::helpers::make_user")
	findImported(t, r, "run", "MediaService::new", "crate::service::MediaService::new")
	findImported(t, r, "run", "Rooms::create", "crate::service::room::RoomService::create")
	findImported(t, r, "run", "db::connect", "super::db::connect")
	findImported(t, r, "run", "Pool::get", "super::db::Pool::get")
	findImported(t, r, "run", "spawn", "tokio::spawn")
	findImported(t, r, "run", "MediaService::load", "crate::service::MediaService::load")
	findImported(t, r, "run", "local", "") // the file has a glob: local may come from it
}

// A path written out in full needs no `use` to say where it points; the
// resolver decides whether its head is a module, a crate or a type.
func TestWrittenOutPathAnnotatesCall(t *testing.T) {
	r := parse(t, `
fn run() {
    crate::helpers::make_user();
    self::local::go();
    other_crate::jobs::spawn();
}
`)
	findImported(t, r, "run", "crate::helpers::make_user", "crate::helpers::make_user")
	findImported(t, r, "run", "self::local::go", "self::local::go")
	findImported(t, r, "run", "other_crate::jobs::spawn", "other_crate::jobs::spawn")
}

// Decision 0003, clause 2: an untyped receiver calling a Rust common name has
// no witness, and a match by name alone is overwhelmingly false, so no edge.
// Neither is a call through a std type the repo cannot define.
func TestUnwitnessedCommonNamesEmitNoEdge(t *testing.T) {
	r := parse(t, `
fn run(svc: &Service) {
    let items = load();
    items.clone();
    items.is_empty();
    items.reconcile();
    svc.clone();
    String::new();
    Vec::with_capacity(4);
}
`)
	for _, gone := range []string{"items.clone", "items.is_empty", "String::new", "Vec::with_capacity"} {
		if findEdge(r, "run", gone, "calls") != nil {
			t.Errorf("unwitnessed %s must not be emitted", gone)
		}
	}
	findCall(t, r, "run", "items.reconcile") // not a common name: the 0.3 guess stays
	findCall(t, r, "run", "Service::clone")  // typed: a witness, so the name is fine
}

// A bare call the file does not import is to its own module's item, so it
// carries self::name. Inside an inline module the name may be the inline
// module's own, which the module tree does not know: no annotation.
func TestBareCallCarriesItsModulePath(t *testing.T) {
	r := parse(t, `
use crate::helpers::make_user;

fn run() {
    make_user();
    local_helper();
}

impl Svc {
    fn go(&self) { local_helper(); }
}

mod tests {
    fn t() { local_helper(); }
}
`)
	findImported(t, r, "run", "make_user", "crate::helpers::make_user")
	findImported(t, r, "run", "local_helper", "self::local_helper")
	findImported(t, r, "Svc::go", "local_helper", "self::local_helper")
	findImported(t, r, "tests::t", "local_helper", "")
}

// A glob import can bring any bare name in, so a file with one leaves its
// bare calls unannotated, to the name-keyed lanes as before.
func TestGlobImportKeepsBareCallsUnannotated(t *testing.T) {
	r := parse(t, `
use super::*;

fn run() {
    helper();
}
`)
	findImported(t, r, "run", "helper", "")

	grouped := parse(t, `
use crate::{prelude::*, other::Thing};

fn run() {
    helper();
}
`)
	findImported(t, grouped, "run", "helper", "")
}

// A glob inside an inline module (the usual `mod tests { use super::*; }`)
// reaches only that module: the file's own bare calls keep their path.
func TestInlineModuleGlobStaysInItsModule(t *testing.T) {
	r := parse(t, `
fn run() {
    helper();
}

mod tests {
    use super::*;
    fn t() { run(); }
}
`)
	findImported(t, r, "run", "helper", "self::helper")
}

// `include!("other.rs")` pastes another file's items into this one, so a bare
// name may be defined there: like a glob, it keeps bare calls unannotated.
func TestIncludeMacroKeepsBareCallsUnannotated(t *testing.T) {
	r := parse(t, `
fn run() {
    shared_helper();
}

include!("src/shared.rs");
`)
	findImported(t, r, "run", "shared_helper", "")
}

// A glob in a function body brings names into that function: its bare calls
// may come from the glob, so the file's bare calls stay unannotated.
func TestFunctionBodyGlobKeepsBareCallsUnannotated(t *testing.T) {
	r := parse(t, `
fn run() {
    use crate::define::*;
    publish();
}
`)
	findImported(t, r, "run", "publish", "")
}
