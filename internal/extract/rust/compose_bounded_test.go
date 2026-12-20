package rust

import "testing"

// `Arc<dyn OrderRepo + Send + Sync>` is how an Axum app most often holds a
// trait object; the field composes the trait, not the marker bounds.
func TestBoundedTraitObjectFieldComposesTheTrait(t *testing.T) {
	r := parse(t, `
pub trait OrderRepo {
    fn insert(&self);
}

pub struct AppState {
    pub orders: std::sync::Arc<dyn OrderRepo + Send + Sync>,
}
`)
	e := findEdge(r, "AppState", "OrderRepo", "composes")
	if e == nil {
		t.Fatalf("AppState does not compose OrderRepo; edges: %+v", r.edges)
	}
	if e.Field != "orders" {
		t.Errorf("Field = %q, want orders", e.Field)
	}
}
