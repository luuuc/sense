package scan_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Two classes are called Owned. The one an Alarm implements has no parent; the
// database one has, and its parent has the method the call names.
var javaSameNames = map[string]string{
	"src/main/java/shop/data/Owned.java":    "package shop.data;\npublic interface Owned { Book book(); }\n",
	"src/main/java/shop/data/Book.java":     "package shop.data;\npublic class Book { public void open() { } }\n",
	"src/main/java/shop/data/Alarm.java":    "package shop.data;\npublic class Alarm implements Owned { public Book book() { return null; } }\n",
	"src/main/java/shop/sql/Row.java":       "package shop.sql;\npublic class Row { public void tenant() { } }\n",
	"src/main/java/shop/sql/Owned.java":     "package shop.sql;\npublic class Owned extends Row { public Shelf book() { return null; } }\n",
	"src/main/java/shop/sql/Shelf.java":     "package shop.sql;\npublic class Shelf { public void open() { } }\n",
	"src/main/java/shop/web/Explicit.java":  "package shop.web;\nimport shop.data.Owned;\npublic class Explicit { void go(Owned o) { o.book().open(); } }\n",
	"src/main/java/shop/web/Star.java":      "package shop.web;\nimport shop.sql.*;\npublic class Star { void go(Owned o) { o.book().open(); o.tenant(); } }\n",
	"src/main/java/shop/sql/Near.java":      "package shop.sql;\npublic class Near { void go(Owned o) { o.book().open(); } }\n",
	"src/main/java/shop/web/Library.java":   "package shop.web;\nimport org.library.Owned;\npublic class Library { Owned held; void go(Owned o) { o.book(); } }\n",
	"src/main/java/shop/web/Both.java":      "package shop.web;\nimport shop.data.*;\nimport shop.sql.*;\npublic class Both { void go(Owned o) { o.book(); } }\n",
	"src/main/java/shop/web/Unknown.java":   "package shop.web;\npublic class Unknown { void go(Owned o) { o.book(); } }\n",
	"src/main/java/shop/data/Watchers.java": "package shop.data;\npublic class Watchers { void go(Alarm a) { a.tenant(); a.book().open(); } }\n",
}

// Two modules may each have a class of the same full name, and nothing in the
// source says which a third one uses: one of them, short of certain. Inside a
// module it is the module's own.
func TestJavaClassTwoModulesHaveIsNotCertain(t *testing.T) {
	t.Parallel()
	const suite = "package shop;\npublic class Suite { public void prepare() { } }\n"
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"core/src/test/java/shop/Suite.java":      suite,
		"store/src/test/java/shop/Suite.java":     suite,
		"store/src/test/java/shop/StoreTest.java": "package shop;\npublic class StoreTest extends Suite { void run() { prepare(); } }\n",
		"mysql/src/test/java/sql/MysqlTest.java":  "package sql;\nimport shop.Suite;\npublic class MysqlTest extends Suite { void run() { prepare(); } }\n",
		"cache/src/test/java/shop/CacheTest.java": "package shop;\npublic class CacheTest { void run(Suite s) { s.prepare(); } }\n",
	})
	mustScan(t, root)
	for source, want := range map[string]string{
		"StoreTest.run": "Suite.prepare 1.0", "MysqlTest.run": "Suite.prepare 0.8", "CacheTest.run": "Suite.prepare 0.8",
	} {
		if got := callsOf(t, root, source); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %q, want %s", source, got, want)
		}
	}
}

func certain(links []string) []string {
	return slices.DeleteFunc(links, func(l string) bool { return strings.HasSuffix(l, " 0.3") })
}

func TestJavaSameNamedClassesBindThroughImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaSameNames)
	mustScan(t, root)
	for source, want := range map[string][]string{
		"Explicit.go": {"Book.open 1.0", "Owned.book 1.0"},
		"Star.go":     {"Owned.book 1.0", "Row.tenant 1.0", "Shelf.open 1.0"},
		"Near.go":     {"Owned.book 1.0", "Shelf.open 1.0"},
		"Library.go":  nil, // the import says it is not ours
		"Both.go":     nil, // either import may be the one
		"Unknown.go":  nil, // nothing says which
		"Watchers.go": {"Alarm.book 1.0", "Book.open 1.0"},
	} {
		if got := certain(callsOf(t, root, source)); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
}

// A member's type is looked up with the imports of the file that declares it.
// A class nobody imports is not the one the code means: Enum is Java's own.
func TestJavaMemberTypesUseTheirOwnFilesImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaSameNames)
	writeTree(t, root, map[string]string{
		"src/main/java/shop/web/Holder.java": "package shop.web;\nimport java.util.*;\nimport shop.sql.*;\npublic class Holder { Owned owned() { return null; } }\n",
		"src/main/java/shop/app/User.java":   "package shop.app;\nimport shop.web.Holder;\npublic class User { void go(Holder h) { h.owned().book().open(); } void kind(Enum e) { e.ordinal(); } }\n",
		"src/main/java/shop/proto/Enum.java": "package shop.proto;\npublic class Enum { public int ordinal() { return 0; } }\n",
	})
	mustScan(t, root)
	if got, want := certain(callsOf(t, root, "User.go")), []string{"Holder.owned 1.0", "Owned.book 1.0", "Shelf.open 1.0"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := certain(callsOf(t, root, "User.kind")); len(got) != 0 {
		t.Errorf("%q, want no certain link to a class that is not imported", got)
	}
}

func TestJavaLinksFollowAnImportsEdit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaSameNames)
	mustScan(t, root)
	const file = "src/main/java/shop/web/Explicit.java"
	for _, step := range []struct{ from, want string }{{"sql", "Shelf.open 1.0"}, {"data", "Book.open 1.0"}} {
		writeTree(t, root, map[string]string{file: strings.Replace(javaSameNames[file], "shop.data", "shop."+step.from, 1)})
		mustScan(t, root)
		if got := certain(callsOf(t, root, "Explicit.go")); !slices.Contains(got, step.want) || len(got) != 2 {
			t.Errorf("importing from %s: %q, want %s", step.from, got, step.want)
		}
	}
}

// An interface has the methods of those it extends, at any height, and
// `new Shelf()` is a call to the Shelf the file imports.
func TestJavaInterfacesInheritAndCreationsFollowImports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaSameNames)
	writeTree(t, root, map[string]string{
		"src/main/java/shop/data/Shelf.java": "package shop.data;\npublic class Shelf { }\n",
		"src/main/java/shop/data/Lent.java":  "package shop.data;\nimport java.util.List;\npublic interface Lent extends List<Alarm>, Owned { }\n",
		"src/main/java/shop/data/Late.java":  "package shop.data;\npublic interface Late extends Lent { }\n",
		"src/main/java/shop/web/Desk.java":   "package shop.web;\nimport shop.data.Late;\nimport shop.sql.Shelf;\npublic class Desk { void go(Late l) { l.book().open(); } Object add() { return new Shelf(); } }\n",
	})
	mustScan(t, root)
	if got, want := certain(callsOf(t, root, "Desk.go")), []string{"Book.open 1.0", "Owned.book 1.0"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := callsOf(t, root, "Desk.add"); !slices.Equal(got, []string{"Shelf 1.0"}) {
		t.Errorf("%q, want the class it creates", got)
	}
	var file string
	if err := openSnapshotDB(t, root).QueryRow(`SELECT f.path FROM sense_edges e JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id JOIN sense_files f ON f.id = d.file_id
		WHERE s.qualified = 'Desk.add' AND e.kind = 'calls'`).Scan(&file); err != nil || !strings.Contains(file, "/sql/") {
		t.Errorf("created class is in %q (%v), want the imported one", file, err)
	}
}

// A nested class is found through the parents of the classes around the code,
// and through a static import or `import Outer.*`. Written with its outer class it is that one or
// none: every library has a Builder.
func TestJavaNestedClassesAreFoundTheWayJavaDoes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/Request.java":   "package shop;\npublic class Request { public static class Builder { } }\n",
		"src/main/java/shop/Base.java":      "package shop;\npublic class Base { protected static class ById { public void sort() { } } }\n",
		"src/main/java/shop/Middle.java":    "package shop;\npublic class Middle extends Base { }\n",
		"src/main/java/far/ById.java":       "package far;\npublic class ById { }\n",
		"src/main/java/web/Leaf.java":       "package web;\npublic class Leaf extends shop.Middle { ById held; void go() { new ById().sort(); } }\n",
		"src/main/java/web/Static.java":     "package web;\nimport static shop.Request.Builder;\npublic class Static { Object go() { return new Builder(); } }\n",
		"src/main/java/web/Through.java":    "package web;\nimport static shop.Middle.ById;\npublic class Through { Object go() { return new ById(); } }\n",
		"src/main/java/web/Star.java":       "package web;\nimport shop.Request.*;\npublic class Star { Object go() { return new Builder(); } }\n",
		"src/main/java/web/StaticStar.java": "package web;\nimport static shop.Middle.*;\npublic class StaticStar { Object go() { return new ById(); } }\n",
		"src/main/java/web/Library.java":    "package web;\nimport org.search.SearchRequest;\npublic class Library { Object go() { return new SearchRequest.Builder(); } }\n",
		"src/main/java/shop/Pool.java":      "package shop;\npublic class Pool { static class Thread { } }\n",
		"src/main/java/web/Lang.java":       "package web;\npublic class Lang { Object go() { return new Thread(); } }\n",
		"src/main/java/shop/Check.java":     "package shop;\npublic class Check { public static void That(int x) { } }\n",
		"src/main/java/shop/Named.java":     "package shop;\npublic class Named { void go() { Check.That(1); } }\n",
		"src/main/java/web/Full.java":       "package web;\npublic class Full { Object go() { return new shop.Request.Builder(); } }\n",
	})
	mustScan(t, root)
	for source, want := range map[string][]string{
		"Leaf.go":       {"Base.ById 1.0", "Base.ById.sort 1.0"},
		"Static.go":     {"Request.Builder 1.0"},
		"Through.go":    {"Base.ById 1.0"},  // Middle inherits it
		"Named.go":      {"Check.That 1.0"}, // a method named like a class
		"Star.go":       {"Request.Builder 1.0"},
		"StaticStar.go": {"Base.ById 1.0"},
		"Library.go":    nil,
		"Lang.go":       nil, // java.lang's, not Pool's
		"Full.go":       {"Request.Builder 1.0"},
	} {
		if got := callsOf(t, root, source); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
}

// A call on a value of a library's type is the library's. No class here has
// it, whatever methods of that name the repo declares.
func TestJavaCallsOnLibraryTypesGetNoLink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/Builder.java": "package shop;\npublic class Builder { public static Builder create(String s) { return null; } public void close() { } }\n",
		"src/main/java/web/Typed.java":    "package web;\nimport java.net.URI;\nimport org.pdf.PDDocument;\npublic class Typed {\n  PDDocument doc;\n  void go(String s) { URI.create(s); doc.close(); }\n}\n",
	})
	mustScan(t, root)
	if got := callsOf(t, root, "Typed.go"); got != nil {
		t.Errorf("Typed.go: %q, want no link", got)
	}
}

// A nested class may extend a class the class around it inherits. It has that
// class as its parent, and a method it does not declare is found there.
func TestJavaNestedClassExtendsWhatItsOuterInherits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/Base.java":  "package shop;\npublic class Base { public static class Inner { void run() { } } }\n",
		"src/main/java/far/Inner.java":  "package far;\npublic class Inner { void run() { } }\n",
		"src/main/java/shop/Outer.java": "package shop;\npublic class Outer extends Base {\n  class Nested extends Inner { void go() { run(); } }\n}\n",
	})
	mustScan(t, root)
	if got, want := linksOf(t, root, "inherits"), []string{"Outer inherits Base.java 1.0", "Outer.Nested inherits Base.java 1.0"}; !slices.Equal(got, want) {
		t.Errorf("parents: %q, want %q", got, want)
	}
	if got, want := callsOf(t, root, "Outer.Nested.go"), []string{"Base.Inner.run 1.0"}; !slices.Equal(got, want) {
		t.Errorf("Outer.Nested.go: %q, want %q", got, want)
	}
}

// The entity a repository is written with is found like any other class: by
// import, and never by its name alone.
func TestJavaRepositoriesReachTheirEntity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/sql/Order.java":      "package shop.sql;\nimport java.util.Set;\npublic class Order { @OneToMany private Set<Line> lines; }\n",
		"src/main/java/shop/sql/Line.java":       "package shop.sql;\npublic class Line { }\n",
		"src/main/java/shop/api/Order.java":      "package shop.api;\npublic class Order { }\n",
		"src/main/java/shop/repo/Orders.java":    "package shop.repo;\nimport shop.sql.Order;\npublic interface Orders extends JpaRepository<Order, Long> { }\n",
		"src/main/java/shop/repo/Foreign.java":   "package shop.repo;\nimport org.library.Order;\npublic interface Foreign extends JpaRepository<Order, Long> { }\n",
		"src/main/java/shop/repo/Undefined.java": "package shop.repo;\npublic interface Undefined extends JpaRepository<Order, Long> { }\n",
		// Java's own Map.Entry, not the one class here that is called Entry.
		"src/main/java/shop/repo/Entries.java": "package shop.repo;\nimport static java.util.Map.*;\npublic class Entries extends AbstractSet<Entry<String, Long>> { }\n",
		"src/main/java/shop/api/Jar.java":      "package shop.api;\npublic class Jar { static class Entry { } }\n",
	})
	mustScan(t, root)
	got := linksOf(t, root, "references", "composes")
	if want := []string{"Order composes sql/Line.java 1.0", "Orders references sql/Order.java 1.0"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// linksOf lists the links of the given kinds, each with the file it reaches.
func linksOf(t *testing.T, root string, kinds ...string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT s.qualified || ' ' || e.kind || ' ' || replace(f.path, 'src/main/java/shop/', '') || ' ' || e.confidence
		FROM sense_edges e JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols t ON t.id = e.target_id JOIN sense_files f ON f.id = t.file_id
		WHERE instr(?, e.kind) ORDER BY 1`, strings.Join(kinds, " "))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var link string
		if err := rows.Scan(&link); err != nil {
			t.Fatal(err)
		}
		out = append(out, link)
	}
	return out
}

// A name brought in by `import static` belongs to the class the import names.
// A library's is nobody's here, however many classes have a method called so.
func TestJavaStaticImportsNameTheirClass(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main/java/shop/Signer.java": "package shop;\npublic class Signer { public boolean verify(Object o) { return true; } }\n",
		"src/main/java/shop/Texts.java":  "package shop;\npublic class Texts { public static String slug(String s) { return s; } }\n",
		"src/main/java/far/Texts.java":   "package far;\npublic class Texts { public static String slug(String s) { return s; } }\n",
		"src/test/java/web/Mocked.java":  "package web;\nimport static org.mockito.Mockito.verify;\npublic class Mocked { void go(Object dao) { verify(dao); } }\n",
		"src/test/java/web/Starred.java": "package web;\nimport static org.mockito.Mockito.*;\npublic class Starred { void go(Object dao) { verify(dao); } }\n",
		"src/main/java/web/Own.java":     "package web;\nimport static shop.Texts.slug;\npublic class Own { String go() { return slug(\"x\"); } }\n",
		"src/main/java/web/OwnStar.java": "package web;\nimport static shop.Texts.*;\npublic class OwnStar { String go() { return slug(\"x\"); } }\n",
	})
	mustScan(t, root)
	for source, want := range map[string][]string{
		"Mocked.go":  nil,
		"Starred.go": nil,
		"Own.go":     {"Texts.slug 1.0"},
		"OwnStar.go": {"Texts.slug 1.0"},
	} {
		if got := callsOf(t, root, source); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
	var file string
	if err := openSnapshotDB(t, root).QueryRow(`SELECT f.path FROM sense_edges e JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id JOIN sense_files f ON f.id = d.file_id
		WHERE s.qualified = 'Own.go' AND e.kind = 'calls'`).Scan(&file); err != nil || !strings.Contains(file, "/shop/") {
		t.Errorf("slug is in %q (%v), want the imported class's", file, err)
	}
}
