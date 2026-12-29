package scan_test

import (
	"slices"
	"testing"
)

// From a store method to the function that registers its endpoint, through the
// field of the handler, with every handler and middleware in a file of its own.
func TestGinRouteReachesTheStore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod": "module example.com/shop\n",
		"router/router.go": `package router

import (
	"github.com/gin-gonic/gin"

	"example.com/shop/auth"
	"example.com/shop/orders"
)

func Register(r *gin.RouterGroup, h *orders.Handler) {
	r.Use(auth.Load)
	r.POST("/orders", auth.Required, h.Create)
}
`,
		"auth/auth.go": "package auth\n\nimport \"github.com/gin-gonic/gin\"\n\nfunc Load(c *gin.Context) {}\n\nfunc Required(c *gin.Context) {}\n",
		"orders/handler.go": `package orders

import "github.com/gin-gonic/gin"

type Handler struct{ s *Store }

func (h *Handler) Create(c *gin.Context) { h.s.Save(1) }
`,
		"orders/store.go": "package orders\n\ntype Store struct{}\n\nfunc (s *Store) Save(n int) {}\n",
	})
	mustScan(t, root)
	if got, want := callsOf(t, root, "router.Register"), []string{"auth.Load 1.0", "auth.Required 1.0", "orders.Handler.Create 1.0"}; !slices.Equal(got, want) {
		t.Errorf("the route calls %q, want %q", got, want)
	}
	if got, want := callsOf(t, root, "orders.Handler.Create"), []string{"orders.Store.Save 1.0"}; !slices.Equal(got, want) {
		t.Errorf("the handler calls %q, want %q", got, want)
	}
}
