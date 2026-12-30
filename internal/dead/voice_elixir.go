package dead

import (
	"strings"

	"github.com/luuuc/sense/internal/extract"
)

// elixirVoice is the voice of Elixir and of the templates of Phoenix. It never
// stays silent, so nothing in Elixir is `dead` yet: a macro can define the
// call, `use` can bring a function in without naming it, and no real repo has
// shown the verdict to hold. What it says is why a caller may be out of sight.
type elixirVoice struct{ lang string }

func (v elixirVoice) Lang() string { return v.lang }

func (elixirVoice) Inspect(s Symbol, _ Facts) *Reason {
	switch {
	case strings.HasPrefix(s.Qualified, extract.PrefixPhoenixTemplate):
		return reasonPtr(ReasonElixirTemplate)
	case s.Kind == "function" && s.Visibility == "private":
		return reasonPtr(ReasonElixirPrivate)
	}
	return reasonPtr(ReasonElixirPublic)
}

// elixirCallbacks are the functions OTP, Phoenix and Oban call on a module
// that never names them. Only names nothing else uses: `update`, `start` or
// `call` are ordinary functions in most modules, and stay candidates.
var elixirCallbacks = map[string]bool{
	"init": true, "handle_call": true, "handle_cast": true, "handle_info": true, "handle_continue": true,
	"terminate": true, "code_change": true, "start_link": true, "child_spec": true, "config_change": true,
	"mount": true, "handle_event": true, "handle_params": true, "handle_async": true, "on_mount": true,
	"handle_in": true, "handle_out": true, "perform": true, "__using__": true, "__before_compile__": true,
}

// isElixirEntryPoint reports whether s runs by construction: a callback, an
// action the router sends a request to (a public function of a controller or
// of a LiveView), or the `run` of a Mix task. A test is one for every language.
func isElixirEntryPoint(s Symbol) bool {
	if s.Language != "elixir" || s.Kind != "function" {
		return false
	}
	module := strings.TrimSuffix(s.Qualified, "."+s.Name)
	if elixirCallbacks[s.Name] {
		return true
	}
	if s.Name == "run" && strings.HasPrefix(module, "Mix.Tasks.") {
		return true
	}
	routed := strings.HasSuffix(module, "Controller") || strings.HasSuffix(module, "Live")
	return routed && s.Visibility == "public"
}

func init() {
	registerReasons(map[string]reasonSpec{
		ReasonElixirTemplate: {
			priority: 35,
			hint:     "template no render names; a controller renders the one named after its action, and a layout or a mailer is set in config; check both before removing",
			verify:   "Phoenix renders a template by convention: the action `show` renders show.html, and a layout or an email template is named in config or in a plug. Search the name of the file without its extension before removing.",
		},
		ReasonElixirPublic: {
			priority: 55,
			hint:     "public function or module no call names; a macro, `use`, apply/3, a router, a supervisor or config may reach it; search its name before removing",
			verify:   "Elixir reaches public code without a written call: through a macro, an import that comes with `use`, apply/3, a route, a child spec, or a module named in config. Search the function's name and the module's name as text before removing.",
		},
		ReasonElixirPrivate: {
			priority: 58,
			hint:     "private function no call names; the compiler warns of an unused one, so a macro or a capture most likely calls it; check `mix compile` warnings before removing",
			verify:   "The Elixir compiler warns of a private function that is never used, so one that compiles clean is called from code Sense did not read: a macro, a quoted block, a decorator. Run `mix compile --force` and look for an unused-function warning before removing.",
		},
	})
}
