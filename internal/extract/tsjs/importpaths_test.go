package tsjs

import "testing"

const importingSource = `import { PaymentsService } from './payments.service';
import { Helper as H } from '../util/helper';
import * as fmt from './fmt';
import Default from './def';
import { Injectable } from '@nestjs/common';

@Injectable()
export class OrdersService extends H {
  constructor(private readonly payments: PaymentsService) {}
  charge() {
    this.payments.capture();
    fmt.money(1);
    new Default();
    H.make();
    Injectable();
    local();
  }
}
`

// Every edge whose target starts with an imported name carries the module
// (a relative one as a `./`-prefixed repo path) and the name inside it; the written target text
// is left alone so a miss degrades to the old lane.
func TestRelativeImportsAnnotateEdges(t *testing.T) {
	r := parseTS(t, importingSource, "src/orders/orders.service.ts")

	cases := []struct{ source, target, kind, path, inPkg string }{
		{"OrdersService", "PaymentsService", "composes", "./src/orders/payments.service", "PaymentsService"},
		{"OrdersService.charge", "PaymentsService.capture", "calls", "./src/orders/payments.service", "PaymentsService.capture"},
		{"OrdersService", "H", "inherits", "./src/util/helper", "Helper"},
		{"OrdersService.charge", "fmt.money", "calls", "./src/orders/fmt", "money"},
		{"OrdersService.charge", "Default", "calls", "./src/orders/def", "Default"},
		{"OrdersService.charge", "H.make", "calls", "./src/util/helper", "Helper.make"},
	}
	for _, c := range cases {
		e := findEdg(r, c.source, c.target, c.kind)
		if e == nil {
			t.Errorf("missing %s %s -> %s; edges: %+v", c.kind, c.source, c.target, r.edges)
			continue
		}
		if e.TargetImportPath != c.path || e.TargetInPackage != c.inPkg {
			t.Errorf("%s -> %s annotated (%q, %q), want (%q, %q)", c.source, c.target, e.TargetImportPath, e.TargetInPackage, c.path, c.inPkg)
		}
	}
	// A bare specifier is carried as written; the resolver maps or drops it.
	if e := findEdg(r, "OrdersService.charge", "Injectable", "calls"); e == nil || e.TargetImportPath != "@nestjs/common" || e.TargetInPackage != "Injectable" {
		t.Errorf("Injectable annotation = %+v, want (@nestjs/common, Injectable)", e)
	}
	if e := findEdg(r, "OrdersService.charge", "local", "calls"); e == nil || e.TargetImportPath != "" {
		t.Errorf("a local call must stay unannotated, got %+v", e)
	}
}

func TestImportEscapingTheRootIsNotAnnotated(t *testing.T) {
	r := parseTS(t, `import { X } from '../../x';
import * as ns from './ns';
function f() { X(); ns(); }
`, "a/b.ts")
	for _, target := range []string{"X", "ns"} {
		e := findEdg(r, "f", target, "calls")
		if e == nil {
			t.Fatalf("missing calls f -> %s", target)
		}
		if e.TargetImportPath != "" {
			t.Errorf("%s annotated %q, want none", target, e.TargetImportPath)
		}
	}
}

// A barrel's re-exports carry the module they forward to: `export *` as the
// name "*", each named one as its own imports edge (exported name as target,
// original name inside the module).
func TestBarrelReexportsAreAnnotated(t *testing.T) {
	r := parseTS(t, `import { B } from './b';
export * from './a';
export { B, C as D } from './b';
export { default as E } from './e';
export * from '@app/shared';
`, "src/lib/index.ts")

	cases := []struct{ target, path, inPkg string }{
		{"./a", "./src/lib/a", "*"},
		{"@app/shared", "@app/shared", "*"},
		{"B", "./src/lib/b", "B"},
		{"D", "./src/lib/b", "C"},
		{"E", "./src/lib/e", "default"},
	}
	for _, c := range cases {
		e := findEdg(r, "", c.target, "imports")
		if e == nil {
			t.Errorf("missing imports -> %s; edges: %+v", c.target, r.edges)
			continue
		}
		if e.TargetImportPath != c.path || e.TargetInPackage != c.inPkg {
			t.Errorf("imports -> %s annotated (%q, %q), want (%q, %q)", c.target, e.TargetImportPath, e.TargetInPackage, c.path, c.inPkg)
		}
	}
}

// `import fs = require("fs")` carries no `from` source, so nothing it binds is
// annotated with an import path.
func TestImportRequireIsNotAnnotated(t *testing.T) {
	r := parseTS(t, "import fs = require(\"fs\");\nexport function f() { fs.readFileSync(\"x\"); }\n", "a.ts")
	for _, e := range r.edges {
		if e.TargetImportPath != "" {
			t.Errorf("edge %s -> %s annotated with %q", e.SourceQualified, e.TargetQualified, e.TargetImportPath)
		}
	}
}
