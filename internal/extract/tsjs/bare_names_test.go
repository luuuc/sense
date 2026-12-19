package tsjs

import "testing"

// Decision 0003, clause 2: an untyped receiver calling a common name is not
// emitted (a match by name alone is junk), and neither is a call on a JS
// global, which has no symbol in the repo to bind. A type or an import is a
// witness, so those calls still emit.
func TestUnwitnessedCommonNamesAreNotEmitted(t *testing.T) {
	r := parseTS(t, `import * as store from './store';
class Repo {
  constructor(private readonly prisma: PrismaService) {}
  run(items, logger) {
    items.push(1);
    items.filter(x => x);
    logger.info("x");
    this.client.findMany();
    Date.now();
    JSON.parse("{}");
    store.get("k");
    this.prisma.findMany();
    items.rebuildIndex();
  }
}
`, "src/repo.ts")

	for _, gone := range []string{"items.push", "items.filter", "logger.info", "client.findMany", "Date.now", "JSON.parse"} {
		if findEdg(r, "Repo.run", gone, "calls") != nil {
			t.Errorf("unwitnessed call %s must not be emitted", gone)
		}
	}
	for _, kept := range []string{"store.get", "PrismaService.findMany", "items.rebuildIndex"} {
		if findEdg(r, "Repo.run", kept, "calls") == nil {
			t.Errorf("missing calls Repo.run -> %s; edges: %+v", kept, r.edges)
		}
	}
}
