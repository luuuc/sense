package scan_test

import "testing"

// The type a call is made on is in another file than the call, and so is the
// method: an edit to either changes what the index holds of an untouched file.
func TestTypesOfCallsFollowEditsElsewhere(t *testing.T) {
	java := func(body string) string { return "package shop;\npublic " + body + "\n" }
	before := map[string]string{
		"EntityService.java": java("interface EntityService { void delete(); }"),
		"AssetService.java":  java("interface AssetService extends EntityService { }"),
		"BoardService.java":  java("interface BoardService extends EntityService { }"),
		"Services.java":      java("class Services {\n  BoardService one() { return null; }\n}"),
		"Boards.java":        java("class Boards {\n  private Services services;\n  void drop() { services.one().delete(); }\n}"),
	}
	for name, step := range map[string]map[string]string{
		"another type is returned":     {"Services.java": java("class Services {\n  AssetService one() { return null; }\n}")},
		"any service is returned":      {"Services.java": java("class Services {\n  EntityService one() { return null; }\n}")},
		"the type declares the method": {"BoardService.java": java("interface BoardService extends EntityService { void delete(); }")},
		"the type moves":               {"BoardService.java": "", "Board.java": java("interface BoardService extends EntityService { }")},
		"the type goes":                {"BoardService.java": ""},
		"the caller also names any":    {"Boards.java": java("class Boards {\n  private Services services;\n  private EntityService any;\n  void drop() { services.one().delete(); any.delete(); }\n}")},
	} {
		t.Run(name, func(t *testing.T) { matchesARebuild(t, before, step, before) })
	}
}

// Which of two modules' BoardService a third module means is not known, so
// nothing is said of the type.
func TestTypeOfACallThatTwoModulesHaveIsNotKept(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"core/src/main/java/shop/EntityService.java": "package shop;\npublic interface EntityService { void delete(); }\n",
		"one/src/main/java/shop/BoardService.java":   "package shop;\npublic interface BoardService extends EntityService { }\n",
		"web/src/main/java/web/Boards.java":          "package web;\nimport shop.BoardService;\npublic class Boards {\n  private BoardService boards;\n  void drop() { boards.delete(); }\n}\n",
	}
	for _, want := range []int{1, 0} {
		root := t.TempDir()
		writeTree(t, root, files)
		mustScan(t, root)
		var got int
		if err := openSnapshotDB(t, root).QueryRow(`SELECT count(*) FROM sense_call_types`).Scan(&got); err != nil || got != want {
			t.Errorf("%d files: %d types (%v), want %d", len(files), got, err, want)
		}
		files["two/src/main/java/shop/BoardService.java"] = files["one/src/main/java/shop/BoardService.java"]
	}
}
