package model

// AxumMethodRouters are axum::routing's method routers: `get(handler)`, and
// the same names chained on a method router (`get(a).post(b)`). Each takes
// the handler as its argument; the Rust extractor turns it into a calls edge
// from the function that builds the router, since the route table is the
// only place a handler is named.
var AxumMethodRouters = map[string]bool{
	"get": true, "post": true, "put": true, "delete": true, "patch": true,
	"head": true, "options": true, "trace": true, "any": true,
}

// AxumFilteredRouter is `on(MethodFilter::X, handler)`: the handler is its
// last argument.
const AxumFilteredRouter = "on"

// AxumFallback is Router::fallback(handler).
const AxumFallback = "fallback"

// AxumInjectors are the extractors through which axum hands a handler state
// the router owns: a `State<T>` or `Extension<T>` parameter composes T.
var AxumInjectors = map[string]bool{"State": true, "Extension": true}
