package swift

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// Argument labels are part of a Swift function's name: `Task.sleep(for:)` and
// `Task.sleep(nanoseconds:)` are two functions. A symbol goes by the base name
// alone, which is enough inside the repo. It is not for a type the repo only
// extends, where the other function is the framework's and has no symbol.
//
// A call is written `(for:_:)`, and `(for:)&` when a trailing closure follows.
// A declaration is written the same, with `=` after a label that may be left
// out (a default value) and `*` after one that takes several values.

// callLabels returns the labels of a call, or "" for one that did not parse.
func (w *walker) callLabels(call *sitter.Node) string {
	suffix := childOfKind(call, "call_suffix")
	if suffix == nil || suffix.HasError() {
		return ""
	}
	var b strings.Builder
	b.WriteByte('(')
	if args := childOfKind(suffix, "value_arguments"); args != nil {
		for i := uint(0); i < args.NamedChildCount(); i++ {
			if arg := args.NamedChild(i); arg.Kind() == "value_argument" {
				b.WriteString(w.argumentLabels(arg))
			}
		}
	}
	b.WriteByte(')')
	if hasTrailingClosure(call, suffix) {
		b.WriteByte('&')
	}
	return b.String()
}

// argumentLabels returns the label of one argument, or all of them for a
// function named and not called: `map(Icon.png(for:scale:))`.
func (w *walker) argumentLabels(arg *sitter.Node) string {
	if arg.ChildByFieldName("reference_specifier") == nil {
		if name := arg.ChildByFieldName("name"); name != nil {
			return w.text(name) + ":"
		}
		return "_:"
	}
	labels := ""
	for i := uint(0); i < arg.NamedChildCount(); i++ {
		labels += w.text(arg.NamedChild(i)) + ":"
	}
	return labels
}

// hasTrailingClosure reports whether a closure follows the call. After `try`
// or `await` the grammar may read `run(on: queue) { ... }` as a call of what
// `run(on: queue)` returns, so the closure is the outer call's.
func hasTrailingClosure(call, suffix *sitter.Node) bool {
	if childOfKind(suffix, "lambda_literal") != nil {
		return true
	}
	outer := call.Parent()
	for outer != nil && (outer.Kind() == "await_expression" || outer.Kind() == "try_expression") {
		outer = outer.Parent()
	}
	if outer == nil || outer.Kind() != "call_expression" {
		return false
	}
	next := childOfKind(outer, "call_suffix")
	return next != nil && childOfKind(next, "lambda_literal") != nil
}

// harvestSignature streams the labels of a function an extension declares.
func (w *walker) harvestSignature(fn *sitter.Node, qualified string) error {
	he, ok := w.emit.(extract.SwiftHarvestEmitter)
	if owner := enclosingType(fn); !ok || owner == nil || !w.isExtension(owner) {
		return nil
	}
	return he.SwiftSignature(qualified + "(" + w.parameterLabels(fn) + ")")
}

func (w *walker) parameterLabels(fn *sitter.Node) string {
	var labels []string
	for i := uint(0); i < fn.ChildCount(); i++ {
		switch child := fn.Child(i); child.Kind() {
		case "parameter":
			label := child.ChildByFieldName("external_name")
			if label == nil {
				label = child.ChildByFieldName("name")
			}
			text := w.text(label) + ":"
			if last := child.Child(child.ChildCount() - 1); last.Kind() == "..." {
				text += "*"
			}
			labels = append(labels, text)
		case "=":
			if n := len(labels); n > 0 {
				labels[n-1] += "="
			}
		}
	}
	return strings.Join(labels, "")
}

// Accepts reports whether a call with these labels can be to a function
// declared with those. Arguments keep the order of the parameters, and only
// one with a default, or one a trailing closure fills, may be left out.
func Accepts(declared, call string) bool {
	args, trailing := strings.CutSuffix(call, "&")
	params := parseLabels(declared)
	next := 0
	for _, arg := range parseLabels(args) {
		if arg.name == "_" && next > 0 && params[next-1].many {
			continue // one more value of the parameter before
		}
		for next < len(params) && params[next].name != arg.name {
			if !params[next].optional && !trailing {
				return false
			}
			next++
		}
		if next == len(params) {
			return false
		}
		next++
	}
	for _, p := range params[next:] {
		if !p.optional && !trailing {
			return false
		}
	}
	return true
}

type label struct {
	name           string
	optional, many bool
}

func parseLabels(s string) []label {
	var out []label
	for s = strings.Trim(s, "()"); s != ""; {
		name, rest, _ := strings.Cut(s, ":")
		l := label{name: name}
		if after, ok := strings.CutPrefix(rest, "*"); ok {
			l.many, l.optional, rest = true, true, after
		}
		if after, ok := strings.CutPrefix(rest, "="); ok {
			l.optional, rest = true, after
		}
		out, s = append(out, l), rest
	}
	return out
}
