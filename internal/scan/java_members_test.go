package scan_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/ignore"
	"github.com/luuuc/sense/internal/scan"
	"github.com/luuuc/sense/internal/sqlite"
)

// Controllers call services through fields their base class declares, two
// levels up here, and an unrelated class has a method of the same name.
var javaInherited = map[string]string{
	"java/shop/BaseController.java":  "package shop;\npublic abstract class BaseController {\n  @Autowired\n  protected AssetService assets;\n  protected Library library;\n  private Meter hidden;\n}\n",
	"java/shop/OwnedController.java": "package shop;\npublic abstract class OwnedController extends BaseController { }\n",
	"java/shop/AssetController.java": "package shop;\npublic class AssetController extends OwnedController {\n  public AssetController() { }\n  public void post() { assets.save(); library.archive(); hidden.charge(); }\n}\n",
	"java/shop/AssetService.java":    "package shop;\npublic class AssetService { public void save() { } public void charge() { } }\n",
	"java/shop/Ledger.java":          "package shop;\npublic class Ledger { public void save() { } public void archive() { } }\n",
	"java/shop/Meter.java":           "package shop;\npublic class Meter { public void charge() { } }\n",
}

// callsOf lists what source calls, best link first, as "target confidence".
func callsOf(t *testing.T, root, source string) []string {
	t.Helper()
	rows, err := openSnapshotDB(t, root).Query(`
		SELECT d.qualified || ' ' || e.confidence FROM sense_edges e
		JOIN sense_symbols s ON s.id = e.source_id
		JOIN sense_symbols d ON d.id = e.target_id
		WHERE e.kind = 'calls' AND s.qualified = ? ORDER BY 1`, source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A library's field type and a private field say nothing about the repo, so
// the calls through them stay guesses.
func TestJavaCallsBindThroughAnInheritedField(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaInherited)
	mustScan(t, root)
	got := callsOf(t, root, "AssetController.post")
	if !slices.Contains(got, "AssetService.save 1.0") {
		t.Errorf("assets.save() is not bound through BaseController.assets: %q", got)
	}
	for _, link := range got {
		if link != "AssetService.save 1.0" && link[len(link)-3:] != "0.3" {
			t.Errorf("%s: only the inherited field's type is certain", link)
		}
	}
}

// The link of an untouched subclass follows every edit of the class that
// declares the field, as a full scan would have it.
func TestJavaInheritedFieldLinksFollowTheParentsEdits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaInherited)
	mustScan(t, root)
	base := filepath.Join(root, "java/shop/BaseController.java")
	for _, step := range []struct {
		name, field string
		bound       string
	}{
		{"another type", "protected Ledger assets;", "Ledger.save 1.0"},
		{"another name", "protected Ledger other;", ""},
		{"the name back", "protected Ledger assets;", "Ledger.save 1.0"},
		{"out of sight", "private Ledger assets;", ""},
		{"in sight", "protected Ledger assets;", "Ledger.save 1.0"},
		{"gone", "", ""},
	} {
		if err := os.WriteFile(base, []byte("package shop;\npublic abstract class BaseController {\n  "+step.field+"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustScan(t, root)
		got := callsOf(t, root, "AssetController.post")
		fresh := t.TempDir()
		if err := os.CopyFS(filepath.Join(fresh, "java"), os.DirFS(filepath.Join(root, "java"))); err != nil {
			t.Fatal(err)
		}
		mustScan(t, fresh)
		if want := callsOf(t, fresh, "AssetController.post"); !slices.Equal(got, want) {
			t.Errorf("%s: update gives %q, a full scan %q", step.name, got, want)
		}
		if step.bound != "" && !slices.Contains(got, step.bound) {
			t.Errorf("%s: %q lacks %s", step.name, got, step.bound)
		}
	}
}

// Editing only the subclass reads the parent's fields from the index.
func TestJavaInheritedFieldIsKnownWhenOnlyTheSubclassChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaInherited)
	mustScan(t, root)
	writeTree(t, root, map[string]string{
		"java/shop/AssetController.java": "package shop;\npublic class AssetController extends OwnedController {\n  public void post() { int n = 1; this.assets.save(); }\n}\n",
	})
	mustScan(t, root)
	if got := callsOf(t, root, "AssetController.post"); !slices.Equal(got, []string{"AssetService.save 1.0"}) {
		t.Errorf("got %q", got)
	}
}

// An edit outside Java can send a Java file through the resolver again, here
// by adding a class of the same name. Its inherited fields must still be known.
func TestJavaInheritedFieldSurvivesAnEditInAnotherLanguage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaInherited)
	writeTree(t, root, map[string]string{"web/app.ts": "export class Shop { open() { return 1 } }\n"})
	mustScan(t, root)
	writeTree(t, root, map[string]string{
		"web/app.ts": "export class AssetController { save() { return 1 } }\nexport class BaseController { assets() { return 1 } }\n",
	})
	// The way a running server updates: only the edited file is named.
	ctx := context.Background()
	idx, err := sqlite.Open(ctx, filepath.Join(root, ".sense", "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if _, err := scan.RunIncremental(ctx, scan.IncrementalOptions{
		Root: root, Idx: idx, Matcher: ignore.New(), Changed: []string{"web/app.ts"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := callsOf(t, root, "AssetController.post"); !slices.Contains(got, "AssetService.save 1.0") {
		t.Errorf("after an edit in TypeScript: %q", got)
	}
}

// A node reaches the service through what the context's methods return, one of
// them declared by a parent of the type before it.
var javaReturned = map[string]string{
	"java/shop/Context.java":   "package shop;\npublic interface Context { Peers getPeers(); }\n",
	"java/shop/Finder.java":    "package shop;\npublic abstract class Finder { abstract Owners getOwners(); }\n",
	"java/shop/Peers.java":     "package shop;\npublic abstract class Peers extends Finder { }\n",
	"java/shop/Owners.java":    "package shop;\npublic class Owners { public void change() { } }\n",
	"java/shop/Landlords.java": "package shop;\npublic class Landlords { public void change() { } }\n",
	"java/shop/Node.java": "package shop;\npublic class Node {\n  public Node() { }\n" +
		"  void on(Context ctx) { ctx.getPeers().getOwners().change(); }\n" +
		"  void later(Context ctx) { var o = ctx.getPeers().getOwners(); o.change(); }\n" +
		"  void lost(Context ctx) { ctx.getLibrary().change(); }\n}\n",
}

func TestJavaCallsBindThroughWhatMethodsReturn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaReturned)
	mustScan(t, root)
	for _, source := range []string{"Node.on", "Node.later"} {
		if got := callsOf(t, root, source); !slices.Contains(got, "Owners.change 1.0") || slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "Landlords") }) {
			t.Errorf("%s: %q, want Owners.change alone", source, got)
		}
	}
	if got := callsOf(t, root, "Node.lost"); slices.ContainsFunc(got, func(l string) bool { return !strings.HasSuffix(l, " 0.3") }) {
		t.Errorf("a step nobody declares leaves a guess: %q", got)
	}
}

// Every type on the way is in another file than the call. Editing any of them
// must move the link of the untouched caller, as a full scan would.
func TestJavaReturnTypeLinksFollowEditsAlongTheWay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaReturned)
	mustScan(t, root)
	for _, step := range []struct{ name, file, text, want string }{
		{"the last step returns another type", "Finder", "public abstract class Finder { abstract Landlords getOwners(); }", "Landlords.change 1.0"},
		{"back", "Finder", "public abstract class Finder { abstract Owners getOwners(); }", "Owners.change 1.0"},
		{"the middle type loses its parent", "Peers", "public abstract class Peers { }", ""},
		{"the middle type declares it", "Peers", "public abstract class Peers { abstract Landlords getOwners(); }", "Landlords.change 1.0"},
		{"the first step is renamed", "Context", "public interface Context { Peers peers(); }", ""},
		{"and is back", "Context", "public interface Context { Peers getPeers(); }", "Landlords.change 1.0"},
	} {
		writeTree(t, root, map[string]string{"java/shop/" + step.file + ".java": "package shop;\n" + step.text + "\n"})
		mustScan(t, root)
		for _, source := range []string{"Node.on", "Node.later"} {
			var sure []string
			for _, link := range callsOf(t, root, source) {
				if strings.HasSuffix(link, ".change 1.0") {
					sure = append(sure, link)
				}
			}
			if strings.Join(sure, ",") != step.want {
				t.Errorf("%s, %s: %q, want %q", step.name, source, sure, step.want)
			}
		}
	}
}

// A class hides its parent's member of the same name even when nothing in the
// repo is the type of its own.
func TestJavaMemberOfNoKnownTypeHidesTheParents(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"java/shop/Base.java":   "package shop;\npublic class Base {\n  protected Owners held;\n  protected Owners found() { return held; }\n}\n",
		"java/shop/Middle.java": "package shop;\npublic class Middle extends Base {\n  protected String held;\n  Owners found(int id) { return null; }\n  Landlords found(String name) { return null; }\n}\n",
		"java/shop/Leaf.java":   "package shop;\npublic class Leaf extends Middle {\n  void field() { held.change(); }\n  void method() { found(\"x\").change(); }\n}\n",
		"java/shop/Owners.java": javaReturned["java/shop/Owners.java"], "java/shop/Landlords.java": javaReturned["java/shop/Landlords.java"],
	})
	mustScan(t, root)
	for _, source := range []string{"Leaf.field", "Leaf.method"} {
		if got := callsOf(t, root, source); slices.Contains(got, "Owners.change 1.0") {
			t.Errorf("%s is bound through the hidden member of Base: %q", source, got)
		}
	}
}

// Two classes of one name keep their own members: the caller's package says
// which it uses.
func TestJavaMembersOfSameNamedClassesStayApart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, javaReturned)
	writeTree(t, root, map[string]string{
		"java/hire/Context.java": "package hire;\npublic interface Context { Landlords getPeers(); }\n",
	})
	mustScan(t, root)
	if got := callsOf(t, root, "Node.on"); !slices.Contains(got, "Owners.change 1.0") {
		t.Errorf("%q, want Owners.change", got)
	}
}
