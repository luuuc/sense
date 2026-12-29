package scan_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const nextRouteFile = "import { withAuth } from '@/lib/auth'\nimport { listItems } from '@/lib/items'\n\nexport const GET = withAuth(async () => Response.json(await listItems()))\n"

// From a library function to the page that requests the route running it, and
// back again when the route changes and the page does not.
func TestNextPageReachesTheLibraryThroughItsRoute(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"tsconfig.json":           `{"compilerOptions": {"baseUrl": ".", "paths": {"@/*": ["./*"]}}}`,
		"lib/auth.ts":             "export const withAuth = (handler: any) => handler\n",
		"lib/items.ts":            "export async function listItems() { return [] }\n",
		"lib/actions.ts":          "'use server'\nimport { client } from './client'\nimport { listItems } from './items'\n\nexport const refresh = client.action(async () => { await listItems() })\n",
		"app/api/items/route.ts":  nextRouteFile,
		"app/items/page.tsx":      "import useSWR from 'swr'\n\nexport function Items() {\n  useSWR('/api/items')\n  return null\n}\n",
		"app/items/refresh.tsx":   "import { refresh } from '@/lib/actions'\n\nexport function Refresh() {\n  return <form action={refresh} />\n}\n",
		"app/api/other/helper.ts": "export function other() {}\n",
	})
	mustScan(t, root)
	want := func(source string, targets ...string) {
		t.Helper()
		if got := callsOf(t, root, source); !slices.Equal(got, targets) {
			t.Errorf("%s calls %q, want %q", source, got, targets)
		}
	}
	want("GET", "listItems 1.0", "withAuth 1.0")
	want("refresh", "listItems 1.0")
	want("Items", "GET 0.9")
	want("Refresh", "refresh 1.0")

	route := filepath.Join(root, "app/api/items/route.ts")
	if err := os.Remove(route); err != nil {
		t.Fatal(err)
	}
	mustScan(t, root)
	want("Items")
	writeTree(t, root, map[string]string{"app/api/items/route.ts": nextRouteFile})
	mustScan(t, root)
	want("Items", "GET 0.9")
}
