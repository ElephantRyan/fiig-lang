package checker

import (
	"strings"
	"testing"

	"fiig-lang/compiler/types"
)

// Trace G7: a constructor pattern names Ok, Err, or an enum's variant. One
// naming a model, or nothing at all, used to check clean and then never
// match; now the checker says so, once, at the pattern.
func TestAConstructorPatternNamesOkErrOrAVariant(t *testing.T) {
	items := buildDep(t, "acme.items", nil, nil,
		"model Loan {\n    holder: string;\n    since: int;\n}",
		"enum Level {\n    Low(),\n    High(n: int)\n}",
	)
	packages := types.Packages{"acme.items": items}
	cases := []struct{ name, body, want string }{
		{"a local model", "rule pick(l: Hold | None) -> int {\n    return match (l) {\n        Hold(_) -> 1,\n        None -> 0\n    };\n}\n\nprivate {\n    model Hold {\n        holder: string;\n    }\n}",
			"Hold is a model, and a pattern can't take a model apart; bind it whole with a name and read its fields: `hold -> hold.holder` in a match"},
		{"another package's model", "rule pick(l: items.Loan | None) -> int {\n    return match (l) {\n        items.Loan(_, _) -> 1,\n        None -> 0\n    };\n}",
			"items.Loan is a model"},
		{"a variant the enum lacks", "rule pick(l: items.Level) -> int {\n    return match (l) {\n        items.Level.Low -> 1,\n        items.Level.Middle(_) -> 2,\n        _ -> 3\n    };\n}",
			"Level has no variant \"Middle\""},
		{"a parenless variant the enum lacks", "rule pick(l: items.Level) -> int {\n    return match (l) {\n        items.Level.Middle -> 1,\n        _ -> 2\n    };\n}",
			"Level has no variant \"Middle\""},
		{"a name that is nothing", "rule pick(l: items.Level) -> int {\n    return match (l) {\n        Some(_) -> 1,\n        _ -> 2\n    };\n}",
			"Some is not Ok, Err, or an enum's variant, so this pattern can never match"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "use acme.items;\n\n" + tc.body + "\n"
			diags, _ := CheckSources(map[string]string{"src/Pick.fiig": src}, packages, "acme.app", nil)
			var found int
			for _, d := range diags {
				if strings.Contains(d.Msg, tc.want) {
					found++
				}
			}
			if found != 1 {
				t.Errorf("want one diagnostic containing %q, got %v", tc.want, diags)
			}
		})
	}

	// An expect reports it once, too, and binding the model by name is
	// the way.
	src := map[string]string{"tests/Lending.fiig": "use acme.items;\n\ntest lends {\n    loan: items.Loan | None = None;\n    expect loan is items.Loan(_, _);\n}\n"}
	diags, _ := CheckSources(src, packages, "acme.app", nil)
	if len(diags) != 1 || !strings.Contains(diags[0].Msg, "items.Loan is a model") || !strings.Contains(diags[0].Msg, "`expect value is loan;` in a test") {
		t.Errorf("got %v, want the model message alone", diags)
	}
	src["tests/Lending.fiig"] = "use acme.items;\n\ntest lends {\n    loan: items.Loan | None = None;\n    expect loan is lent;\n    expect lent.holder == \"Sam\";\n}\n"
	if diags, _ := CheckSources(src, packages, "acme.app", nil); len(diags) != 0 {
		t.Errorf("binding by name: got %v, want a clean build", diags)
	}
}
