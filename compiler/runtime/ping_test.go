package runtime

import (
	"context"
	"strings"
	"testing"
)

// ADR 0156: Database.ping() is true when the database answers SELECT 1 and
// false, not a fault, when it doesn't, on both engines.
func TestPingAnswersWhetherTheDatabaseAnswers(t *testing.T) {
	src := "gateway databaseUp() -> bool requires Database {\n    return Database.ping();\n}\n"
	for _, tc := range []struct {
		name string
		db   FuncProvider
		want Value
	}{
		{"up", FuncProvider{"execute": func(_ context.Context, args []Value) (Value, *Fault) {
			if len(args) != 1 || args[0] != Str("SELECT 1") {
				return nil, Faultf("ping sent %v", args)
			}
			return Int(1), nil
		}}, Bool(true)},
		{"down", FuncProvider{"execute": func(context.Context, []Value) (Value, *Fault) {
			return nil, Faultf("dial tcp 127.0.0.1:5432: connection refused")
		}}, Bool(false)},
	} {
		for _, walk := range []bool{false, true} {
			in := checkedInterp(t, src)
			in.walkOnly = walk
			in.Capabilities.Register("Database", tc.db)
			got, fault := in.Call(context.Background(), "databaseUp", nil)
			if fault != nil || got != tc.want {
				t.Errorf("%s (walk %v): got %v, %v; want %v", tc.name, walk, got, fault, tc.want)
			}
		}
	}
	// No provider is the host's mistake, not the database's state.
	in := checkedInterp(t, src)
	if _, fault := in.Call(context.Background(), "databaseUp", nil); fault == nil || !strings.Contains(fault.Message, "no provider") {
		t.Errorf("with no provider: fault = %v, want one", fault)
	}
}
