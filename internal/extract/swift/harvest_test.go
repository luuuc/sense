package swift

import (
	"errors"
	"slices"
	"testing"
)

// harvestRec records what the harvest streams, and fails on the name fail.
type harvestRec struct {
	recorder
	mentions, runtime, open, signatures []string
	fail                                string
}

var errHarvest = errors.New("boom")

func (h *harvestRec) add(dst *[]string, name string) error {
	if name == h.fail {
		return errHarvest
	}
	*dst = append(*dst, name)
	return nil
}

func (h *harvestRec) MentionName(n string) error      { return h.add(&h.mentions, n) }
func (h *harvestRec) SwiftRuntimeName(n string) error { return h.add(&h.runtime, n) }
func (h *harvestRec) SwiftOpenType(n string) error    { return h.add(&h.open, n) }
func (h *harvestRec) SwiftSignature(n string) error   { return h.add(&h.signatures, n) }

func harvestOf(t *testing.T, src, fail string) (*harvestRec, error) {
	t.Helper()
	h := &harvestRec{fail: fail}
	err := run(t, src, h)
	slices.Sort(h.runtime)
	slices.Sort(h.open)
	return h, err
}

// Only an extension's functions stream their labels: a type's own body holds
// every version of a method the repo can call.
func TestSignaturesOfWhatExtensionsDeclare(t *testing.T) {
	const src = `struct Clock { func wait(on q: Queue) {} }
extension Task where Success == Never {
    @discardableResult
    static func sleep<C: Kind>(for d: C, _ x: Int = 1, tags: String..., done: @escaping () -> Void) throws -> Int { 1 }
    func stop() {}
    var idle: Bool { true }
}
`
	h, err := harvestOf(t, src, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Task.sleep(for:_:=tags:*done:)", "Task.stop()"}; !slices.Equal(h.signatures, want) {
		t.Errorf("signatures = %q, want %q", h.signatures, want)
	}
	if _, err := harvestOf(t, src, "Task.stop()"); !errors.Is(err, errHarvest) {
		t.Errorf("err = %v, want the emitter's", err)
	}
}

// Every name a file writes is a mention except the one a declaration gives
// itself, and an extension does not use the type it extends.
func TestMentionsSkipWhatADeclarationIsCalled(t *testing.T) {
	h, err := harvestOf(t, `class Cart {
    var total: Int { sum() }
    func pay() {
        NSClassFromString("Shop.Till")
        log("not a name")
    }
    let stored = 1
    func each() { for item in items { use(item) } }
}
protocol Payable {
    func charge()
    var owed: Int { get }
}
typealias Money = Decimal
extension Shop.Basket { func empty() {} }
`, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sum", "NSClassFromString", "Till", "Decimal", "Shop", "stored", "item"} {
		if !slices.Contains(h.mentions, want) {
			t.Errorf("missing mention %q in %q", want, h.mentions)
		}
	}
	for _, decl := range []string{"Cart", "total", "pay", "Payable", "charge", "owed", "Money", "Basket", "empty", "not a name"} {
		if slices.Contains(h.mentions, decl) {
			t.Errorf("%q was harvested", decl)
		}
	}
	if !(Extractor{}).HarvestsMentions() {
		t.Error("Swift must report its harvest")
	}
}

// A file the parser could not read whole proves nothing: every word counts.
func TestEveryWordOfABrokenFileIsAMention(t *testing.T) {
	h, err := harvestOf(t, "class Broken: { ) private func wired( {\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.mentions, "wired") || !slices.Contains(h.mentions, "Broken") {
		t.Errorf("mentions = %q", h.mentions)
	}
}

// What the runtime reaches, and the types a framework may look into.
func TestHarvestOfWhatRunsUnnamed(t *testing.T) {
	h, err := harvestOf(t, `class Screen: UIViewController {
    override func viewDidLoad() {}
    @IBAction private func tapped() {}
    fileprivate func delegated() {}
    private func plain() {}
    final func alsoPlain() {}
}
struct Row: View, Codable { @ViewBuilder var body: some View { x }; fileprivate func inert() {} }
@objcMembers class Bridge {}
extension Row: AppIntent {}
@objc private extension Screen { func exposed() {} }
extension Loader: URLSessionDelegate {}
extension [Int]: Odd {}
protocol Refined: Base {}
fileprivate func free() {}
@MainActor final class Plain {}
`, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"delegated", "exposed", "tapped", "viewDidLoad"}; !slices.Equal(h.runtime, want) {
		t.Errorf("runtime = %q, want %q", h.runtime, want)
	}
	if want := []string{"Bridge", "Loader", "Refined", "Row", "Screen", "Screen"}; !slices.Equal(h.open, want) {
		t.Errorf("open = %q, want %q", h.open, want)
	}
}

func TestHarvestErrorsStopTheExtraction(t *testing.T) {
	src := "class Screen: UIViewController { override func viewDidLoad() { go() } }"
	for _, name := range []string{"go", "viewDidLoad", "Screen"} {
		if _, err := harvestOf(t, src, name); !errors.Is(err, errHarvest) {
			t.Errorf("failing on %q: err = %v", name, err)
		}
	}
}
