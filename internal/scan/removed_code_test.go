package scan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/luuuc/sense/internal/scan"
)

// A link goes when the code that made it goes, on both kinds of update, even
// when that code is in another file than the link.
func TestLinksOfRemovedCodeGo(t *testing.T) {
	useFakeEmbedder(t)
	const (
		user    = "app/models/user.rb"
		message = "app/models/message.rb"
		macro   = "lib/acts_as_attachable.rb"
	)
	for _, tc := range []struct{ name, file, text, link string }{
		{"superclass", user, "class User\n  has_many :orders\nend\n", "link inherits " + user + " User -> app/models/application_record.rb"},
		{"association", user, "class User < ApplicationRecord\nend\n", "link composes " + user + " User -> app/models/order.rb"},
		{"macro call", message, "class Message < ApplicationRecord\nend\n", "link composes " + message + " Message -> app/models/attachment.rb"},
		{"class named in the macro", macro, "module Attachable\n  def acts_as_attachable\n  end\nend\n", "link composes " + message + " Message -> app/models/attachment.rb"},
		{"interface method", "go/store/store.go", "package store\n\ntype Store interface {\n\tGet(id int) string\n\tDrop()\n}\n", "link inherits go/mem/mem.go mem.Mem -> go/store/store.go"},
	} {
		for how, update := range map[string]func(*randomTree){"scan": (*randomTree).updateByScan, "live": (*randomTree).updateLive} {
			t.Run(tc.name+" by "+how, func(t *testing.T) {
				tree := newRandomTree(t, 0)
				update(tree)
				has := func() bool {
					return slices.ContainsFunc(tree.dump(".sense"), func(l string) bool { return strings.HasPrefix(l, tc.link) })
				}
				if !has() {
					t.Fatalf("no %q to begin with", tc.link)
				}
				tree.repo.Write(tc.file, tc.text)
				update(tree)
				if has() {
					t.Errorf("%q outlived its code", tc.link)
				}
			})
		}
	}
}

// A model that names the class itself keeps that link, line included, when a
// macro implies the same one.
func TestAMacroLeavesAWrittenLinkAlone(t *testing.T) {
	useFakeEmbedder(t)
	tree := newRandomTree(t, 0)
	tree.repo.Write("app/models/message.rb", "class Message < ApplicationRecord\n  acts_as_attachable\n  has_many :attachments\nend\n")
	tree.repo.Scan(scan.Options{})
	want := "link composes app/models/message.rb Message -> app/models/attachment.rb Attachment line 3 confidence 0.9"
	if dump := tree.dump(".sense"); !slices.Contains(dump, want) {
		t.Errorf("missing %q", want)
	}
}

// A controller goes with the first class of its model's name. One that appears
// takes over the link, though the controller's text never names it.
func TestANewModelTakesOverItsController(t *testing.T) {
	useFakeEmbedder(t)
	for how, update := range map[string]func(*randomTree){"scan": (*randomTree).updateByScan, "live": (*randomTree).updateLive} {
		t.Run(how, func(t *testing.T) {
			tree := newRandomTree(t, 0)
			const order = "app/models/order.rb"
			text := tree.read(order)
			tree.remove(order)
			update(tree)
			targets := func() (out []string) {
				for _, l := range tree.dump(".sense") {
					if rest, ok := strings.CutPrefix(l, "link calls app/controllers/orders_controller.rb OrdersController -> "); ok {
						out = append(out, strings.Fields(rest)[0])
					}
				}
				return out
			}
			if got := targets(); !slices.Equal(got, []string{"app/models/shop/order.rb"}) {
				t.Fatalf("without %s, the controller goes with %v", order, got)
			}
			tree.repo.Write(order, text)
			update(tree)
			if got := targets(); !slices.Equal(got, []string{order}) {
				t.Errorf("the controller goes with %v, want %s", got, order)
			}
		})
	}
}
