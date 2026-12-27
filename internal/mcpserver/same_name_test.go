package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/mcpio"
)

// sameName is a Java service and the web client's copy of it. The Java one has
// javaCalls callers, the copy webCalls.
func sameName(javaCalls, webCalls int) map[string]string {
	java := "package shop;\npublic class Admin {\n  private AssetService assets;\n"
	for i := range javaCalls {
		java += fmt.Sprintf("  void m%d() { assets.saveAsset(); }\n", i)
	}
	web := "import { AssetService } from './asset.service';\nexport class Page {\n  constructor(private assets: AssetService) {}\n"
	for i := range webCalls {
		web += fmt.Sprintf("  p%d() { this.assets.saveAsset(); }\n", i)
	}
	return map[string]string{
		"src/main/java/AssetService.java": "package shop;\npublic class AssetService {\n  public void saveAsset() { }\n}\n",
		"src/main/java/Admin.java":        java + "}\n",
		"ui/asset.service.ts":             "export class AssetService {\n  saveAsset() { }\n}\n",
		"ui/page.ts":                      web + "}\n",
	}
}

func TestAnAnswerForTheDominantNameNamesTheOther(t *testing.T) {
	h := scannedHandlers(t, sameName(30, 4))
	args := toolReq(map[string]any{"symbol": "AssetService.saveAsset"})
	graph, err := h.handleGraph(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	blast, err := h.handleBlast(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var g mcpio.GraphResponse
	var b mcpio.BlastResponse
	if err := json.Unmarshal([]byte(resultText(t, graph)), &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(resultText(t, blast)), &b); err != nil {
		t.Fatal(err)
	}
	if g.Symbol.File != "src/main/java/AssetService.java" || len(b.DirectCallers) == 0 && b.TotalAffected == 0 {
		t.Errorf("graph answers for %q, blast has %d affected", g.Symbol.File, b.TotalAffected)
	}
	for tool, others := range map[string][]string{"graph": g.OtherMatches, "blast": b.OtherMatches} {
		if len(others) != 1 || !strings.Contains(others[0], "ui/asset.service.ts:2") {
			t.Errorf("%s: other_matches = %v, want the web client's", tool, others)
		}
	}
}

func TestACloseSecondOfTheSameNameIsStillAsked(t *testing.T) {
	result, err := scannedHandlers(t, sameName(12, 4)).handleGraph(context.Background(), toolReq(map[string]any{"symbol": "AssetService.saveAsset"}))
	if err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, result); !strings.Contains(text, `"ambiguous": true`) {
		t.Errorf("answered instead of asking: %s", text)
	}
}

// Two methods that only share their last name are different things: a longer
// name picks one, so the agent is asked unless the second has next to nothing.
func TestADifferentFullNameWithCallersIsStillAsked(t *testing.T) {
	files := sameName(30, 0)
	delete(files, "ui/asset.service.ts")
	delete(files, "ui/page.ts")
	files["src/main/java/Shelf.java"] = "package shop;\npublic class Shelf {\n  public void saveAsset() { }\n}\n"
	files["src/main/java/Clerk.java"] = "package shop;\npublic class Clerk {\n  private Shelf shelf;\n  void a() { shelf.saveAsset(); }\n  void b() { shelf.saveAsset(); }\n  void c() { shelf.saveAsset(); }\n}\n"
	result, err := scannedHandlers(t, files).handleGraph(context.Background(), toolReq(map[string]any{"symbol": "saveAsset"}))
	if err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, result); !strings.Contains(text, `"ambiguous": true`) {
		t.Errorf("answered instead of asking: %s", text)
	}
}

func TestOnlyTheFirstFewOtherMatchesAreListed(t *testing.T) {
	files := sameName(30, 0)
	for i := range 5 {
		files[fmt.Sprintf("ui%d/asset.service.ts", i)] = files["ui/asset.service.ts"]
	}
	result, err := scannedHandlers(t, files).handleGraph(context.Background(), toolReq(map[string]any{"symbol": "AssetService.saveAsset"}))
	if err != nil {
		t.Fatal(err)
	}
	var resp mcpio.GraphResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	if n := len(resp.OtherMatches); n != otherMatchesCap+1 || resp.OtherMatches[n-1] != "and 3 more" {
		t.Errorf("other_matches = %v, want three and a count", resp.OtherMatches)
	}
}
