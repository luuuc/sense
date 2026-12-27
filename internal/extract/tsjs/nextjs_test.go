package tsjs

import (
	"slices"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func parseTSX(t *testing.T, src, path string) *recorder {
	t.Helper()
	p := sitter.NewParser()
	defer p.Close()
	ex := TSX{}
	if err := p.SetLanguage(ex.Grammar()); err != nil {
		t.Fatalf("SetLanguage: %v", err)
	}
	tree := p.Parse([]byte(src), nil)
	defer tree.Close()
	r := &recorder{}
	if err := ex.Extract(tree, []byte(src), path, r); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	return r
}

// callsFrom lists the targets a symbol calls, in the order they are emitted.
func callsFrom(r *recorder, source string) []string {
	var out []string
	for _, e := range r.edges {
		if e.SourceQualified == source && e.Kind == "calls" {
			out = append(out, e.TargetQualified)
		}
	}
	slices.Sort(out)
	return out
}

func wantCalls(t *testing.T, r *recorder, source string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := callsFrom(r, source); !slices.Equal(got, want) {
		t.Errorf("%s calls %q, want %q", source, got, want)
	}
}

// A const whose value wraps a function stands for that function: the calls
// inside are its own, and it calls the wrapper.
func TestWrappedConstOwnsTheFunctionInside(t *testing.T) {
	r := parseTS(t, `import { withWorkspace } from "@/lib/auth";
import { listItems } from "@/lib/items";

export const GET = withWorkspace(async ({ workspace }) => {
  return listItems(workspace.id);
}, { role: "member" });
export const POST = withLog(withWorkspace(async function () { return saveItem(); }));
export const save = client.schema(shape).action(async () => { await saveItem(); });
export const useStore = create(persist((set) => ({ clear: () => reset(set) })));

export const plain = buildPlain(limit());
export const table = { a: 1 };
`, "app/api/items/route.ts")
	wantCalls(t, r, "GET", "withWorkspace", "listItems")
	wantCalls(t, r, "POST", "withLog", "withWorkspace", "saveItem")
	wantCalls(t, r, "useStore", "create", "persist", "reset")
	wantCalls(t, r, "plain")
	if got := callsFrom(r, "save"); !slices.Contains(got, "saveItem") {
		t.Errorf("save calls %q, want saveItem among them", got)
	}
	if e := findEdg(r, "GET", "listItems", "calls"); e == nil || e.TargetImportPath != "@/lib/items" {
		t.Errorf("the call inside the wrapper lost its import: %+v", e)
	}
}

// A route factory takes its functions by name or in one object of options. The
// const owns what is written there and references what is named there.
func TestWrappedConstReferencesWhatItIsGiven(t *testing.T) {
	r := parseTS(t, `import { withAuth, defineRoute } from "@/lib/api";
import { contract } from "@/lib/contracts";
import { readStatus } from "@/lib/status";

const limits = { max: 3 };
function present() {}
const present2 = () => {};

export const GET = defineRoute({
  contract,
  limits,
  present,
  useCase: readStatus,
  errors: unknownName,
  deep: { useCase: tooDeep },
  mapInput: () => toInput(),
  async onError() { report(); },
});
export const POST = withLog(withAuth(readStatus), present2);
export const n = buildPlain(3, "x");
`, "app/api/status/route.ts")
	references := func(source string) []string {
		var out []string
		for _, e := range r.edges {
			if e.SourceQualified == source && e.Kind == "references" {
				out = append(out, e.TargetQualified)
			}
		}
		slices.Sort(out)
		return out
	}
	wantCalls(t, r, "GET", "defineRoute", "toInput", "report")
	if got, want := references("GET"), []string{"contract", "limits", "present", "readStatus"}; !slices.Equal(got, want) {
		t.Errorf("GET references %q, want %q", got, want)
	}
	wantCalls(t, r, "POST", "withLog", "withAuth")
	if got, want := references("POST"), []string{"present2", "readStatus"}; !slices.Equal(got, want) {
		t.Errorf("POST references %q, want %q", got, want)
	}
	wantCalls(t, r, "n")
	if e := findEdg(r, "GET", "readStatus", "references"); e == nil || e.TargetImportPath != "@/lib/status" || e.Confidence != 0.9 {
		t.Errorf("the named use case lost its import or its confidence: %+v", e)
	}
}

func TestWrappedConstStopsOnAnEmitError(t *testing.T) {
	src := `import { run } from "./run";
const limits = { max: 3 };
export const GET = defineRoute({ limit: limits, useCase: run }, () => load());`
	for edges := range 3 { // the reference, the wrapper, the call written inside
		if err := parseWithEmitter(t, src, &failAfter{symbolsLeft: 100, edgesLeft: edges}); err == nil {
			t.Errorf("an error after %d edges was swallowed", edges)
		}
	}
}

// A form, a button or a hook that is given a server action runs it.
func TestServerActionGivenAsAValue(t *testing.T) {
	r := parseTSX(t, `import { createOrder, dropOrder } from "./actions";

async function archive() {}
const restore = async () => {};

export function OrderForm({ onDone, id }) {
  const [state, run] = useActionState(createOrder, null);
  const { execute } = useAction(dropOrder, { onSuccess: onDone });
  async function local() {}
  return (
    <form action={createOrder.bind(null, id)}>
      <button formAction={archive} onClick={dropOrder}>a</button>
      <button formAction={restore}>b</button>
      <button formAction={local}>c</button>
      <button formAction={pick(id)}>d</button>
      <button formAction={pick.apply(null, id)}>e</button>
      <form action="/search" /><form action /><form action={state.next} />
    </form>
  );
}
`, "app/orders/form.tsx")
	for _, target := range []string{"createOrder", "dropOrder", "archive", "restore"} {
		if findEdg(r, "OrderForm", target, "calls") == nil {
			t.Errorf("missing OrderForm -> %s", target)
		}
	}
	for _, target := range []string{"local", "state.next"} {
		if e := findEdg(r, "OrderForm", target, "calls"); e != nil {
			t.Errorf("a value with no symbol got an edge: %+v", e)
		}
	}
}

// A request names a route by its method and path. A path or a method that is
// not written on the spot links to nothing.
func TestRequestsNameTheirRoute(t *testing.T) {
	r := parseTSX(t, "import useSWR from 'swr';\n"+
		"export function Reads({ id, q, on }) {\n"+
		"  useSWR(`/api/links/${id}?workspaceId=${q}`, fetcher);\n"+
		"  useSWR(id && `/api/links${q}`, fetcher);\n"+
		"  useSWR(on ? (`/api/tags/`) : null, fetcher);\n"+
		"  useSWRInfinite(() => '/api/pages#top', fetcher);\n"+
		"  useSWR(q, fetcher);\n"+
		"}\n"+
		"export async function Writes({ id, how, opts, method }) {\n"+
		"  await fetch('/api/orders', { headers: {}, method: 'post' });\n"+
		"  await fetch(`/api/orders/${id}`);\n"+
		"  await fetch('/api/plain', { cache: 'no-store' });\n"+
		"  await fetch('/api/a', { method: how });\n"+
		"  await fetch('/api/b', { method });\n"+
		"  await fetch('/api/c', opts);\n"+
		"  await fetch('/api/d', { ...opts });\n"+
		"  await fetch(`https://example.com/api/${id}`);\n"+
		"  await fetch(`${how}/api/e`);\n"+
		"  await fetch(`/api/v${id}/f`);\n"+
		"  await fetch(`/api/${id}-g/h`);\n"+
		"  await fetch('');\n"+
		"  await fetch();\n"+
		"}\n", "app/orders/page.tsx")
	routes := func(source string) []string {
		return slices.DeleteFunc(callsFrom(r, source), func(s string) bool { return s[:4] != "next" })
	}
	want := []string{"next-route:GET /api/links", "next-route:GET /api/links/*", "next-route:GET /api/pages", "next-route:GET /api/tags"}
	if got := routes("Reads"); !slices.Equal(got, want) {
		t.Errorf("Reads requests %q, want %q", got, want)
	}
	want = []string{"next-route:GET /api/orders/*", "next-route:GET /api/plain", "next-route:POST /api/orders"}
	if got := routes("Writes"); !slices.Equal(got, want) {
		t.Errorf("Writes requests %q, want %q", got, want)
	}
}
