package checker

import "testing"

// ADR 0159: Log is a local effect a workflow may call too; a rule, a
// conversion and a formula stay pure.
func TestLogIsCalledOutsideThePureKinds(t *testing.T) {
	diags := checkSrc(t, `workflow forget(email: string) -> Result<None, string> {
    Log.warn("reset mail to ${email} failed");
    return Ok(None);
}`, `activity note(text: string) -> None {
    Log.info(text);
    Log.debug("noted");
    return None;
}`, `gateway send(host: string) -> Result<Connection, SocketError>
    requires Socket
{
    Log.info("connecting to ${host}");
    return Socket.connect(host, 25);
}`)
	if len(diags) != 0 {
		t.Fatalf("diags = %v, want none", diags)
	}
	cases := []struct{ src, fragment string }{
		{"rule r() -> int {\n    Log.info(\"x\");\n    return 1;\n}", "a rule may not call Log.info; it stays pure"},
		{"conversion c() -> int {\n    Log.warn(\"x\");\n    return 1;\n}", "a conversion may not call Log.warn"},
		{"formulas f {\n    formula g() -> int {\n        Log.debug(\"x\");\n        return 1;\n    }\n}", "a formula may not call Log.debug"},
	}
	for _, c := range cases {
		wantDiag(t, checkSrc(t, c.src), "B10", c.fragment)
	}
	wantDiag(t, checkSrc(t, "gateway g() -> string\n    requires Log\n{\n    return \"x\";\n}"), "P8", "requires Log, which is a local effect")
	wantDiag(t, checkSrc(t, "activity a() -> None {\n    Log.error(\"x\");\n    return None;\n}"), "K1", `Log has no operation "error"`)
	wantDiag(t, checkSrc(t, "activity a() -> None {\n    Log.info(3);\n    return None;\n}"), "A1", "")
}
