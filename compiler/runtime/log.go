package runtime

import (
	"context"

	"fiig-lang/compiler/logging"
)

// LogProvider is the Log primitive (ADR 0159): a program's own lines,
// written to the runtime's log (Log, above) at the level the operation
// names, with the ids of the request the call is part of. Discard writes
// nothing, as in a test (§5).
type LogProvider struct {
	Discard bool
}

func (p LogProvider) Call(ctx context.Context, method string, args []Value) (Value, *Fault) {
	var level logging.Level
	switch method {
	case "debug":
		level = logging.Debug
	case "info":
		level = logging.Info
	case "warn":
		level = logging.Warn
	default:
		return nil, Faultf("Log has no operation %q", method)
	}
	if p.Discard || len(args) != 1 {
		return None{}, nil
	}
	text, ok := args[0].(Str)
	if !ok {
		return nil, Faultf("Log.%s takes a string, got %s", method, args[0])
	}
	Log.Program(level, string(text), LogFields(ctx)...)
	return None{}, nil
}

type logFieldsKey struct{}

// WithLogFields is ctx with the fields every program line written under it
// carries: a request's id and trace ids, which compiler/adapter sets.
func WithLogFields(ctx context.Context, fields []logging.Field) context.Context {
	return context.WithValue(ctx, logFieldsKey{}, fields)
}

// LogFields is what WithLogFields set, or nil.
func LogFields(ctx context.Context) []logging.Field {
	f, _ := ctx.Value(logFieldsKey{}).([]logging.Field)
	return f
}
