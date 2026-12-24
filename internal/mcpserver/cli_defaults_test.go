package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	mcp "github.com/mark3labs/mcp-go/mcp"

	"github.com/luuuc/sense/internal/cli"
	"github.com/luuuc/sense/internal/mcpio"
	"github.com/luuuc/sense/internal/model"
	"github.com/luuuc/sense/internal/profile"
)

// seedDefaultsFixture extends the handler fixture so that every default
// changes the answer: a call chain longer than any default hop count, a caller
// whose edge is too weak to survive a high blast floor, and a
// convention too rare to clear the strength floor.
func seedDefaultsFixture(t *testing.T) *handlers {
	t.Helper()
	h := setupHandlerFixture(t)
	ctx := context.Background()
	f := model.File{Path: "chain/chain.rb", Language: "ruby", Hash: "chain", IndexedAt: time.Now()}
	fid, err := h.adapter.WriteFile(ctx, &f)
	if err != nil {
		t.Fatal(err)
	}
	line := 0
	symbol := func(name, kind string) int64 {
		line += 10
		id, err := h.adapter.WriteSymbol(ctx, &model.Symbol{
			FileID: fid, Name: name, Qualified: "chain." + name,
			Kind: model.SymbolKind(kind), LineStart: line, LineEnd: line + 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	edge := func(source, target int64, kind model.EdgeKind, confidence float64) {
		if _, err := h.adapter.WriteEdge(ctx, &model.Edge{
			SourceID: &source, TargetID: target, Kind: kind, FileID: fid, Confidence: confidence,
		}); err != nil {
			t.Fatal(err)
		}
	}

	callee := symbol("Link0", "function")
	edge(symbol("Unsure", "function"), callee, model.EdgeCalls, 0.5)
	for i := 1; i <= 8; i++ {
		caller := symbol(fmt.Sprintf("Link%d", i), "function")
		edge(caller, callee, model.EdgeCalls, 1.0)
		callee = caller
	}

	base := symbol("Rare", "class")
	for i := range 40 {
		id := symbol(fmt.Sprintf("Plain%d", i), "class")
		if i < 5 {
			edge(id, base, model.EdgeInherits, 1.0)
		}
	}
	return h
}

// TestCLIUsesMCPDefaults asks both surfaces the same question with no optional
// argument and compares what comes back. The control arguments override one
// default: they must give a different answer, or the case would pass whatever
// that default was.
func TestCLIUsesMCPDefaults(t *testing.T) {
	type handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
	h := seedDefaultsFixture(t)

	for _, tc := range []struct {
		name    string
		run     func([]string, cli.IO) int
		args    []string
		control []string
		handle  handler
		mcpArgs map[string]any
		answer  func(*testing.T, []byte) []string
	}{
		{
			name: "blast", run: cli.RunBlast, args: []string{"chain.Link0"},
			control: []string{"--min-confidence", "0.7"},
			handle:  h.handleBlast, mcpArgs: map[string]any{"symbol": "chain.Link0"},
			answer: blastAnswer,
		},
		{
			name: "blast hops", run: cli.RunBlast, args: []string{"chain.Link0"},
			control: []string{"--max-hops", "3"},
			handle:  h.handleBlast, mcpArgs: map[string]any{"symbol": "chain.Link0"},
			answer: blastAnswer,
		},
		{
			name: "graph callers", run: cli.RunGraph, args: []string{"chain.Link0", "--direction", "callers"},
			control: []string{"--depth", "1"},
			handle:  h.handleGraph, mcpArgs: map[string]any{"symbol": "chain.Link0", "direction": "callers"},
			answer: graphAnswer,
		},
		{
			name: "graph both", run: cli.RunGraph, args: []string{"chain.Link4"},
			control: []string{"--depth", "2"},
			handle:  h.handleGraph, mcpArgs: map[string]any{"symbol": "chain.Link4"},
			answer: graphAnswer,
		},
		{
			name: "conventions", run: cli.RunConventions,
			control: []string{"--min-strength", "0"},
			handle:  h.handleConventions, answer: conventionsAnswer,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCLI := func(extra ...string) []string {
				var stdout, stderr bytes.Buffer
				args := slices.Concat(tc.args, extra, []string{"--json"})
				if code := tc.run(args, cli.IO{Stdout: &stdout, Stderr: &stderr, Dir: h.dir}); code != cli.ExitSuccess {
					t.Fatalf("cli %v: exit %d: %s", args, code, stderr.String())
				}
				return tc.answer(t, stdout.Bytes())
			}

			clear(h.seenSymbols)
			req := mcp.CallToolRequest{}
			req.Params.Arguments = tc.mcpArgs
			result, err := tc.handle(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			fromMCP := tc.answer(t, []byte(result.Content[0].(mcp.TextContent).Text))

			if got := runCLI(); !slices.Equal(got, fromMCP) {
				t.Errorf("answers differ\ncli: %v\nmcp: %v", got, fromMCP)
			}
			if got := runCLI(tc.control...); slices.Equal(got, fromMCP) {
				t.Errorf("control %v gives the default answer too, so this case proves nothing: %v", tc.control, got)
			}
		})
	}
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, raw)
	}
	return v
}

func blastAnswer(t *testing.T, raw []byte) []string {
	resp := decode[mcpio.BlastResponse](t, raw)
	var out []string
	for _, c := range resp.DirectCallers {
		out = append(out, "direct "+c.Symbol)
	}
	for _, c := range resp.IndirectCallers {
		out = append(out, fmt.Sprintf("hop %d %s", c.Hops, c.Symbol))
	}
	slices.Sort(out)
	return append(out, fmt.Sprintf("total %d", resp.TotalAffected))
}

func graphAnswer(t *testing.T, raw []byte) []string {
	resp := decode[mcpio.GraphResponse](t, raw)
	var out []string
	add := func(depth int, edges mcpio.GraphEdges) {
		for _, e := range edges.CalledBy {
			out = append(out, fmt.Sprintf("depth %d caller %s", depth, e.Symbol))
		}
		for _, e := range edges.Calls {
			out = append(out, fmt.Sprintf("depth %d callee %s", depth, e.Symbol))
		}
	}
	add(1, resp.Edges)
	for _, layer := range resp.Layers {
		add(layer.Depth, layer.Edges)
	}
	slices.Sort(out)
	return out
}

func conventionsAnswer(t *testing.T, raw []byte) []string {
	resp := decode[mcpio.ConventionsResponse](t, raw)
	var out []string
	for _, c := range resp.Conventions {
		out = append(out, fmt.Sprintf("%s: %s", c.Category, c.Description))
	}
	slices.Sort(out)
	return out
}

// TestToolDescriptionsStateRealDefaults keeps the parameter text the AI reads
// in step with the defaults the handlers use.
func TestToolDescriptionsStateRealDefaults(t *testing.T) {
	d := profile.DefaultParams()
	for _, tc := range []struct {
		tool  mcp.Tool
		param string
		want  string
	}{
		{blastTool(), "max_hops", fmt.Sprintf("(default %d)", d.BlastMaxHops)},
		{blastTool(), "min_confidence", fmt.Sprintf("(default %g,", d.BlastMinConfidence)},
		{conventionsTool(), "min_strength", fmt.Sprintf("(default %g)", d.ConventionsMinStrength)},
		{graphTool(), "min_confidence", fmt.Sprintf("(default %g)", mcpio.GraphConfidenceFloor)},
		{graphTool(), "depth", fmt.Sprintf("(default %d, or %d when direction is callers)",
			mcpio.DefaultGraphDepth(model.DirectionBoth), mcpio.DefaultGraphDepth(model.DirectionCallers))},
	} {
		t.Run(tc.tool.Name+" "+tc.param, func(t *testing.T) {
			prop, _ := tc.tool.InputSchema.Properties[tc.param].(map[string]any)
			text, _ := prop["description"].(string)
			if !strings.Contains(text, tc.want) {
				t.Errorf("description = %q, want it to state %q", text, tc.want)
			}
		})
	}
}
