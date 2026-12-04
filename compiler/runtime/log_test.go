package runtime

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"fiig-lang/compiler/logging"
)

// ADR 0159 §4: a program's line goes to the runtime's log at its level,
// as event program, with the request's id; the level filters it.
func TestAProgramWritesALogLine(t *testing.T) {
	src := []string{
		"workflow forget(email: string) -> int {\n    Log.debug(\"looking up ${email}\");\n    Log.warn(\"reset mail to ${email} failed\");\n    return 1;\n}",
	}
	saved := Log
	defer func() { Log = saved }()
	at := func() time.Time { return time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC) }
	for _, walk := range []bool{false, true} {
		var out bytes.Buffer
		Log = logging.New(logging.JSON, logging.Info, "trace", "1.0").WithOutput(&out, nil, at)
		in := checkedInterp(t, src...)
		in.walkOnly = walk
		in.Capabilities.Register("Log", LogProvider{})
		ctx := WithLogFields(context.Background(), []logging.Field{logging.F("requestId", "r1")})
		if _, fault := in.Call(ctx, "forget", map[string]Value{"email": Str("sam@example.com")}); fault != nil {
			t.Fatalf("walk %v: %v", walk, fault)
		}
		want := `{"timestamp":"2026-12-04T09:00:00.000Z","level":"warn","msg":"reset mail to sam@example.com failed","event":"program","service":"trace","version":"1.0","requestId":"r1"}` + "\n"
		if out.String() != want {
			t.Errorf("walk %v: wrote %q, want %q", walk, out.String(), want)
		}
	}

	var lines []string
	Log = logging.New(logging.Text, logging.Debug, "", "").WithOutput(nil, func(s string) { lines = append(lines, s) }, at)
	in := checkedInterp(t, src...)
	in.Capabilities.Register("Log", LogProvider{})
	ctx := WithLogFields(context.Background(), []logging.Field{logging.F("requestId", "r2")})
	if _, fault := in.Call(ctx, "forget", map[string]Value{"email": Str("a@b")}); fault != nil {
		t.Fatal(fault)
	}
	if got := strings.Join(lines, "\n"); got != "log debug: looking up a@b id=r2\nlog warn: reset mail to a@b failed id=r2" {
		t.Errorf("text lines %q", got)
	}
}
