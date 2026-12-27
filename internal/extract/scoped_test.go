package extract_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/luuuc/sense/internal/extract"
)

type streams struct {
	symbols   []extract.EmittedSymbol
	edges     []extract.EmittedEdge
	mentions  []string
	annotated []string
	members   []extract.JavaMember
	err       error
}

func (s *streams) Symbol(sym extract.EmittedSymbol) error {
	s.symbols = append(s.symbols, sym)
	return s.err
}

func (s *streams) Edge(e extract.EmittedEdge) error {
	s.edges = append(s.edges, e)
	return s.err
}

func (s *streams) MentionName(n string) error { s.mentions = append(s.mentions, n); return nil }

func (s *streams) LangspecAnnotatedName(n string) error {
	s.annotated = append(s.annotated, n)
	return nil
}

func (s *streams) JavaMember(m extract.JavaMember) error {
	s.members = append(s.members, m)
	return nil
}

type core struct{}

func (core) Symbol(extract.EmittedSymbol) error { return nil }
func (core) Edge(extract.EmittedEdge) error     { return nil }

// A prefix qualifies every symbol, parent and edge source, never a
// synthetic, an empty edge source or a target; every edge carries the usings.
func TestScopedEmitterQualifies(t *testing.T) {
	s := &streams{}
	usings := []extract.Using{{Target: "Shop.Core"}}
	em := extract.ScopedEmitter(s, "Shop.Api", usings)
	for _, sym := range []extract.EmittedSymbol{
		{Qualified: "Orders", ParentQualified: ""},
		{Qualified: "Orders.Get", ParentQualified: "Orders"},
		{Qualified: "mediator:Ping"},
		{Qualified: ""},
	} {
		if err := em.Symbol(sym); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []extract.EmittedEdge{
		{SourceQualified: "Orders.Get", TargetQualified: "IOrders.Find"},
		{SourceQualified: "", TargetQualified: "Shop.Core"},
	} {
		if err := em.Edge(e); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, sym := range s.symbols {
		got = append(got, sym.Qualified+"|"+sym.ParentQualified)
	}
	want := []string{"Shop.Api.Orders|", "Shop.Api.Orders.Get|Shop.Api.Orders", "mediator:Ping|", "Shop.Api|"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("symbols = %v, want %v", got, want)
	}
	if s.edges[0].SourceQualified != "Shop.Api.Orders.Get" || s.edges[0].TargetQualified != "IOrders.Find" ||
		s.edges[1].SourceQualified != "" || !reflect.DeepEqual(s.edges[1].Usings, usings) {
		t.Errorf("edges = %+v", s.edges)
	}
}

// No prefix keeps every name as written.
func TestScopedEmitterWithoutPrefixKeepsNames(t *testing.T) {
	s := &streams{}
	em := extract.ScopedEmitter(s, "", nil)
	_ = em.Symbol(extract.EmittedSymbol{Qualified: "Orders"})
	_ = em.Edge(extract.EmittedEdge{SourceQualified: "Orders.Get"})
	if s.symbols[0].Qualified != "Orders" || s.edges[0].SourceQualified != "Orders.Get" {
		t.Errorf("names changed: %+v %+v", s.symbols, s.edges)
	}
}

// The optional name streams pass through when the next emitter has them,
// and are dropped silently when it does not; errors pass through.
func TestScopedEmitterForwardsStreamsAndErrors(t *testing.T) {
	s := &streams{}
	em := extract.ScopedEmitter(s, "P", nil)
	_ = em.(extract.MentionEmitter).MentionName("Run")
	_ = em.(extract.LangspecHarvestEmitter).LangspecAnnotatedName("Get")
	member := extract.JavaMember{Class: "Shop", Name: "cart", Type: "Cart"}
	_ = em.(extract.JavaHarvestEmitter).JavaMember(member)
	if !reflect.DeepEqual(s.members, []extract.JavaMember{member}) {
		t.Errorf("members = %v", s.members)
	}
	if !reflect.DeepEqual(s.mentions, []string{"Run"}) || !reflect.DeepEqual(s.annotated, []string{"Get"}) {
		t.Errorf("streams = %v %v", s.mentions, s.annotated)
	}
	plain := extract.ScopedEmitter(core{}, "P", nil)
	if plain.(extract.MentionEmitter).MentionName("x") != nil || plain.(extract.LangspecHarvestEmitter).LangspecAnnotatedName("x") != nil ||
		plain.(extract.JavaHarvestEmitter).JavaMember(member) != nil {
		t.Error("a missing stream must be a no-op")
	}
	boom := errors.New("boom")
	failing := extract.ScopedEmitter(&streams{err: boom}, "P", nil)
	if !errors.Is(failing.Symbol(extract.EmittedSymbol{}), boom) || !errors.Is(failing.Edge(extract.EmittedEdge{}), boom) {
		t.Error("errors were swallowed")
	}
}
