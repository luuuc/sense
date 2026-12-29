package scan_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const (
	angularCart = `import { Component, inject } from '@angular/core';
import { PayService } from '@lib/pay';
@Component({ selector: 'app-cart', templateUrl: './cart.component.html' })
export class CartComponent extends ListComponent {
	private pay = inject(PayService);
	total = this.pay.sum(1);
	save() {}
}
`
	angularTemplate = `<app-row (picked)="save()"></app-row><app-header [n]="total"></app-header>
<b (click)="reload()">{{ missing }}</b><app-gone></app-gone><app-twin></app-twin>
`
)

func angularSelector(class, selector string) string {
	return "import { Component } from '@angular/core';\n@Component({ selector: '" + selector + "' })\nexport class " + class + " {}\n"
}

// From a template to its component, the class that one extends and the
// components it shows, and the same again when one side changes alone.
func TestAngularTemplateReachesItsComponentAndThoseItShows(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const class, template = "apps/web/cart/cart.component.ts", "apps/web/cart/cart.component.html"
	files := map[string]string{
		"package.json":                  `{"dependencies": {"@angular/core": "20"}}`,
		"tsconfig.json":                 `{"compilerOptions": {"paths": {"@lib/*": ["./libs/*"]}}}`,
		"libs/pay.ts":                   "import { Sums } from './sums';\nexport abstract class PayService extends Sums {}\n",
		"libs/sums.ts":                  "export abstract class Sums { abstract sum(n: number): number; }\n",
		"apps/web/pay.ts":               "import { PayService as Pay } from '../../libs/pay';\nexport class PayService extends Pay { sum(n: number) { return n; } }\n",
		"apps/web/list.component.ts":    "import { Component } from '@angular/core';\nexport class ListComponent { reload() {} save() {} }\n",
		"libs/row.component.ts":         angularSelector("RowComponent", "app-row"),
		"apps/web/header.component.ts":  angularSelector("WebHeader", "app-header"),
		"apps/desk/header.component.ts": angularSelector("DeskHeader", "app-header"),
		"apps/a/twin.component.ts":      angularSelector("TwinA", "app-twin"),
		"apps/b/twin.component.ts":      angularSelector("TwinB", "app-twin"),
		"apps/web/alone.component.html": "<app-row></app-row>",
		"apps/web/index.html":           "<app-row></app-row>",
		class:                           angularCart,
		template:                        angularTemplate,
	}
	writeTree(t, root, files)
	check := func(when, file string, want ...string) {
		t.Helper()
		var got []string
		for _, l := range fileLinks(t, root, file) {
			got = append(got, trimZero(l))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %s reaches\n%q\nwant\n%q", when, file, got, want)
		}
	}
	checkAll := func(when string) {
		t.Helper()
		mustScan(t, root)
		const from = "ng-template:" + template
		check(when, template,
			from+" calls "+class+" CartComponent.save 1",
			from+" calls apps/web/header.component.ts WebHeader 1",
			from+" calls apps/web/list.component.ts ListComponent.reload 1",
			from+" calls libs/row.component.ts RowComponent 1",
			from+" references "+class+" CartComponent.total 1")
		check(when, class,
			"CartComponent calls "+template+" "+from+" 1",
			"CartComponent calls "+class+" CartComponent.total 1",
			"CartComponent inherits apps/web/list.component.ts ListComponent 1",
			"CartComponent.total calls libs/sums.ts Sums.sum 1")
	}
	checkAll("first scan")
	for _, file := range []string{template, class, "libs/row.component.ts", "apps/web/list.component.ts", "libs/sums.ts"} {
		writeTree(t, root, map[string]string{file: files[file] + "\n"})
		checkAll("after a change to " + file)
	}
	check("no component beside it", "apps/web/alone.component.html")

	var other int
	if err := openSnapshotDB(t, root).QueryRow(`SELECT count(*) FROM sense_files WHERE path LIKE '%index.html'`).Scan(&other); err != nil || other != 0 {
		t.Errorf("HTML that is no template is in the index (%v)", err)
	}

	for _, file := range []string{class, template} {
		if err := os.Remove(filepath.Join(root, file)); err != nil {
			t.Fatal(err)
		}
		mustScan(t, root)
		check("without "+file, template)
	}
}
