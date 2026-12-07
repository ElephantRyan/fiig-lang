package runprogram

import (
	"fmt"

	"fiig-lang/compiler/runtime"
)

// EngineUsage is -engine's help text, the same on every command that
// takes it.
const EngineUsage = "what runs each body: compiled, or walk for the tree walk compiled code is compared against (ADR 0154 §3)"

// Engine is -engine on fiig test and fiig run (ADR 0154 §3): compiled, the
// default, or walk. It is a flag.Value, so a value that is neither is a
// usage error when the flags are parsed.
type Engine struct{ walk bool }

func (e *Engine) String() string {
	if e.walk {
		return "walk"
	}
	return "compiled"
}

func (e *Engine) Set(v string) error {
	switch v {
	case "compiled":
		e.walk = false
	case "walk":
		e.walk = true
	default:
		return fmt.Errorf("-engine is compiled or walk, not %q", v)
	}
	return nil
}

// Walk reports whether the tree walk was chosen.
func (e *Engine) Walk() bool { return e.walk }

// Use makes in run its bodies on the chosen engine.
func (e *Engine) Use(in *runtime.Interp) {
	if e.walk {
		in.UseTreeWalk()
	}
}
