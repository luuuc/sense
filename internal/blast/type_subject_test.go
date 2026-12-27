package blast_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luuuc/sense/internal/blast"
)

// shop wires a service the Spring way: everything holds the interface, nothing
// names BaseAssets. Dao.write is declared two interfaces above JpaAssetDao.
var shop = map[string]string{
	"src/main/java/shop/Dao.java":          "package shop;\npublic interface Dao { void write(); }\n",
	"src/main/java/shop/AssetDao.java":     "package shop;\npublic interface AssetDao extends Dao { }\n",
	"src/main/java/shop/JpaDao.java":       "package shop;\npublic abstract class JpaDao implements AssetDao { }\n",
	"src/main/java/shop/JpaAssetDao.java":  "package shop;\npublic class JpaAssetDao extends JpaDao { public void write() { } }\n",
	"src/main/java/shop/AssetService.java": "package shop;\npublic interface AssetService { void save(); }\n",
	"src/main/java/shop/BaseAssets.java":   "package shop;\npublic class BaseAssets implements AssetService {\n  private AssetDao dao;\n  public void save() { dao.write(); }\n}\n",
	"src/main/java/shop/CsvImport.java":    "package shop;\npublic class CsvImport {\n  private AssetService assets;\n  public void load() { assets.save(); }\n}\n",
	"src/main/java/shop/Audit.java":        "package shop;\npublic class Audit {\n  public Audit() { new Clock().start(); }\n}\n",
	"src/main/java/shop/Clock.java":        "package shop;\npublic class Clock { public void start() { } }\n",
	"src/main/java/shop/Desk.java":         "package shop;\npublic class Desk {\n  Audit held;\n  public void open() { new Audit(); }\n}\n",
	"src/test/java/shop/FakeAssets.java":   "package shop;\npublic class FakeAssets implements AssetService { public void save() { } }\n",
}

func TestBlastIsNotEmptyWhenOnlyTheTypeSaysWhoCalls(t *testing.T) {
	db, a := scanTree(t, shop)
	for subject, want := range map[string][]string{
		"BaseAssets":        {"CsvImport.load"},                    // through the interface of its method
		"JpaAssetDao.write": {"BaseAssets.save", "CsvImport.load"}, // declared two interfaces up
		"JpaAssetDao":       {"BaseAssets.save", "CsvImport.load"},
		"Audit.Audit":       {"Desk.open"},                // who creates it, not Desk, which holds one
		"Clock.start":       {"Audit.Audit", "Desk.open"}, // on through a constructor
		"FakeAssets":        nil,                          // production never runs a test's fake
	} {
		res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, subject)}, blast.Options{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range res.DirectCallers {
			got = append(got, c.Qualified)
		}
		for _, c := range res.IndirectCallers {
			got = append(got, c.Symbol.Qualified)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", subject, got, want)
		}
	}
}

// Error.Error is a method of a Go type, not its constructor: a conversion to
// the type does not call it.
func TestBlastOnAGoMethodNamedAsItsTypeIsNoConstructor(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"go.mod":  "module example.com/shop\n\ngo 1.22\n",
		"shop.go": "package shop\n\ntype Error string\n\nfunc (e Error) Error() string { return string(e) }\n\nfunc Fail() Error { return Error(\"no\") }\n",
	})
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "shop.Error.Error")}, blast.Options{})
	if err != nil || res.TotalAffected != 0 {
		t.Errorf("affected %d (%v), want none: %+v", res.TotalAffected, err, res.DirectCallers)
	}
}

// Every entity has HasID.id and all the code calls it, so a caller says next to
// nothing about one entity. A strategy has as many implementations and a single
// dispatcher, which does run each of them.
func TestBlastOnAClassSkipsAnInterfaceAllTheCodeUses(t *testing.T) {
	files := map[string]string{
		"src/main/java/shop/HasID.java":    "package shop;\npublic interface HasID { int id(); }\n",
		"src/main/java/shop/Step.java":     "package shop;\npublic interface Step { void perform(); }\n",
		"src/main/java/shop/Dispatch.java": "package shop;\npublic class Dispatch { void go(Step s) { s.perform(); } }\n",
	}
	for i := range 11 {
		files[fmt.Sprintf("src/main/java/shop/Entity%d.java", i)] = fmt.Sprintf("package shop;\npublic class Entity%d implements HasID, Step { public int id() { return 1; } public void perform() { } }\n", i)
		files[fmt.Sprintf("src/main/java/shop/Reader%d.java", i)] = fmt.Sprintf("package shop;\npublic class Reader%d { int read(HasID h) { return h.id(); } }\n", i)
	}
	db, a := scanTree(t, files)
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "Entity3")}, blast.Options{})
	if err != nil || res.TotalAffected != 1 || !hasCaller(res.DirectCallers, idOf(t, a, "Dispatch.go")) {
		t.Errorf("affected %d (%v), want Dispatch.go alone: %+v", res.TotalAffected, err, res.DirectCallers)
	}
	// With nothing else to say, the readers are better than "0 affected".
	files["src/main/java/shop/Alone.java"] = "package shop;\npublic class Alone implements HasID { public int id() { return 1; } }\n"
	db, a = scanTree(t, files)
	res, err = blast.Compute(context.Background(), db, []int64{idOf(t, a, "Alone")}, blast.Options{})
	if err != nil || res.TotalAffected != 11 {
		t.Errorf("affected %d (%v), want the 11 readers", res.TotalAffected, err)
	}
	// Asked about the method itself, they are the answer.
	res, err = blast.Compute(context.Background(), db, []int64{idOf(t, a, "Entity3.id")}, blast.Options{})
	if err != nil || res.TotalAffected != 11 {
		t.Errorf("affected %d (%v), want the 11 readers", res.TotalAffected, err)
	}
}

// When the list is full, a caller that may run the subject makes way for a
// class that certainly depends on it.
func TestBlastKeepsCertainDependentsOverInterfaceCallers(t *testing.T) {
	files := map[string]string{
		"src/main/java/shop/Saver.java":  "package shop;\npublic interface Saver { void save(); }\n",
		"src/main/java/shop/Base.java":   "package shop;\npublic class Base implements Saver { public void save() { } }\n",
		"src/main/java/shop/Zebra.java":  "package shop;\npublic class Zebra extends Base { }\n",
		"src/main/java/shop/Zipper.java": "package shop;\npublic class Zipper { Base held; }\n",
	}
	for i := range 6 {
		files[fmt.Sprintf("src/main/java/shop/Caller%d.java", i)] = fmt.Sprintf("package shop;\npublic class Caller%d { void go(Saver s) { s.save(); } }\n", i)
	}
	db, a := scanTree(t, files)
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, "Base")}, blast.Options{MaxResults: 3})
	if err != nil || len(res.DirectCallers) != 3 || res.TotalAffected != 8 {
		t.Fatalf("affected %d, shown %d (%v), want 8 and 3", res.TotalAffected, len(res.DirectCallers), err)
	}
	for _, name := range []string{"Zebra", "Zipper"} {
		if !hasCaller(res.DirectCallers, idOf(t, a, name)) {
			t.Errorf("%s is missing from %+v", name, res.DirectCallers)
		}
	}
}

// Each language names a constructor its own way, and links a creation to the
// class.
func TestBlastOnAConstructorShowsWhoCreatesTheClass(t *testing.T) {
	db, _ := scanTree(t, map[string]string{
		"py/till.py":   "class Till:\n    def __init__(self, cash):\n        self.cash = cash\n\n\ndef open_till():\n    return Till(1)\n",
		"cs/Safe.cs":   "namespace Shop {\n  public class Safe { public Safe(int size) { } }\n  public class Vault { public Safe Fit() { return new Safe(2); } }\n}\n",
		"php/Cart.php": "<?php\nnamespace App;\nclass Cart { public function __construct($id) { } }\nclass Desk { public function start() { return new Cart(1); } }\n",
	})
	for _, suffix := range []struct{ constructor, creator string }{
		{"Till.__init__", "open_till"}, {"Safe.Safe", "Vault.Fit"}, {"Cart\\__construct", "Desk\\start"},
	} {
		var id int64
		if err := db.QueryRow(`SELECT id FROM sense_symbols WHERE qualified LIKE '%' || ?`, suffix.constructor).Scan(&id); err != nil {
			t.Fatalf("%s: %v", suffix.constructor, err)
		}
		res, err := blast.Compute(context.Background(), db, []int64{id}, blast.Options{})
		if err != nil || len(res.DirectCallers) != 1 || !strings.HasSuffix(res.DirectCallers[0].Qualified, suffix.creator) {
			t.Errorf("%s: %+v (%v), want %s", suffix.constructor, res.DirectCallers, err, suffix.creator)
		}
	}
}

// A caller that names the interface is said to, whether the class or its method
// is asked about.
func TestBlastSaysWhichCallersGoThroughAnInterface(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Saver.java": "package shop;\npublic interface Saver { void save(); }\n",
		"src/main/java/shop/Base.java":  "package shop;\npublic class Base implements Saver { public void save() { } }\n",
		"src/main/java/shop/Users.java": "package shop;\npublic class Users { void plain(Base b) { b.save(); } void loose(Saver s) { s.save(); } }\n",
	})
	for _, subject := range []string{"Base", "Base.save"} {
		res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, subject)}, blast.Options{})
		if err != nil || len(res.DirectCallers) != 2 {
			t.Fatalf("%s: %+v (%v), want two callers", subject, res.DirectCallers, err)
		}
		if through := res.DirectThroughInterface; through[idOf(t, a, "Users.plain")] || !through[idOf(t, a, "Users.loose")] {
			t.Errorf("%s: through an interface %v, want Users.loose alone", subject, through)
		}
	}
}

// Half-edited code can have interfaces extending each other.
func TestBlastEndsOnAnInheritanceLoop(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Up.java":    "package shop;\npublic interface Up extends Down { void turn(); }\n",
		"src/main/java/shop/Down.java":  "package shop;\npublic interface Down extends Up { }\n",
		"src/main/java/shop/Wheel.java": "package shop;\npublic class Wheel implements Down { public void turn() { } }\n",
		"src/main/java/shop/Hand.java":  "package shop;\npublic class Hand { void go(Up up) { up.turn(); } }\n",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := blast.Compute(ctx, db, []int64{idOf(t, a, "Wheel")}, blast.Options{})
	if err != nil || !hasCaller(res.DirectCallers, idOf(t, a, "Hand.go")) {
		t.Errorf("%+v (%v), want Hand.go", res.DirectCallers, err)
	}
}
