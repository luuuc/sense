# Swift / SwiftUI - answer forms

What the ANSWER to a scored step is allowed to be, in THIS stack. Read by
`plans/cycle-1-craft-the-scenario/01-author.md` before it chooses a kind of question.

**Empty is the correct state for a new vertical.** Every line added here carries the
measurement and the n that earned it; a form with no number under it does not belong on
this page. Nothing here gates a draft - it ORDERS what to try first, and it records what
has already been paid for so a later cycle does not buy it twice.

## Forms measured to WIN here

_nothing measured yet._

## Forms measured to FAIL here

- **What holds a service behind a protocol-typed field** (apple-browsers, BookmarkManager,
  scenario `478d6b5cf6d4164d`, n=2 per arm): baseline 0.8529, sense 0.8236. The 17 rows sat
  behind 5 protocols, 10 of them behind one, and the plain arm grepped the protocols in one
  loop. A set behind few abstractions is one search.

- **Which views keep a service alive through an observed model** (woocommerce-ios,
  StorageManagerType, scenario `272c8a29699d3ac0`, n=2 per arm): baseline 1.00 and 1.00, sense 1.00 and 1.00.
  Both links are declared type names, so a short script joined them in 75 seconds.

- **Which views keep a service alive through an environment value, several stored links down**
  (woocommerce-ios, StorageManagerType, scenario `ecc4efab96bae876`, n=1 per arm): baseline 1.00,
  sense 1.00. The plain arm worked backwards: one grep listed the four types views read from the
  environment, then it checked four types. A deeper chain cost it nothing.

A form recorded here needs the run that killed it, with its
numbers. A draft may still use it, but the yaml header owes the sentence saying what is
different this time.

## Mechanisms killed by a run - do not re-propose

_nothing measured yet._

## Stack facts that bound what can be asked

- **The build changed after `minibench.md` was written (2026-12-22). Two of its limits no longer
  hold.** Paging `sense_blast(StorageManagerType)` no longer stalls: three pages reach all 286
  rows. `EditOrderAddressForm` and `PaymentsToggleRow` are both on page 1. The benched agent read
  page 1 only, so a row further back is shown only if the agent pages.

- **REQUIRED SEAM (owner, 2026-12-22).** The win this vertical has to bank must go through a
  SwiftUI property wrapper or the environment. A draft on another seam does not count, however
  good, so an operator SYMBOL hint here is a requirement and not a suggestion.
- **Counted before it was run (it tied, see above):** a view observes a model (`@ObservedObject`, `@StateObject`,
  `@EnvironmentObject`, `@Bindable`), and the model stores the service. The view's file names
  the model and never the service. `sense_blast` on the service lists these views first in
  `retained_via_interfaces` and marks them certain. Counted on the index, not run:
  woocommerce-ios `StorageManagerType` 63 views in 60 files behind 39 models, no model above
  10% of the files; `ResultsController` 49 files behind 32 models. apple-browsers
  `WindowControllersManagerProtocol` 12 files behind 8 models.
- `@Environment(\.key)` reads print whole in one grep. Methods called on a wrapped model do not
  fan out: one candidate in four apps, 10 files. Wrapped properties are almost never typed to a
  protocol: at most 8 in any app.

Examples of what belongs here once measured: whether a retention
ring exists at all (`ring_sweep.py`), which framework edges the resolver actually joins,
and what a single search returns for the idioms this stack writes.
