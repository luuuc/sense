package java

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// generics.go reads the types written between angle brackets, where JPA and
// Spring Data name an entity and nothing else does.

// collections are the java.util types a field holds other values through. The
// value is the index of the type argument it holds: a map holds its values.
var collections = map[string]int{
	"ArrayDeque": 0, "ArrayList": 0, "AtomicReference": 0, "BlockingDeque": 0,
	"BlockingQueue": 0, "Collection": 0, "ConcurrentLinkedDeque": 0,
	"ConcurrentLinkedQueue": 0, "CopyOnWriteArrayList": 0, "CopyOnWriteArraySet": 0,
	"Deque": 0, "HashSet": 0, "Iterable": 0, "LinkedBlockingQueue": 0,
	"LinkedHashSet": 0, "LinkedList": 0, "List": 0, "NavigableSet": 0,
	"Optional": 0, "PriorityQueue": 0, "Queue": 0, "Set": 0, "SortedSet": 0,
	"TreeSet": 0,

	"ConcurrentHashMap": 1, "ConcurrentMap": 1, "ConcurrentNavigableMap": 1,
	"ConcurrentSkipListMap": 1, "EnumMap": 1, "HashMap": 1, "LinkedHashMap": 1,
	"Map": 1, "NavigableMap": 1, "SortedMap": 1, "TreeMap": 1, "WeakHashMap": 1,
}

// heldType is the type a value written as n holds: what is in a collection,
// however deep, and n itself for the rest. `List<?>` holds nothing we can name.
func (w *walker) heldType(n *sitter.Node, s *scope) string {
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "wildcard", "annotated_type": // `? extends Line`, `@Valid Line`
		return w.heldType(lastType(n), s)
	case "array_type":
		return w.heldType(n.ChildByFieldName("element"), s)
	}
	name := w.typeName(n, s)
	held, ok := collections[name[strings.LastIndex(name, ".")+1:]]
	if !ok || n.Kind() != "generic_type" { // a plain Queue may be the repo's own
		return name
	}
	args := children(childOfKind(n, "type_arguments"))
	if held >= len(args) {
		return ""
	}
	return w.heldType(args[held], s)
}

// lastType returns the last type among n's children, after its annotations.
func lastType(n *sitter.Node) *sitter.Node {
	var last *sitter.Node
	for _, c := range children(n) {
		if isType(c.Kind()) || c.Kind() == "array_type" {
			last = c
		}
	}
	return last
}

// parentKinds are the nodes a class or an interface lists its parents in.
var parentKinds = []string{"superclass", "super_interfaces", "extends_interfaces"}

// emitParentArguments records the types cl's parents are written with. `interface
// OrderRepository extends JpaRepository<Order, Long>` names its entity nowhere
// else, so without this no question about Order reaches the repository.
func (w *walker) emitParentArguments(n *sitter.Node, cl *class, s *scope) error {
	for _, kind := range parentKinds {
		parents := childOfKind(n, kind)
		if list := childOfKind(parents, "type_list"); list != nil {
			parents = list
		}
		for _, parent := range children(parents) {
			for _, arg := range children(childOfKind(parent, "type_arguments")) {
				if err := w.emitTyped(arg, cl, w.heldType(arg, s), model.EdgeReferences); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// emitTyped records that cl is tied to the type typ. A library type every file
// sees and the class's own type are not relationships.
func (w *walker) emitTyped(at *sitter.Node, cl *class, typ string, kind model.EdgeKind) error {
	if typ == "" || typ == cl.name || langTypes[typ] {
		return nil
	}
	return w.emit.Edge(edgeAt(at, extract.EmittedEdge{
		SourceQualified: cl.qualified, TargetQualified: typ,
		Kind: kind, Confidence: extract.ConfidenceStatic,
	}))
}
