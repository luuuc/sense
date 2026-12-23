package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
)

// warnMetaWrite reports a meta-write failure to warn without failing the scan.
// It is for a key whose absence fails closed, as harvested_langs does. The
// name sets are not such keys: see recordNames.
func warnMetaWrite(warn io.Writer, label string, err error) {
	if err != nil {
		_, _ = fmt.Fprintf(warn, "warn: write %s meta: %v\n", label, err)
	}
}

// dispatchNamesMetaKey is the prefix for the per-language sense_meta keys
// holding each language's reflective dispatch-target names (send/const_get/
// define_method literals, constantize receivers) as a JSON string array. The
// actual key is `dispatch_names:<lang>` (see dispatchNamesKey): a symbol whose
// name appears in its OWN language's set stays open-world (possibly_dead)
// rather than being falsely called dead. Keying by language keeps one
// language's reflection literals from muting another's symbol.
const dispatchNamesMetaKey = "dispatch_names"

// dispatchNamesKey is the per-language sense_meta key for a language's dispatch
// set (e.g. `dispatch_names:ruby`). The dead-code reader discovers languages by
// globbing `dispatch_names:*`, so a legacy union key (the bare prefix) is never
// matched and a pre-feature index reads as no-languages-harvested.
func dispatchNamesKey(lang string) string { return dispatchNamesMetaKey + ":" + lang }

// writeDispatchNames persists one language's dispatch-name set gathered during
// the walk, unioning with the existing set (see writeNameSet for the rationale).
func writeDispatchNames(ctx context.Context, idx indexStore, lang string, collected map[string]struct{}) error {
	return writeNameSet(ctx, idx, dispatchNamesKey(lang), collected)
}

// readDispatchNames returns one language's persisted dispatch-name set, or an
// empty set when the key is absent. A corrupt value is treated as empty rather
// than fatal — a missing reflection signal degrades to recall loss, never a
// crash.
func readDispatchNames(ctx context.Context, idx indexStore, lang string) (map[string]struct{}, error) {
	return readNameSet(ctx, idx, dispatchNamesKey(lang))
}

// mentionedNamesMetaKey is the sense_meta key holding the project-wide broad
// set of bare names the code mentions — every identifier/symbol token except
// definition names, as a JSON string array. The dead-code arbiter's soundness
// gate reads it: a symbol earns `dead` only when its name is absent here, i.e.
// mentioned nowhere a hidden caller could be. This makes `dead` sound even
// where the resolver could not bind every call (an inherited bare call, a
// `**splat`, a chain receiver, a `validate :sym` symbol arg all leave a
// mention, keeping the target open-world instead of falsely dead).
//
// Operational note: like dispatch_names, this set is union-only across
// incremental scans and unbounded by design — it only grows until a full
// rebuild. The safe consequence is that a name removed from the code lingers
// here until rebuild, so a method that BECOMES dead keeps reading
// `possibly_dead` (a recall loss, never a false `dead`). `dead`-tier recall
// therefore refreshes on a full rescan; the set self-heals removed names then.
const mentionedNamesMetaKey = "mentioned_names"

// mentionedNamesKey is the per-language sense_meta key for a language's mention
// set (e.g. `mentioned_names:ruby`). The dead-code soundness gate earns `dead`
// for a symbol only against the mentions harvested from its OWN language, and
// derives "this language harvested" from the presence of its key — so a
// language with no key (a pre-feature index's legacy union key does not match
// the `mentioned_names:*` glob) fails closed to possibly_dead.
func mentionedNamesKey(lang string) string { return mentionedNamesMetaKey + ":" + lang }

// writeMentionedNames persists one language's broad mention set, unioning with
// the existing set (see writeNameSet for the union rationale).
func writeMentionedNames(ctx context.Context, idx indexStore, lang string, collected map[string]struct{}) error {
	return writeNameSet(ctx, idx, mentionedNamesKey(lang), collected)
}

// harvestedLangsMetaKey is the sense_meta key holding the set of languages
// whose mention harvest RAN for this index, as a JSON string array. The
// dead-code soundness gate reads it: a symbol whose language is absent earns
// core_no_harvest (fail closed), so this set — not the mere presence of a
// mention key — is the explicit record that a language's harvest happened. A
// language harvests even when a scan yields zero mentions for it, so this set
// can legitimately contain a language that has no mentioned_names:<lang> key.
const harvestedLangsMetaKey = "harvested_langs"

// writeHarvestedLangs persists the set of languages whose harvest ran, unioning
// with the existing set (same self-heals-on-rebuild rationale as the name sets:
// a language whose files were all removed lingers here until a full rebuild,
// which only ever keeps a symbol open-world, never falsely `dead`).
func writeHarvestedLangs(ctx context.Context, idx indexStore, collected map[string]struct{}) error {
	return writeNameSet(ctx, idx, harvestedLangsMetaKey, collected)
}

// cgoExportsMetaKey is the sense_meta key holding the project-wide set of Go
// function names marked with a cgo `//export` directive, as a JSON string array.
// The dead-code Go voice reads it: a function whose name appears here is called
// from C with no Go caller, so it stays open-world (go_cgo) rather than earning
// `dead`. Flat, not per-language — cgo is Go-only. A pre-feature index has no
// such key, which reads as an empty set (no cgo functions known), the safe
// direction: a real cgo export then degrades to a possible false `dead` only
// until the next full scan harvests it, never a crash.
const cgoExportsMetaKey = "cgo_exports"

// rustExportsMetaKey is the sense_meta key holding the project-wide set of Rust
// function/static names whose reachability the edge graph cannot see: functions
// marked `#[no_mangle]` / `#[export_name]` (called across the FFI boundary) and
// statics marked `#[no_mangle]` / `#[used]` (kept alive by the linker). The Rust
// voice reads it (rust_ffi for a function, rust_used for a static) so such a
// symbol stays open-world rather than earning `dead` off its absent caller. Flat,
// not per-language — these are Rust-only attributes, like cgo is Go-only.
const rustExportsMetaKey = "rust_exports"

// rustTestSymbolsMetaKey is the sense_meta key holding the project-wide set of
// Rust symbol names that are test-only: items marked `#[test]` / `#[bench]` or
// nested under a `#[cfg(test)]` module. The test harness invokes them and
// `cargo build` does not compile them, so the Rust voice keeps them open-world
// (rust_test) rather than earning `dead` off an absent caller. Flat, like the
// other Rust set.
const rustTestSymbolsMetaKey = "rust_test_symbols"

// rustTraitImplMethodsMetaKey is the sense_meta key holding the project-wide set
// of method names defined in `impl Trait for Type` blocks. The Rust voice reads
// it: such a method satisfies a trait and is reached through it, so it stays
// open-world (rust_trait_impl) rather than earning `dead` off an absent caller.
// This is the sound trait-impl signal that covers external traits (serde, std::io)
// the voice's static method-name table cannot enumerate.
const rustTraitImplMethodsMetaKey = "rust_trait_impl_methods"

// rustAllowDeadMetaKey is the sense_meta key holding the project-wide set of Rust
// item names annotated `#[allow(dead_code)]` / `#[allow(unused)]`. The Rust voice
// reads it: the author deliberately suppressed the lint, so rustc never warns the
// item and it is absent from the cargo oracle — the voice keeps it open-world
// (rust_allow_dead) rather than calling it dead.
const rustAllowDeadMetaKey = "rust_allow_dead"

// tsDecoratedMetaKey is the sense_meta key holding the project-wide set of TS/JS
// class and method names carrying a decorator (`@Component` / `@Injectable` /
// `@Controller` / route-method decorators). The dead-code TS voice reads it: a
// framework's DI/router reaches such a symbol with no source caller, so it stays
// open-world (ts_decorator) rather than earning `dead`. Flat, not per-language —
// decorators span the .ts/.tsx/.js family, which shares one extractor.
const tsDecoratedMetaKey = "ts_decorated"

// tsDefaultExportsMetaKey is the sense_meta key holding the project-wide set of
// TS/JS names bound by an `export default` form. The dead-code TS voice reads it:
// a default export is imported by path, not by name, so the voice raises the more
// specific ts_default_export reason. Flat, like the decorated set.
const tsDefaultExportsMetaKey = "ts_default_exports"

// pythonDecoratedMetaKey is the sense_meta key holding the project-wide set of
// Python function/method/class names carrying any decorator. The dead-code
// Python voice reads it: a decorator changes the call story (an attribute access,
// an injected fixture, a CLI entry), so a decorated symbol stays open-world
// (py_decorator) rather than earning `dead`. Flat, not per-language — Python-only.
const pythonDecoratedMetaKey = "py_decorated"

// pythonRoutesMetaKey is the sense_meta key holding the project-wide set of
// Python handler names carrying a route decorator (Flask `@app.route`, FastAPI
// `@app.get`/`@router.post`). The Python voice reads it (py_route) so a
// framework-dispatched handler stays open-world rather than earning `dead`.
const pythonRoutesMetaKey = "py_routes"

// pythonDjangoMetaKey is the sense_meta key holding the project-wide set of
// Python names carrying a Django-dispatch decorator (`@receiver` signal handler,
// `@admin.register`). The Python voice reads it (py_django) so a symbol Django's
// signal/admin machinery invokes invisibly stays open-world.
const pythonDjangoMetaKey = "py_django"

// pythonAllExportsMetaKey is the sense_meta key holding the project-wide set of
// names Python modules declare public via `__all__`. The Python voice reads it
// (py_all_export): such a name is re-exported by `from mod import *`, so it stays
// open-world even when underscore-private — the one case overriding the
// underscore convention, which the identifier mention set misses (`__all__` lists
// names as string literals).
const pythonAllExportsMetaKey = "py_all_exports"

// langspecAnnotatedMetaKey is the sense_meta key holding the project-wide set of
// langspec (Java/Kotlin/C#/Scala/C++/PHP/C) class/method/function names carrying
// any annotation or attribute. The dead-code langspec voice reads it: with no
// per-framework voice for these languages, a framework's DI/router/test runner may
// dispatch an annotated symbol with no source caller, so it stays open-world
// (ls_annotated) rather than earning `dead`. Flat, not per-language — annotations
// span the shared table-driven langspec extractor.
const langspecAnnotatedMetaKey = "langspec_annotated"

// swiftRuntimeMetaKey and swiftOpenTypesMetaKey hold the Swift names that run
// without being written (see extract.SwiftHarvestEmitter).
const (
	swiftRuntimeMetaKey   = "swift_runtime"
	swiftOpenTypesMetaKey = "swift_open_types"
	// swiftSignaturesMetaKey holds the functions Swift extensions declare,
	// with their labels, for the resolver (resolve/swift.go).
	swiftSignaturesMetaKey = "swift_signatures"
)

// addNamesByLang unions names into byLang[lang], creating the language's set on
// first use. Both per-language name accumulators (dispatch, mention) share it so
// the handler keeps each language's names apart for per-language meta writes.
func addNamesByLang(byLang map[string]map[string]struct{}, lang string, names []string) {
	set := byLang[lang]
	if set == nil {
		set = map[string]struct{}{}
		byLang[lang] = set
	}
	for _, n := range names {
		set[n] = struct{}{}
	}
}

// namesRecordedMetaKey marks an index in which every file's names were recorded
// no later than its hash. Without it, a file may have been written by a binary
// whose live updates kept the hash and lost the names, so the next full scan
// reads every file's names again (see parseAllFiles).
const namesRecordedMetaKey = "names_recorded"

// recordNames persists the name sets gathered so far. It runs BEFORE the files
// they came from are written: once a file's hash is stored no scan reads it
// again, and a name it uses that was never recorded leaves a live symbol
// `dead`. A name recorded for a file that is then not written only keeps a
// symbol open-world. An error therefore has to stop those files being written.
func (h *harness) recordNames() error {
	for lang, set := range h.dispatchNames {
		if err := writeDispatchNames(h.ctx, h.idx, lang, set); err != nil {
			return fmt.Errorf("record dispatch names: %w", err)
		}
	}
	for lang, set := range h.mentionedNames {
		if err := writeMentionedNames(h.ctx, h.idx, lang, set); err != nil {
			return fmt.Errorf("record mentioned names: %w", err)
		}
	}
	for key, set := range map[string]map[string]struct{}{
		cgoExportsMetaKey:           h.cgoExports,
		rustExportsMetaKey:          h.rustExports,
		rustTestSymbolsMetaKey:      h.rustTestSymbols,
		rustTraitImplMethodsMetaKey: h.rustTraitMethods,
		rustAllowDeadMetaKey:        h.rustAllowDead,
		tsDecoratedMetaKey:          h.tsDecorated,
		tsDefaultExportsMetaKey:     h.tsDefaultExports,
		pythonDecoratedMetaKey:      h.pyDecorated,
		pythonRoutesMetaKey:         h.pyRoutes,
		pythonDjangoMetaKey:         h.pyDjango,
		pythonAllExportsMetaKey:     h.pyAllExports,
		langspecAnnotatedMetaKey:    h.lsAnnotated,
		swiftRuntimeMetaKey:         h.swiftRuntime,
		swiftOpenTypesMetaKey:       h.swiftOpenTypes,
		swiftSignaturesMetaKey:      h.swiftSignatures,
	} {
		if err := writeNameSet(h.ctx, h.idx, key, set); err != nil {
			return fmt.Errorf("record %s: %w", key, err)
		}
	}
	return nil
}

// writeNameSet persists a name set to a sense_meta key, UNIONing with the
// already-persisted set rather than overwriting. An incremental scan only
// re-walks changed files, so unioning keeps an unchanged file's names. The
// union is the safe direction for both callers — a stale name only ever keeps
// a symbol open-world (a recall loss at worst), never a false `dead`. A full
// rebuild re-walks everything and self-heals truly removed names. When the
// collected set and the persisted set are both empty, the key is left absent.
func writeNameSet(ctx context.Context, idx indexStore, key string, collected map[string]struct{}) error {
	existing, err := readNameSet(ctx, idx, key)
	if err != nil {
		return err
	}
	if !addsNames(existing, collected) {
		return nil // nothing to say that the key does not, as on most saves
	}
	union := make(map[string]struct{}, len(existing)+len(collected))
	for n := range existing {
		union[n] = struct{}{}
	}
	for n := range collected {
		union[n] = struct{}{}
	}
	names := make([]string, 0, len(union))
	for n := range union {
		names = append(names, n)
	}
	sort.Strings(names)
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return idx.WriteMeta(ctx, key, string(b))
}

func addsNames(existing, collected map[string]struct{}) bool {
	for n := range collected {
		if _, known := existing[n]; !known {
			return true
		}
	}
	return false
}

// readMentionedNames returns one language's persisted mention set, or an empty
// set when the key is absent. A corrupt value is treated as empty — a missing
// mention signal degrades to recall loss (a would-be `dead` stays open-world),
// never a crash or a false `dead`.
func readMentionedNames(ctx context.Context, idx indexStore, lang string) (map[string]struct{}, error) {
	return readNameSet(ctx, idx, mentionedNamesKey(lang))
}

// readNameSet reads a JSON string-array sense_meta value into a set, treating
// an absent or corrupt value as empty (self-heals on the next scan).
func readNameSet(ctx context.Context, idx indexStore, key string) (map[string]struct{}, error) {
	raw, err := idx.ReadMeta(ctx, key)
	if err != nil {
		return nil, err
	}
	out := map[string]struct{}{}
	if raw == "" {
		return out, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return out, nil // corrupt → treat as empty, self-heals on next scan
	}
	for _, n := range names {
		out[n] = struct{}{}
	}
	return out, nil
}
