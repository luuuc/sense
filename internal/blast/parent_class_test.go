package blast_test

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"testing"

	"github.com/luuuc/sense/internal/blast"
	"github.com/luuuc/sense/internal/sqlite"
)

// An upgrade job written as a base class: Updater.run calls the method each
// job overrides, and nothing calls the override by name.
var javaUpdater = map[string]string{
	"src/main/java/shop/Updater.java":      "package shop;\npublic abstract class Updater {\n  public void run() { update(); }\n  protected abstract void update();\n}\n",
	"src/main/java/shop/PagedUpdater.java": "package shop;\npublic abstract class PagedUpdater extends Updater {\n  public void page() { update(); }\n}\n",
	"src/main/java/shop/AssetUpdater.java": "package shop;\npublic class AssetUpdater extends PagedUpdater {\n  private AssetDao dao;\n  protected void update() { dao.write(); }\n}\n",
	"src/main/java/shop/UserUpdater.java":  "package shop;\npublic class UserUpdater extends Updater {\n  protected void other() { super.update(); }\n  public void sync() { update(); }\n}\n",
	"src/main/java/shop/AssetDao.java":     "package shop;\npublic class AssetDao { public void write() { } }\n",
	"src/main/java/shop/Install.java":      "package shop;\npublic class Install {\n  private Updater updater;\n  public void perform() { updater.run(); }\n}\n",
}

func callersOf(t *testing.T, db *sql.DB, a *sqlite.Adapter, symbol string) (direct, all []string) {
	t.Helper()
	res, err := blast.Compute(context.Background(), db, []int64{idOf(t, a, symbol)}, blast.Options{MaxHops: 5, MinConfidence: 0.3})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	for _, c := range res.DirectCallers {
		direct = append(direct, c.Qualified)
	}
	all = slices.Clone(direct)
	for _, c := range res.IndirectCallers {
		all = append(all, c.Symbol.Qualified)
	}
	slices.Sort(all)
	return direct, all
}

// The base class is two levels up. UserUpdater calls the base method too, on
// itself: that never runs AssetUpdater's. PagedUpdater's call on itself may.
func TestBlastOnAnOverrideReachesTheParentClassCallers(t *testing.T) {
	db, a := scanTree(t, javaUpdater)
	direct, all := callersOf(t, db, a, "AssetUpdater.update")
	if !slices.Contains(direct, "Updater.run") || !slices.Equal(all, []string{"Install.perform", "PagedUpdater.page", "Updater.run"}) {
		t.Errorf("direct %v, all %v; want Updater.run direct, PagedUpdater.page, and Install.perform behind the first", direct, all)
	}
}

func TestBlastCrossesAParentClassOnTheWay(t *testing.T) {
	db, a := scanTree(t, javaUpdater)
	_, all := callersOf(t, db, a, "AssetDao.write")
	if want := []string{"AssetUpdater.update", "Install.perform", "PagedUpdater.page", "Updater.run"}; !slices.Equal(all, want) {
		t.Errorf("all %v, want %v", all, want)
	}
}

// Two overrides are reached in the same step. What a class between one of them
// and the parent calls on itself counts, whichever of the two comes first.
func TestBlastKeepsACallerThatOneOfTwoOverridesExplains(t *testing.T) {
	files := map[string]string{
		"src/main/java/shop/AuditUpdater.java": "package shop;\npublic class AuditUpdater extends Updater {\n  private AssetDao dao;\n  protected void update() { dao.write(); }\n}\n",
	}
	maps.Copy(files, javaUpdater)
	db, a := scanTree(t, files)
	_, all := callersOf(t, db, a, "AssetDao.write")
	if want := []string{"AssetUpdater.update", "AuditUpdater.update", "Install.perform", "PagedUpdater.page", "Updater.run"}; !slices.Equal(all, want) {
		t.Errorf("all %v, want %v", all, want)
	}
}

// A private method is not overridden: a call to it runs the parent's own.
func TestBlastDoesNotCrossAPrivateParentMethod(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Base.java":  "package shop;\npublic class Base {\n  public void run() { check(); }\n  private void check() { }\n}\n",
		"src/main/java/shop/Child.java": "package shop;\npublic class Child extends Base {\n  public void check() { }\n}\n",
	})
	if _, all := callersOf(t, db, a, "Child.check"); len(all) != 0 {
		t.Errorf("all %v, want none", all)
	}
}

// The parent's method calls the subject itself, so it depends on the subject
// and is listed, not only walked through.
func TestBlastListsAParentMethodThatCallsTheSubject(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Expression.java": "package shop;\npublic class Expression {\n  private Column column;\n  public void group() { column.group(); }\n}\n",
		"src/main/java/shop/Column.java":     "package shop;\npublic class Column extends Expression {\n  public void group() { }\n}\n",
		"src/main/java/shop/Query.java":      "package shop;\npublic class Query {\n  private Expression root;\n  public void run() { root.group(); }\n}\n",
	})
	if _, all := callersOf(t, db, a, "Column.group"); !slices.Equal(all, []string{"Expression.group", "Query.run"}) {
		t.Errorf("all %v, want Expression.group and Query.run", all)
	}
}

// In Ruby, Base.call and Mail#call are two methods, and a route names the one
// controller whose action it runs.
func TestBlastOnARubyOverride(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"config/routes.rb":                     "Rails.application.routes.draw do\n  get \"/admin\", to: \"admin#index\", as: :admin_home\nend\n",
		"app/controllers/admin_controller.rb":  "class AdminController\n  def show\n    index\n  end\n\n  def index\n  end\nend\n",
		"app/controllers/themes_controller.rb": "class ThemesController < AdminController\n  def index\n  end\nend\n",
		"app/actions/base.rb":                  "class ActionBase\n  def self.call\n  end\nend\n",
		"app/actions/mail.rb":                  "class MailAction < ActionBase\n  def call\n  end\nend\n",
		"app/actions/poll.rb":                  "class Poll\n  def run\n    ActionBase.call\n  end\nend\n",
	})
	if _, all := callersOf(t, db, a, "MailAction#call"); len(all) != 0 {
		t.Errorf("MailAction#call: %v, want none", all)
	}
	if _, all := callersOf(t, db, a, "AdminController#index"); !slices.Contains(all, "AdminController#show") || len(all) < 2 {
		t.Fatalf("fixture: a route and AdminController#show must reach AdminController#index, got %v", all)
	}
	if _, all := callersOf(t, db, a, "ThemesController#index"); !slices.Equal(all, []string{"AdminController#show"}) {
		t.Errorf("ThemesController#index: %v, want AdminController#show alone", all)
	}
}

// init is a constructor in Swift; in Java it is a method like any other.
func TestBlastCrossesAJavaMethodNamedInit(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Service.java": "package shop;\npublic abstract class Service {\n  public void start() { init(); }\n  protected void init() { }\n}\n",
		"src/main/java/shop/Mailer.java":  "package shop;\npublic class Mailer extends Service {\n  protected void init() { }\n}\n",
	})
	if _, all := callersOf(t, db, a, "Mailer.init"); !slices.Equal(all, []string{"Service.start"}) {
		t.Errorf("all %v, want Service.start", all)
	}
}

// Updater.update leads to the subject itself, so what runs it is affected, another
// child's call included. That AuditUpdater.update overrides it changes nothing.
func TestBlastKeepsTheCallersOfAnAffectedParentMethod(t *testing.T) {
	db, a := scanTree(t, map[string]string{
		"src/main/java/shop/Store.java":        "package shop;\npublic interface Store { void write(); }\n",
		"src/main/java/shop/DiskStore.java":    "package shop;\npublic class DiskStore implements Store {\n  private Disk disk;\n  public void write() { disk.flush(); }\n}\n",
		"src/main/java/shop/Disk.java":         "package shop;\npublic class Disk { public void flush() { } }\n",
		"src/main/java/shop/Updater.java":      "package shop;\npublic class Updater {\n  private Store store;\n  protected void update() { store.write(); }\n}\n",
		"src/main/java/shop/AuditUpdater.java": "package shop;\npublic class AuditUpdater extends Updater {\n  private DiskStore disk;\n  protected void update() { disk.write(); }\n}\n",
		"src/main/java/shop/UserUpdater.java":  "package shop;\npublic class UserUpdater extends Updater {\n  public void sync() { update(); }\n}\n",
	})
	if _, all := callersOf(t, db, a, "Disk.flush"); !slices.Equal(all, []string{"AuditUpdater.update", "DiskStore.write", "Updater.update", "UserUpdater.sync"}) {
		t.Errorf("all %v, want DiskStore.write, both updates and UserUpdater.sync", all)
	}
}
