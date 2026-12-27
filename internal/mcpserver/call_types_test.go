package mcpserver

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/mcpio"
)

// services share delete() through one generic interface, and each caller names
// the service it means.
func services() map[string]string {
	files := map[string]string{}
	for name, body := range map[string]string{
		"Audit":              "class Audit {\n  public void log() { }\n}",
		"EntityService":      "interface EntityService { void delete(); }",
		"AssetService":       "interface AssetService extends EntityService { }",
		"BoardService":       "interface BoardService extends EntityService { }",
		"AssetServiceImpl":   "class AssetServiceImpl implements AssetService {\n  private Audit audit;\n  public void delete() { audit.log(); }\n}",
		"BoardServiceImpl":   "class BoardServiceImpl implements BoardService {\n  public void delete() { }\n}",
		"AssetController":    "class AssetController {\n  private AssetService assets;\n  void deleteAsset() { assets.delete(); }\n}",
		"BoardController":    "class BoardController {\n  private BoardService boards;\n  void deleteBoard() { boards.delete(); }\n}",
		"BothController":     "class BothController {\n  private BoardService boards;\n  private AssetService assets;\n  void deleteBoth() { boards.delete(); assets.delete(); }\n}",
		"MixedController":    "class MixedController {\n  private BoardService boards;\n  private EntityService any;\n  void deleteMixed() { boards.delete(); any.delete(); }\n}",
		"RegistryController": "class RegistryController {\n  private EntityService any;\n  void deleteAny() { any.delete(); }\n}",
	} {
		files["src/main/java/"+name+".java"] = "package shop;\npublic " + body + "\n"
	}
	return files
}

// blastCallers scans files and returns the callers sense_blast lists, near and far.
func blastCallers(t *testing.T, files map[string]string, symbol string) []string {
	t.Helper()
	h := scannedHandlers(t, files)
	result, err := h.handleBlast(t.Context(), toolReq(map[string]any{"symbol": symbol}))
	if err != nil {
		t.Fatal(err)
	}
	var resp mcpio.BlastResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range resp.DirectCallers {
		out = append(out, c.Symbol)
	}
	for _, c := range resp.IndirectCallers {
		out = append(out, c.Symbol)
	}
	slices.Sort(out)
	return out
}

func dispatchNames(resp mcpio.GraphResponse) []string {
	var out []string
	for _, c := range resp.DispatchInferred {
		out = append(out, c.Symbol)
	}
	slices.Sort(out)
	return out
}

// Deleting a board never deletes an asset. A caller of both, one that may mean
// any service, and one whose service comes from a registry all may.
func TestCallersOfAnotherServiceAreLeftOut(t *testing.T) {
	want := []string{"AssetController.deleteAsset", "BothController.deleteBoth", "MixedController.deleteMixed", "RegistryController.deleteAny"}
	resp := scannedGraph(t, services(), map[string]any{"symbol": "AssetServiceImpl.delete", "direction": "callers"})
	if got := dispatchNames(resp); !slices.Equal(got, want) {
		t.Errorf("graph = %v, want %v", got, want)
	}
	if got := blastCallers(t, services(), "AssetServiceImpl.delete"); !slices.Equal(got, want) {
		t.Errorf("blast = %v, want %v", got, want)
	}
}

func TestCallersOfAnotherServiceAreLeftOutInLaterSteps(t *testing.T) {
	want := []string{"AssetController.deleteAsset", "BothController.deleteBoth", "MixedController.deleteMixed", "RegistryController.deleteAny"}
	resp := scannedGraph(t, services(), map[string]any{"symbol": "Audit.log", "direction": "callers", "depth": 2})
	if got := layerCallers(resp, 2); !slices.Equal(got, want) {
		t.Errorf("graph step 2 = %v, want %v", got, want)
	}
	want = append([]string{"AssetController.deleteAsset", "AssetServiceImpl.delete"}, want[1:]...)
	if got := blastCallers(t, services(), "Audit.log"); !slices.Equal(got, want) {
		t.Errorf("blast = %v, want %v", got, want)
	}
}

// Asked about the whole class, the answer covers its methods the same way.
func TestCallersOfAnotherServiceAreLeftOutForAWholeClass(t *testing.T) {
	got := blastCallers(t, services(), "AssetServiceImpl")
	if slices.Contains(got, "BoardController.deleteBoard") || !slices.Contains(got, "AssetController.deleteAsset") {
		t.Errorf("blast = %v, want AssetController.deleteAsset and not BoardController.deleteBoard", got)
	}
}

// ModelDao gets save from its parent class and the type it is called on from
// elsewhere: the two only meet in the class itself.
func TestACallReachesAMethodInheritedFromAnotherParent(t *testing.T) {
	files := map[string]string{}
	for name, body := range map[string]string{
		"Dao":       "interface Dao { void save(); }",
		"ModelDao":  "interface ModelDao extends Dao { }",
		"OtherDao":  "interface OtherDao extends Dao { }",
		"JpaDao":    "abstract class JpaDao implements Dao {\n  public void save() { }\n}",
		"JpaModel":  "class JpaModel extends JpaDao implements ModelDao { }",
		"OtherImpl": "class OtherImpl implements OtherDao {\n  public void save() { }\n}",
		"Models":    "class Models {\n  private ModelDao dao;\n  void store() { dao.save(); }\n}",
		"Others":    "class Others {\n  private OtherDao dao;\n  void store() { dao.save(); }\n}",
	} {
		files["src/main/java/"+name+".java"] = "package shop;\npublic " + body + "\n"
	}
	want := []string{"Models.store"}
	resp := scannedGraph(t, files, map[string]any{"symbol": "JpaDao.save", "direction": "callers"})
	if got := dispatchNames(resp); !slices.Equal(got, want) {
		t.Errorf("graph = %v, want %v", got, want)
	}
	if got := blastCallers(t, files, "JpaDao.save"); !slices.Equal(got, want) {
		t.Errorf("blast = %v, want %v", got, want)
	}
}

// Two services lead to the shared interface at different steps: what the first
// leaves out, the second finds.
func TestBlastCrossesAnInterfaceAgainForALaterService(t *testing.T) {
	files := maps.Clone(services())
	files["src/main/java/BoardServiceImpl.java"] = "package shop;\npublic class BoardServiceImpl implements BoardService {\n  private AssetServiceImpl assets;\n  public void delete() { assets.delete(); }\n}\n"
	if got := blastCallers(t, files, "AssetServiceImpl.delete"); !slices.Contains(got, "BoardController.deleteBoard") {
		t.Errorf("blast = %v, want BoardController.deleteBoard: deleting a board deletes its assets", got)
	}
}
