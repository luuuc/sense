package elixir

import (
	"path"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// config.go follows a module that is picked in config. The code that calls it
// never names it:
//
//	@repo Application.compile_env!(:shop, :repos)[:orders]
//	@repo.all()
//
// The call goes out under the key, "shop.repos.orders", and the config files
// say which module each key names.

// value is what an expression stands for: a module named outright, a config
// key, or both when the key has a default.
type value struct{ module, key string }

// envReads are the functions of Application that read a key.
var envReads = map[string]bool{"get_env": true, "fetch_env!": true, "compile_env": true, "compile_env!": true}

// valueOf returns the module or config key an expression stands for.
func (w *walker) valueOf(n *sitter.Node, mod *module) value {
	if n == nil {
		return value{}
	}
	switch n.Kind() {
	case "alias":
		return value{module: mod.Expand(w.text(n))}
	case "identifier":
		if w.text(n) == "__MODULE__" {
			return value{module: mod.Name}
		}
	case "dot":
		return w.valueUnder(n, mod)
	case "unary_operator":
		if read := n.ChildByFieldName("operand"); read != nil && read.Kind() == "identifier" && w.text(n.ChildByFieldName("operator")) == "@" {
			return mod.attrs[w.text(read)]
		}
	case "access_call":
		under := w.valueOf(n.ChildByFieldName("target"), mod)
		if sub := w.atom(n.ChildByFieldName("key")); under.key != "" && sub != "" {
			return value{key: under.key + "." + sub}
		}
	case "call":
		return w.valueOfCall(n, mod)
	}
	return value{}
}

// valueUnder reads `__MODULE__.Rounding`: a module under another.
func (w *walker) valueUnder(n *sitter.Node, mod *module) value {
	under, sub := w.valueOf(n.ChildByFieldName("left"), mod), n.ChildByFieldName("right")
	if under.module != "" && sub != nil && sub.Kind() == "alias" {
		return value{module: under.module + "." + w.text(sub)}
	}
	return value{}
}

// valueOfCall reads `repo()`, a small function of the module, and
// `Application.get_env(:shop, :repo, Default)`.
func (w *walker) valueOfCall(n *sitter.Node, mod *module) value {
	args := namedChildren(firstOf(n, "arguments"))
	if name := w.calledName(n); name != "" {
		if len(args) == 0 {
			return mod.funcs[name]
		}
		return value{}
	}
	if len(args) < 2 || !w.readsEnv(n.ChildByFieldName("target")) {
		return value{}
	}
	app, keys := w.atom(args[0]), w.keyPath(args[1], mod)
	if app == "" || keys == "" {
		return value{}
	}
	v := value{key: app + "." + keys}
	if len(args) > 2 && args[2].Kind() == "alias" {
		v.module = mod.Expand(w.text(args[2]))
	}
	return v
}

// readsEnv reports whether a call target is `Application.get_env` or the like.
func (w *walker) readsEnv(target *sitter.Node) bool {
	if target == nil || target.Kind() != "dot" {
		return false
	}
	return w.text(target.ChildByFieldName("left")) == "Application" && envReads[w.text(target.ChildByFieldName("right"))]
}

// keyPath reads the key of a config read: `:repos`, `Shop.Repo`, or
// `[:repos, :orders]` for one inside another.
func (w *walker) keyPath(n *sitter.Node, mod *module) string {
	switch n.Kind() {
	case "atom", "quoted_atom":
		return w.atom(n)
	case "alias":
		return mod.Expand(w.text(n))
	case "list":
		var keys []string
		for _, c := range namedChildren(n) {
			k := w.keyPath(c, mod)
			if k == "" {
				return ""
			}
			keys = append(keys, k)
		}
		return strings.Join(keys, ".")
	}
	return ""
}

// isConfigFile reports whether a file sets config the code runs with: any
// under a config folder but test.exs, which names the mocks.
func isConfigFile(file string) bool {
	return strings.HasSuffix(file, ".exs") && path.Base(file) != "test.exs" &&
		strings.Contains("/"+path.Dir(file)+"/", "/config/")
}

// readConfig notes every module a `config` call names, under its key:
//
//	config :shop, :repos, orders: Shop.Orders.Repo
func (w *walker) readConfig(root *sitter.Node) {
	_ = extract.WalkNamedDescendants(root, "call", func(c *sitter.Node) error {
		args := namedChildren(firstOf(c, "arguments"))
		if w.calledName(c) != "config" || len(args) < 2 {
			return nil
		}
		key := w.atom(args[0])
		if key == "" {
			return nil
		}
		rest := args[1:]
		if k := w.keyPath(rest[0], newModule("")); k != "" && rest[0].Kind() != "list" && len(rest) > 1 {
			key, rest = key+"."+k, rest[1:]
		}
		w.configValue(rest[0], key)
		return nil
	})
}

// configValue notes the modules a config value names, a list of `key: value`
// one level down each.
func (w *walker) configValue(n *sitter.Node, key string) {
	switch n.Kind() {
	case "alias":
		w.config = append(w.config, extract.ElixirConfig{Key: key, Module: w.text(n)})
	case "list":
		for _, c := range namedChildren(n) {
			w.configValue(c, key)
		}
	case "keywords":
		for _, p := range namedChildren(n) {
			if v := p.ChildByFieldName("value"); v != nil {
				w.configValue(v, key+"."+keywordName(w.text(p.ChildByFieldName("key"))))
			}
		}
	}
}
