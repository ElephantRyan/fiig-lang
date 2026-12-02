package format

import "testing"

// ADR 0142: `fiig fmt` writes `;`, parenthesised conditions and loop
// heads, and `!`/`&&`/`||` with their spacing, and a blank line after a
// block.
func TestFormatWritesTheNewSyntax(t *testing.T) {
	src := "rule r(a: bool, xs: List<int>, n: int | None) -> int {\n" +
		"    total: int = 0 ;\n" +
		"    for ( x in xs ) {\n" +
		"        if (! a&&x > 1) {\n" +
		"            total = total + x;\n" +
		"        } else if (a) {\n" +
		"            break;\n" +
		"        }\n" +
		"    }\n" +
		"    while (a) {\n" +
		"        continue;\n" +
		"    }\n" +
		"    return match (n) {\n" +
		"        None -> 0,\n" +
		"        given -> given + total\n" +
		"    }\n" +
		"}\n"
	want := "rule r(a: bool, xs: List<int>, n: int | None) -> int {\n" +
		"    total: int = 0;\n" +
		"    for (x in xs) {\n" +
		"        if (!a && x > 1) {\n" +
		"            total = total + x;\n" +
		"        } else if (a) {\n" +
		"            break;\n" +
		"        }\n" +
		"    }\n" +
		"\n" +
		"    while (a) {\n" +
		"        continue;\n" +
		"    }\n" +
		"\n" +
		"    return match (n) {\n" +
		"        None -> 0,\n" +
		"        given -> given + total\n" +
		"    }\n" +
		"}\n"
	if out := mustFormat(t, src); out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if out := mustFormat(t, want); out != want {
		t.Fatalf("not stable:\n%s", out)
	}
}

// A match used as a value prints after its `return` or `name =`.
func TestFormatMatchAsAValue(t *testing.T) {
	src := "rule r(n: int | None) -> int {\n" +
		"    label = match (n) {\n" +
		"        None -> 0,\n" +
		"        given -> given\n" +
		"    }\n" +
		"\n" +
		"    return match (n) {\n" +
		"        None -> label,\n" +
		"        given -> given\n" +
		"    }\n" +
		"}\n"
	if out := mustFormat(t, src); out != src {
		t.Fatalf("got:\n%s\nwant:\n%s", out, src)
	}
}
