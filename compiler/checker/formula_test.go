package checker

import (
	"strings"
	"testing"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0049: formulas groups.

const vectorModel = `model Vector {
	x: int;
	y: int;
}`

const vectorGroup = `formulas vector {
	formula dot(a: Vector, b: Vector) -> int {
		return a.x * b.x + a.y * b.y;
	}

	formula lengthSquared(v: Vector) -> int {
		return dot(v, v);
	}

	formula scaled(v: Vector, k: int) -> Vector {
		return Vector(x: v.x * k, y: v.y * k);
	}

	formula power(base: int, exp: int) -> int {
		if (exp == 0) {
			return 1;
		}
		return base * power(base, exp - 1);
	}
}`

// checkGeo checks srcs as the package `geo`, alongside Vector and the
// vector group.
func checkGeo(t *testing.T, srcs ...string) []Diagnostic {
	t.Helper()
	files := parseAll(t, append([]string{vectorModel, vectorGroup}, srcs...)...)
	return CheckPackage(files, nil, "geo", nil)
}

func TestFormulasAreCallableFromEveryKind(t *testing.T) {
	diags := checkGeo(t,
		"use geo.vector;\n\nrule isLong(v: Vector) -> bool {\n\treturn vector.lengthSquared(v) > 100;\n}",
		"use geo.vector;\n\nconversion doubled(v: Vector) -> Vector {\n\treturn vector.scaled(v, k: 2);\n}",
		"use geo.vector;\n\nactivity area(v: Vector) -> int {\n\treturn vector.dot(a: v, b: v);\n}",
		"use geo.vector;\n\nworkflow cube(n: int) -> int {\n\treturn vector.power(n, 3);\n}",
		"use geo.vector as vec;\n\ngateway probe(v: Vector) -> int\n\trequires Socket\n{\n\treturn vec.lengthSquared(v);\n}",
	)
	if len(diags) != 0 {
		t.Errorf("unexpected diagnostics: %+v", diags)
	}
}

func TestFormulaCallsAreTyped(t *testing.T) {
	diags := checkGeo(t,
		"use geo.vector;\n\nrule bad(v: Vector) -> string {\n\treturn vector.lengthSquared(v);\n}",
		"use geo.vector;\n\nrule badArg(n: int) -> int {\n\treturn vector.lengthSquared(n);\n}",
		"use geo.vector;\n\nrule missing(v: Vector) -> int {\n\treturn vector.norm(v);\n}",
	)
	if got := rules(diags)["A1"]; got != 2 {
		t.Errorf("got %d A1, want 2 (wrong return use, wrong argument): %+v", got, diags)
	}
	if !hasMessage(diags, `formulas group vector has no formula "norm"`) {
		t.Errorf("missing member not reported: %+v", diags)
	}
}

func TestFormulaRestrictionsAreK4K5(t *testing.T) {
	diags := checkGeo(t, `formulas checks {
	formula fetch(s: string) -> int requires Socket {
		return 1;
	}

	formula sqrt(x: int) -> int;
}`)
	got := rules(diags)
	for _, rule := range []string{"K4", "K5"} {
		if got[rule] != 1 {
			t.Errorf("got %d %s, want 1: %+v", got[rule], rule, diags)
		}
	}
}

// ADR 0151 §1: a formula may return a Result, a rule handles it like any
// other, and a formula calling another propagates it with ?.
func TestAFormulaMaySayWhyItFailed(t *testing.T) {
	diags := checkGeo(t, `enum GeoError {
	Negative
}`, `enum ShapeError {
	BadSide
}`, `formulas checks {
	formula side(n: int) -> Result<int, GeoError> {
		if (n < 0) {
			return Err(GeoError.Negative);
		}
		return Ok(n);
	}

	formula area(n: int) -> Result<int, GeoError> {
		s = side(n)?;
		return Ok(s * s);
	}
}`, `use geo.checks;

rule squareArea(n: int) -> Result<int, ShapeError> {
	return mapErr(e in checks.area(n)): ShapeError.BadSide;
}`)
	if len(diags) != 0 {
		t.Errorf("diags = %+v, want none", diags)
	}
}

func TestFormulaCallsOnlyFormulasB11(t *testing.T) {
	diags := checkGeo(t,
		"rule positive(n: int) -> bool {\n\treturn n > 0;\n}",
		"capability Store {\n\tgateway get(id: string) -> int\n\t\trequires Socket\n\t{\n\t\treturn 1;\n\t}\n}",
		`formulas leaky {
	formula viaRule(n: int) -> bool {
		return positive(n);
	}

	formula viaGroup(id: string) -> int {
		return Store.get(id);
	}
}`)
	if got := rules(diags)["B11"]; got != 2 {
		t.Errorf("got %d B11, want 2 (a rule, a capability group): %+v", got, diags)
	}
}

func TestFormulaMayCallAnotherGroup(t *testing.T) {
	diags := checkGeo(t, "use geo.vector;\n\nformulas shapes {\n\tformula diagonal(v: Vector) -> int {\n\t\treturn vector.lengthSquared(v);\n\t}\n}")
	if len(diags) != 0 {
		t.Errorf("unexpected diagnostics: %+v", diags)
	}
}

// TestGroupMustBeImportedEvenInItsOwnPackage is §2.5: a group's visibility
// is stated at the top of each file that uses it, and with the package's
// path known, the import must name it.
func TestGroupMustBeImportedEvenInItsOwnPackage(t *testing.T) {
	diags := checkGeo(t,
		"rule isLong(v: Vector) -> bool {\n\treturn vector.lengthSquared(v) > 100;\n}",
		"use elsewhere.vector;\n\nrule isShort(v: Vector) -> bool {\n\treturn vector.lengthSquared(v) < 100;\n}",
	)
	if n := countMessages(diags, "formulas group vector is not imported"); n != 2 {
		t.Errorf("got %d not-imported reports, want 2: %+v", n, diags)
	}
}

// TestMembersAreUnqualifiedOnlyInsideTheirGroup is §2.1: no formula is ever
// reachable by a bare name outside its own group.
func TestMembersAreUnqualifiedOnlyInsideTheirGroup(t *testing.T) {
	diags := checkGeo(t, "use geo.vector;\n\nrule isLong(v: Vector) -> bool {\n\treturn lengthSquared(v) > 100;\n}")
	if !hasMessage(diags, `undefined name "lengthSquared"`) {
		t.Errorf("bare member call outside its group not rejected: %+v", diags)
	}
}

// TestGroupNameOnlyCollidesWhereImported is §2.5's reason for importing
// every group: a local name only meets a group name in a file that imports
// it, and there it is G4.
func TestGroupNameOnlyCollidesWhereImported(t *testing.T) {
	clean := checkGeo(t, "rule count(vector: List<int>) -> int {\n\treturn vector.length();\n}")
	if len(clean) != 0 {
		t.Errorf("a local named like an unimported group was rejected: %+v", clean)
	}
	diags := checkGeo(t, "use geo.vector;\n\nrule count(vector: List<int>) -> int {\n\treturn vector.length();\n}")
	if got := rules(diags)["G4"]; got != 2 {
		t.Errorf("got %d G4, want 2 (the parameter and the import): %+v", got, diags)
	}
}

func TestGroupNamesAreLowercaseN1(t *testing.T) {
	diags := checkGeo(t,
		"formulas Shapes {\n\tformula Area(n: int) -> int {\n\t\treturn n;\n\t}\n}",
		"use geo.vector as Vec;\n\nrule isLong(v: Vector) -> bool {\n\treturn Vec.lengthSquared(v) > 100;\n}",
	)
	got := rules(diags)
	if got["N1"] != 2 || got["N2"] != 1 {
		t.Errorf("got N1=%d N2=%d, want 2 and 1: %+v", got["N1"], got["N2"], diags)
	}
}

func TestGatewayMayNotRequireAFormulasGroup(t *testing.T) {
	diags := checkGeo(t, "use geo.vector;\n\ngateway probe(v: Vector) -> int\n\trequires vector\n{\n\treturn 1;\n}")
	if !hasMessage(diags, "which is a formulas group, not a capability") {
		t.Errorf("requires naming a formulas group not rejected: %+v", diags)
	}
}

func TestFormulasGroupAcrossPackages(t *testing.T) {
	geometry := buildDep(t, "acme.geometry", nil, nil, vectorModel, vectorGroup)
	app := types.Packages{"acme.geometry": geometry}
	clean := mustParse(t, "use acme.geometry;\nuse acme.geometry.vector;\n\nrule isLong(v: geometry.Vector) -> bool {\n\treturn vector.lengthSquared(v) > 100;\n}")
	if diags := Check([]*syntax.File{clean}, app); len(diags) != 0 {
		t.Errorf("unexpected diagnostics: %+v", diags)
	}
	bad := mustParse(t, "use acme.geometry.vector;\n\nrule isLong(n: int) -> bool {\n\treturn vector.lengthSquared(n) > 100;\n}")
	if got := rules(Check([]*syntax.File{bad}, app))["A1"]; got != 1 {
		t.Errorf("got %d A1 for a wrong argument across packages, want 1", got)
	}
	missing := mustParse(t, "use acme.geometry.matrix;\n\nrule isLong(n: int) -> bool {\n\treturn n > 1;\n}")
	if !hasMessage(Check([]*syntax.File{missing}, app), `has no capability or formulas group "matrix"`) {
		t.Errorf("import of a missing group not reported")
	}
}

func hasMessage(diags []Diagnostic, substr string) bool {
	return countMessages(diags, substr) > 0
}

func countMessages(diags []Diagnostic, substr string) int {
	n := 0
	for _, d := range diags {
		if strings.Contains(d.Msg, substr) {
			n++
		}
	}
	return n
}

// ADR 0151 §6: a formulas group may keep private helpers. A member calls
// one, nothing outside the file can, and a helper calls only formulas.
func TestAFormulasGroupKeepsPrivateHelpers(t *testing.T) {
	group := `formulas pad {
	formula two(n: int) -> string {
		return zeroPad(n);
	}
}

private {
	zeroPad(n: int) -> string {
		if (n < 10) {
			return "0${n}";
		}
		return "${n}";
	}
}`
	if diags := checkGeo(t, group, "use geo.pad;\n\nrule label(n: int) -> string {\n\treturn pad.two(n);\n}"); len(diags) != 0 {
		t.Errorf("diags = %+v, want none", diags)
	}
	diags := checkGeo(t, group, "use geo.pad;\n\nrule leak(n: int) -> string {\n\treturn pad.zeroPad(n);\n}")
	if len(diags) != 1 || !strings.Contains(diags[0].Msg, `has no formula "zeroPad"`) {
		t.Errorf("a helper called from outside = %+v", diags)
	}
	diags = checkGeo(t, "rule positive(n: int) -> bool {\n\treturn n > 0;\n}", `formulas leaky {
	formula sign(n: int) -> int {
		return helper(n);
	}
}

private {
	helper(n: int) -> int {
		if (positive(n)) {
			return 1;
		}
		return 0;
	}
}`)
	if got := rules(diags); got["B11"] != 1 {
		t.Errorf("a helper calling a rule = %+v, want one B11", diags)
	}
}

// TestAFormulaMayNotFailTheWayARuleFailsK6 is ADR 0151 §7: a formula that
// returns the error a rule in its package returns is a decision a rule could
// call. A formula's own format error, or one another package declares, is
// what §1 allows, and so is a string error where no rule fails with one.
func TestAFormulaMayNotFailTheWayARuleFailsK6(t *testing.T) {
	orderError := "enum OrderError {\n\tTooMany(n: int),\n\tBadSide\n}"
	checkOrder := `use geo.limits;

rule checkOrder(n: int) -> Result<int, OrderError> {
	q = limits.validQuantity(n)?;
	return Ok(q);
}`
	diags := checkGeo(t, orderError, checkOrder, `formulas limits {
	formula validQuantity(n: int) -> Result<int, OrderError> {
		if (n > 100) {
			return Err(OrderError.TooMany(n));
		}
		return Ok(n);
	}
}`)
	if got := rules(diags)["K6"]; got != 1 || countMessages(diags, "which is what rule checkOrder fails with") != 1 {
		t.Errorf("got %d K6, want 1 naming checkOrder: %+v", got, diags)
	}

	// The same through a private helper of the group.
	diags = checkGeo(t, orderError, checkOrder, `formulas limits {
	formula validQuantity(n: int) -> Result<int, OrderError> {
		return capped(n);
	}
}

private {
	capped(n: int) -> Result<int, OrderError> {
		return Ok(n);
	}
}`)
	if got := rules(diags)["K6"]; got != 2 {
		t.Errorf("got %d K6, want 2 (the member and its helper): %+v", got, diags)
	}
}

func TestAFormulaMayFailWithAFormatsErrorK6(t *testing.T) {
	diags := checkGeo(t, "enum OrderError {\n\tBadLine\n}", "enum CsvError {\n\tUnclosedQuote(at: int)\n}",
		`use geo.csv;

rule importOrder(line: string) -> Result<List<string>, OrderError> {
	return mapErr(e in csv.parseLine(line)): OrderError.BadLine;
}`, `formulas csv {
	formula parseLine(line: string) -> Result<List<string>, CsvError> {
		if (line == "") {
			return Err(CsvError.UnclosedQuote(at: 0));
		}
		return Ok([line]);
	}

	formula firstField(line: string) -> Result<string, string> {
		return Ok(line);
	}
}`)
	if len(diags) != 0 {
		t.Errorf("diags = %+v, want none", diags)
	}
}

// TestAPackageWithNoRulesIsNotK6 is the drivers' case: no rule, so any
// error, its own or a standard interface's, is a format's.
func TestAPackageWithNoRulesIsNotK6(t *testing.T) {
	diags := checkGeo(t, "enum WireError {\n\tShort\n}", `formulas wire {
	formula frame(n: int) -> Result<int, WireError> {
		return Ok(n);
	}
}`)
	if len(diags) != 0 {
		t.Errorf("diags = %+v, want none", diags)
	}
}

// TestARuleMayNotFailWithAPrimitiveF3 is ADR 0151 §8: a rule's error is a
// type its callers can match on. With none failing with string, a formula's
// string error collides with nothing, so it isn't K6 too.
func TestARuleMayNotFailWithAPrimitiveF3(t *testing.T) {
	diags := checkGeo(t, `rule refundable(n: int) -> Result<int, string> {
	return Ok(n);
}`, `rule rounded(n: int) -> Result<int, int> {
	return Ok(n);
}`, `formulas money {
	formula affordable(n: int) -> Result<int, string> {
		return Err("insufficient funds");
	}
}`)
	if got := rules(diags); got["F3"] != 2 || got["K6"] != 0 || len(diags) != 2 {
		t.Errorf("got %v, want 2 F3 and nothing else: %+v", got, diags)
	}
	if countMessages(diags, "rule refundable fails with string") != 1 {
		t.Errorf("the F3 message doesn't name the rule: %+v", diags)
	}
}

// TestAnOwnGroupBesideAnImportedGroupsRow is Hearsay's G78: a file imports
// its own package's formulas group and another package's capability group
// (not the package), and reads a field of a row the capability returns.
// Finding the row's package looked through the file's groups, and the own
// group has no package.
func TestAnOwnGroupBesideAnImportedGroupsRow(t *testing.T) {
	store := buildDep(t, "acme.store", nil, nil,
		"model Row {\n\tuserId: string;\n}",
		"capability Rows {\n\tgateway all() -> List<Row>\n\t\trequires Socket\n\t{\n\t\treturn [];\n\t}\n}",
	)
	app := types.Packages{"acme.store": store}
	files := parseAll(t, vectorModel, vectorGroup,
		"use acme.store.Rows;\nuse geo.vector;\n\nactivity userIds() -> List<string> {\n\treturn map(row in Rows.all()): row.userId;\n}")
	for range 20 {
		if diags := CheckPackage(files, app, "geo", nil); len(diags) != 0 {
			t.Fatalf("unexpected diagnostics: %+v", diags)
		}
	}
}
