package resolve

import (
	"strings"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// DispatchTargets returns every copy of the synthetic symbol a dispatched
// message or event is received at (mediator:<Message> in C#,
// symfony-dispatch:<Class> in PHP): each receiving file declares its own, so an
// event with two listeners has two. Production never binds into a test file.
// ok is false for any other target. A dispatch nothing receives has no targets
// and must not be looked up by its last name. Every edge of an Elixir file is
// answered here too: a call there can lead to several functions (elixir.go).
func (ix *Index) DispatchTargets(req Request) (refs []model.SymbolRef, ok bool) {
	if refs, ok = ix.elixirTargets(req); ok {
		return refs, true
	}
	if !strings.HasPrefix(req.Target, extract.PrefixMediator) && !strings.HasPrefix(req.Target, extract.PrefixSymfonyDispatch) {
		return nil, false
	}
	return filterByTestDirection(ix.byQualified[req.Target], ix.fileIsTest[req.SourceFileID], ix.fileIsTest), true
}
