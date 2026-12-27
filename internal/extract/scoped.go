package extract

// ScopedEmitter wraps next so that everything a file emits carries the file's
// scope: prefix (a C# file-scoped namespace, a Kotlin package) qualifies
// every symbol, every parent and every edge source, exactly as nesting does
// for a block namespace, and every edge carries the file's usings or imports
// for the resolver's namespace lane. A synthetic (mediator:M) belongs to no
// namespace and is left alone. The optional name streams are forwarded
// untouched: they carry bare names.
func ScopedEmitter(next Emitter, prefix string, usings []Using) Emitter {
	return scopedEmitter{next: next, prefix: prefix, usings: usings}
}

type scopedEmitter struct {
	next   Emitter
	prefix string
	usings []Using
}

func (e scopedEmitter) qualify(q string) string {
	if e.prefix == "" || IsSyntheticQualified(q) {
		return q
	}
	if q == "" {
		return e.prefix
	}
	return e.prefix + "." + q
}

func (e scopedEmitter) Symbol(s EmittedSymbol) error {
	s.Qualified = e.qualify(s.Qualified)
	if s.ParentQualified != "" {
		s.ParentQualified = e.qualify(s.ParentQualified)
	}
	return e.next.Symbol(s)
}

func (e scopedEmitter) Edge(ed EmittedEdge) error {
	if ed.SourceQualified != "" {
		ed.SourceQualified = e.qualify(ed.SourceQualified)
	}
	ed.Usings = e.usings
	return e.next.Edge(ed)
}

func (e scopedEmitter) MentionName(name string) error {
	if me, ok := e.next.(MentionEmitter); ok {
		return me.MentionName(name)
	}
	return nil
}

func (e scopedEmitter) JavaMember(m JavaMember) error {
	if he, ok := e.next.(JavaHarvestEmitter); ok {
		return he.JavaMember(m)
	}
	return nil
}

func (e scopedEmitter) LangspecAnnotatedName(name string) error {
	if he, ok := e.next.(LangspecHarvestEmitter); ok {
		return he.LangspecAnnotatedName(name)
	}
	return nil
}
