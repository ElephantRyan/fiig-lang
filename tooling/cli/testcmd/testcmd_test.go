package testcmd

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writePackage writes files, keyed by path, under a new directory.
func writePackage(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runJSON runs `fiig test -json` on root and returns the exit code and
// the results by test name.
func runJSON(t *testing.T, root string) (int, map[string]Result) {
	t.Helper()
	return runJSONWith(t, root, "")
}

// runJSONWith is runJSON with -env-file envFile. It runs the tests with
// both engines, compiled and the tree walk, and fails t if any result
// differs between them but for its duration (ADR 0154 §3): every test
// here is also a test that the two agree.
func runJSONWith(t *testing.T, root, envFile string) (int, map[string]Result) {
	t.Helper()
	code, results := runEngine(t, root, envFile, false)
	walkCode, walked := runEngine(t, root, envFile, true)
	if walkCode != code {
		t.Errorf("compiled exited %d, the tree walk %d", code, walkCode)
	}
	for name, res := range results {
		w, ok := walked[name]
		res.DurationMS, w.DurationMS = 0, 0
		if !ok || !reflect.DeepEqual(res, w) {
			t.Errorf("%s: compiled %+v, the tree walk %+v", name, res, w)
		}
	}
	if len(walked) != len(results) {
		t.Errorf("compiled ran %d tests, the tree walk %d", len(results), len(walked))
	}
	return code, results
}

// runEngine is one run of `fiig test -json`, on the tree walk when walk.
func runEngine(t *testing.T, root, envFile string, walk bool) (int, map[string]Result) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Read while the run writes, so a package with many tests doesn't
	// fill the pipe and block it.
	lines := make(chan []string, 1)
	go func() {
		var read []string
		scanner := bufio.NewScanner(r)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			read = append(read, scanner.Text())
		}
		io.Copy(io.Discard, r)
		lines <- read
	}()
	stdout := os.Stdout
	os.Stdout = w
	code := run(root, "", "", envFile, 5*time.Second, false, true, walk, nil, nil)
	os.Stdout = stdout
	w.Close()
	results := map[string]Result{}
	for _, line := range <-lines {
		var res Result
		if err := json.Unmarshal([]byte(line), &res); err != nil {
			t.Fatalf("not a result line: %q", line)
		}
		results[res.Name] = res
	}
	return code, results
}

var program = map[string]string{
	"enums/problem.fiig": `enum Problem {
    TooBig(limit: int),
    Blank
}
`,
	"rules/check_size.fiig": `rule checkSize(n: int) -> Result<int, Problem> {
    if (n > 10) {
        return Err(Problem.TooBig(10));
    }
    return Ok(n);
}
`,
	"capabilities/ledger.fiig": `capability Ledger {
    gateway record(entry: string) -> Result<None, string>
        requires Socket
    {
        return Ok(None);
    }
}
`,
	"activities/pay.fiig": `activity pay(entry: string) -> Result<None, string> {
    Ledger.record(entry)?;
    return Ok(None);
}
`,
}

func withTests(tests map[string]string) map[string]string {
	files := map[string]string{}
	for k, v := range program {
		files[k] = v
	}
	for k, v := range tests {
		files[k] = v
	}
	return files
}

func TestPassingTestsExitZero(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/too_big.fiig": `test tooBigIsRefused {
    expect checkSize(11) is Err(problem);
    expect problem == Problem.TooBig(10);
    expect checkSize(3) is Ok(_);
}
`,
		"tests/pays.fiig": `test paysTheLedger {
    fake Ledger {
        gateway record(entry: string) -> Result<None, string> {
            expect entry == "o-1";
            return Ok(None);
        }
    }
    expect pay("o-1") is Ok(_);
    expect calls(Ledger.record) == 1;
    expect Clock.now() == 1767225600000;
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 2 {
		t.Fatalf("want 2 passing tests and exit 0, got %d: %+v", code, results)
	}
}

func TestFailuresAreReportedWithTheirValues(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/fails.fiig": `test failsOnPurpose {
    expect checkSize(3) == checkSize(3) is Ok(_);
}
`,
	}))
	if code, _ := runJSON(t, root); code != 2 {
		t.Fatalf("a test that doesn't check: want exit 2, got %d", code)
	}

	root = writePackage(t, withTests(map[string]string{
		"tests/fails.fiig": `test failsOnPurpose {
    expect checkSize(3) is Err(_);
    expect checkSize(11) is Ok(n);
    expect n == 99;
}
`,
		"tests/compares.fiig": `test comparesWrongly {
    expect checkSize(11) is Err(problem);
    expect problem == Problem.Blank;
    expect 1 + 1 == 3;
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 1 {
		t.Fatalf("want exit 1, got %d", code)
	}
	fails := results["failsOnPurpose"].Failures
	// The failed `is Err(_)` binds nothing, so the test goes on; the failed
	// `is Ok(n)` binds n, so it stops before `expect n == 99`.
	if len(fails) != 2 || fails[0].Value != "Ok(3)" || fails[1].Line != 3 || fails[1].Source != "expect checkSize(11) is Ok(n)" {
		t.Fatalf("want two `is` failures with their values, got %+v", fails)
	}
	compares := results["comparesWrongly"].Failures
	if len(compares) != 2 || compares[0].Left != "Problem.TooBig(10)" || compares[0].Right != "Problem.Blank" || compares[1].Left != "2" {
		t.Fatalf("want both comparisons reported with each side, got %+v", compares)
	}
}

func TestAConfigIsFakedPerTest(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"config/shop.fiig": `wire Shop {
    greeting: string from env "SHOP_GREETING";
    token: Secret from env "SHOP_TOKEN";
}
`,
		"activities/greet.fiig": `activity greet(name: string) -> string {
    if (Shop.token.matches("t-1")) {
        return "${Shop.greeting}, ${name}";
    }
    return "who are you?";
}
`,
		"tests/greets.fiig": `test greetsByConfig {
    fake Shop {
        greeting: "Hello";
        token: "t-1";
    }
    expect greet("Ada") == "Hello, Ada";
}
`,
		"tests/unfaked.fiig": `test readsUnfakedConfig {
    expect greet("Ada") == "Hello, Ada";
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 1 || results["greetsByConfig"].Outcome != "pass" {
		t.Fatalf("want greetsByConfig to pass, got %d: %+v", code, results)
	}
	unfaked := results["readsUnfakedConfig"].Failures
	if len(unfaked) != 1 || !strings.Contains(unfaked[0].Message, "SHOP_TOKEN") {
		t.Fatalf("want one failure naming SHOP_TOKEN, got %+v", unfaked)
	}
}

// Hearsay G53 and G54: a `Secret | None` field is faked by a literal or
// None, and -env-file gives a test what it reads but doesn't fake.
func TestOptionalConfigInTests(t *testing.T) {
	files := withTests(map[string]string{
		"config/shop.fiig": `wire Shop {
    url: string | None from env "SHOP_URL";
    token: Secret | None from env "SHOP_TOKEN";
}
`,
		"activities/token_set.fiig": `activity tokenSet() -> bool {
    return match (Shop.token) {
        None -> false,
        given -> true
    }
}
`,
		"activities/url_set.fiig": `activity urlSet() -> bool {
    return match (Shop.url) {
        None -> false,
        given -> true
    }
}
`,
		"tests/token.fiig": `test aLiteralIsTheToken {
    fake Shop { token: "t-1"; }
    expect tokenSet();
}

test noneIsNoToken {
    fake Shop { token: None; }
    expect !tokenSet();
}
`,
		"tests/url.fiig": `test urlFromTheEnvFile {
    expect urlSet();
}
`,
	})
	root := writePackage(t, files)
	envFile := filepath.Join(root, "test.env")
	if err := os.WriteFile(envFile, []byte("SHOP_URL=https://x.test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, results := runJSONWith(t, root, envFile)
	if code != 0 || len(results) != 3 {
		t.Fatalf("want 3 passing tests and exit 0, got %d: %+v", code, results)
	}
	// Without the file, reading the optional url fails the test naming it
	// (ADR 0091 §5, Hearsay G68), rather than reading None.
	code, results = runJSON(t, root)
	failed := results["urlFromTheEnvFile"]
	if code != 1 || failed.Outcome == "pass" || len(failed.Failures) == 0 || !strings.Contains(failed.Failures[0].Message, "this test reads Shop.url (SHOP_URL), which it doesn't fake") {
		t.Fatalf("want urlFromTheEnvFile to fail naming Shop.url, got %d: %+v", code, results)
	}
	// It names both ways to read None on purpose (Trace G6).
	if msg := failed.Failures[0].Message; !strings.Contains(msg, "`fake Shop { url: None; }`") || !strings.Contains(msg, "a line `SHOP_URL=`") {
		t.Errorf("the failure doesn't say how to read None: %s", msg)
	}
}

// Hearsay G68: a test that expects an optional config to be unset says so,
// with `fake ... { field: None }` or `NAME=` in the env file. Leaving it out
// isn't one of those ways: the read fails, as a required one does.
func TestAnUnfakedOptionalConfigFailsTheTest(t *testing.T) {
	files := withTests(map[string]string{
		"config/plain.fiig": `wire Plain {
    url: string | None from env "PLAIN_URL";
}
`,
		"activities/url_set.fiig": `activity urlSet() -> bool {
    return match (Plain.url) {
        None -> false,
        given -> true
    }
}
`,
		"tests/plain.fiig": `test plainIsUnset {
    expect !urlSet();
}
`,
	})
	root := writePackage(t, files)
	if code, results := runJSON(t, root); code != 1 || results["plainIsUnset"].Outcome == "pass" {
		t.Fatalf("an unfaked optional config passed: %d %+v", code, results)
	}
	envFile := filepath.Join(root, "test.env")
	if err := os.WriteFile(envFile, []byte("PLAIN_URL=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, results := runJSONWith(t, root, envFile); code != 0 {
		t.Fatalf("PLAIN_URL= in the env file is unset on purpose: %d %+v", code, results)
	}
	files["tests/plain.fiig"] = "test plainIsUnset {\n    fake Plain { url: None; }\n    expect !urlSet();\n}\n"
	if code, results := runJSON(t, writePackage(t, files)); code != 0 {
		t.Fatalf("fake Plain { url: None } is unset on purpose: %d %+v", code, results)
	}
}

// ADR 0102 §2: a test file holds many tests, sharing its private block.
func TestManyTestsInOneFileShareHelpers(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/check_size.fiig": `test smallIsFine {
    expect checkSize(small()) is Ok(_);
}

test bigIsRefused {
    expect checkSize(small() + 8) is Err(_);
}

private {
    small() -> int {
        return 3;
    }
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 2 {
		t.Fatalf("want 2 passing tests and exit 0, got %d: %+v", code, results)
	}
}

// Hearsay G73: a fake's gateway runs in its test file's scope, so it can
// call the file's private helpers, as the checker already allowed.
func TestAFakeCallsItsFilesPrivateHelper(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/pays.fiig": `test paysThroughAHelper {
    fake Ledger {
        gateway record(entry: string) -> Result<None, string> {
            return accepted(entry);
        }
    }
    expect pay("o-1") is Ok(_);
}

private {
    accepted(entry: string) -> Result<None, string> {
        if (entry == "o-1") {
            return Ok(None);
        }
        return Err(entry);
    }
}
`,
	}))
	if code, results := runJSON(t, root); code != 0 || results["paysThroughAHelper"].Outcome != "pass" {
		t.Fatalf("want a pass, got %d: %+v", code, results)
	}
}

// ADR 0091 §5 (Hearsay): Clock.sleep in a test moves the test clock forward
// at once, and code under test sees the later time.
func TestClockSleepMovesTheTestClock(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/sleep.fiig": `test aDayLater {
    expect Clock.now() == 1767225600000;
    Clock.sleep(24 * 60 * 60 * 1000);
    expect Clock.now() == 1767312000000;
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 1 {
		t.Fatalf("want 1 passing test and exit 0, got %d: %+v", code, results)
	}
}

// ADR 0140 under `fiig test` (Hearsay G70): a setting is known to every test
// package that reaches it, and a Settings call reaches the field it names.
func TestSettingsAreKnownToEveryTestPackage(t *testing.T) {
	root := writePackage(t, map[string]string{
		"fiig.pkg.json": `{"path": "probe", "kind": "application", "version": "0.1.0", "capabilities": ["Settings"]}`,
		"src/cfg/Abs.fiig": `wire Abs {
    url: string | None from setting "abs.url" ?? env "ABS_URL";
}
`,
		"src/cfg/Sign.fiig": `wire Sign {
    name: string | None from setting "sign.name" ?? env "SIGN_NAME";
}
`,
		"src/cfg/AbsUrl.fiig": `activity absUrl() -> string | None {
    return Abs.url;
}
`,
		"src/cfg/SaveUrl.fiig": `activity saveUrl(url: string) -> Result<None, SettingError> {
    return saveUrlSetting(url);
}
`,
		"src/cfg/SaveUrlSetting.fiig": `gateway saveUrlSetting(url: string) -> Result<None, SettingError>
    requires Settings
{
    return Settings.save("abs.url", url, by: "t");
}
`,
		"src/cfg/NameSaved.fiig": `activity nameSaved() -> bool {
    return nameSource() == SettingSource.Saved;
}
`,
		"src/cfg/NameSource.fiig": `gateway nameSource() -> SettingSource
    requires Settings
{
    return Settings.source("sign.name");
}
`,
		"src/other/OtherUrl.fiig": `use probe.cfg;

activity otherUrl() -> string | None {
    return cfg.absUrl();
}
`,
		"src/third/ThirdSaved.fiig": `use probe.cfg;

activity thirdSaved() -> bool {
    return cfg.nameSaved();
}
`,
		"test/third/ThirdSaved.fiig": `test aThirdPackageAsksTheOtherSetting {
    expect !thirdSaved();
}
`,
		"test/cfg/NameSaved.fiig": `test aSourceAloneReachesItsField {
    expect !nameSaved();
}
`,
		"test/other/OtherUrl.fiig": `use probe.cfg;

test anotherPackageSavesAndReads {
    expect cfg.saveUrl("https://abs.test") is Ok(_);
    expect otherUrl() == "https://abs.test";
}
`,
	})
	if code, results := runJSON(t, root); code != 0 {
		t.Fatalf("settings in two test packages: %d %+v", code, results)
	}
}

// Hearsay G72: a test asks where a setting an imported package reads gets
// its value, though its own package reads no setting.
func TestATestAsksTheSourceOfAnImportedSetting(t *testing.T) {
	files := map[string]string{
		"fiig.pkg.json": `{"path": "probe", "kind": "application", "version": "0.1.0", "capabilities": ["Settings"]}`,
		"src/cfg/Abs.fiig": `wire Abs {
    url: string | None from setting "abs.url" ?? env "ABS_URL";
    mode: string from setting "abs.mode" = "local";
}
`,
		"src/cfg/SaveUrl.fiig": `activity saveUrl(url: string) -> Result<None, SettingError> {
    return saveUrlSetting(url);
}
`,
		"src/cfg/SaveUrlSetting.fiig": `gateway saveUrlSetting(url: string) -> Result<None, SettingError>
    requires Settings
{
    return Settings.save("abs.url", url, by: "t");
}
`,
		"src/admin/Change.fiig": `use probe.cfg;

activity change(url: string) -> Result<None, SettingError> {
    return cfg.saveUrl(url);
}
`,
		"test/admin/Change.fiig": `use probe.cfg;

test sourcesOfAnotherPackagesSettings {
    expect Settings.source("abs.url") == SettingSource.Unset;
    expect Settings.source("abs.mode") == SettingSource.Default;
    expect change("https://abs.test") is Ok(_);
    expect Settings.source("abs.url") == SettingSource.Saved;
}

test aDeploymentValue {
    fake cfg.Abs { url: "https://env.test"; }
    expect Settings.source("abs.url") == SettingSource.Deployment;
}
`,
	}
	if code, results := runJSON(t, writePackage(t, files)); code != 0 || len(results) != 2 {
		t.Fatalf("a test asking about an imported setting: %d %+v", code, results)
	}
	files["test/admin/Change.fiig"] = `use probe.cfg;

test typo {
    expect Settings.source("abs.ulr") == SettingSource.Unset;
}
`
	if code, _ := runJSON(t, writePackage(t, files)); code != 2 {
		t.Fatalf("a setting no package reads: want exit 2 (doesn't check), got %d", code)
	}
	files["src/other/OtherAbs.fiig"] = `wire OtherAbs {
    url: string | None from setting "abs.url";
}
`
	files["test/admin/Change.fiig"] = `use probe.cfg;
use probe.other;

test twoOwners {
    expect Settings.source("abs.url") == SettingSource.Unset;
}
`
	if code, _ := runJSON(t, writePackage(t, files)); code != 2 {
		t.Fatalf("a setting two imported packages read: want exit 2 (doesn't check), got %d", code)
	}
}

// Hearsay G71: a fake of a setting field stands in for its env source (ADR
// 0140 §1), so the declared order decides: an admin saves over the
// deployment's value and clears back to it, an env-first field refuses the
// save, and a hard setting saved waits for a restart.
func TestAFakeIsTheEnvSourceOfASetting(t *testing.T) {
	root := writePackage(t, map[string]string{
		"fiig.pkg.json": `{"path": "probe", "kind": "application", "version": "0.1.0", "capabilities": ["Settings"]}`,
		"src/cfg/Abs.fiig": `wire Abs {
    url: string | None from setting "abs.url" ?? env "ABS_URL";
    token: string | None from env "ABS_TOKEN" ?? setting "abs.token";
    workers: int from setting "abs.workers" on restart ?? env "ABS_WORKERS" = 4;
}
`,
		"src/cfg/Url.fiig": `activity url() -> string | None {
    return Abs.url;
}
`,
		"src/cfg/Token.fiig": `activity token() -> string | None {
    return Abs.token;
}
`,
		"src/cfg/Workers.fiig": `activity workers() -> int {
    return Abs.workers;
}
`,
		"src/cfg/Save.fiig": `activity save(name: string, text: string) -> Result<None, SettingError> {
    return saveSetting(name, text);
}
`,
		"src/cfg/SaveSetting.fiig": `gateway saveSetting(name: string, text: string) -> Result<None, SettingError>
    requires Settings
{
    return match (name) {
        "abs.url" -> Settings.save("abs.url", text, by: "t"),
        "abs.token" -> Settings.save("abs.token", text, by: "t"),
        _ -> Settings.save("abs.workers", text, by: "t")
    };
}
`,
		"src/cfg/ClearUrl.fiig": `activity clearUrl() -> Result<None, SettingError> {
    return clearUrlSetting();
}
`,
		"src/cfg/ClearUrlSetting.fiig": `gateway clearUrlSetting() -> Result<None, SettingError>
    requires Settings
{
    return Settings.clear("abs.url", by: "t");
}
`,
		"src/cfg/Source.fiig": `activity source(name: string) -> SettingSource {
    return sourceOf(name);
}
`,
		"src/cfg/SourceOf.fiig": `gateway sourceOf(name: string) -> SettingSource
    requires Settings
{
    return match (name) {
        "abs.url" -> Settings.source("abs.url"),
        "abs.token" -> Settings.source("abs.token"),
        _ -> Settings.source("abs.workers")
    };
}
`,
		"test/cfg/Abs.fiig": `test anAdminSavesOverTheDeploymentAndGoesBack {
    fake Abs {
        url: "https://env.test";
    }
    expect url() == "https://env.test";
    expect source("abs.url") == SettingSource.Deployment;
    expect save("abs.url", "https://saved.test") is Ok(_);
    expect url() == "https://saved.test";
    expect source("abs.url") == SettingSource.Saved;
    expect clearUrl() is Ok(_);
    expect url() == "https://env.test";
    expect source("abs.url") == SettingSource.Deployment;
}

test anEnvFirstFieldRefusesTheSave {
    fake Abs {
        token: "env-token";
    }
    expect save("abs.token", "saved") is Err(SettingError.SetByDeployment);
    expect token() == "env-token";
    expect source("abs.token") == SettingSource.Deployment;
}

test aFakeOfNoneIsAnUnsetVariable {
    fake Abs {
        url: None;
    }
    expect source("abs.url") == SettingSource.Unset;
    expect save("abs.url", "https://saved.test") is Ok(_);
    expect url() == "https://saved.test";
}

test aHardSettingSavedWaitsForARestart {
    fake Abs {
        workers: 2;
    }
    expect workers() == 2;
    expect source("abs.workers") == SettingSource.Deployment;
    expect save("abs.workers", "8") is Ok(_);
    expect workers() == 2;
    expect source("abs.workers") == SettingSource.Pending;
}
`,
	})
	if code, results := runJSON(t, root); code != 0 {
		t.Fatalf("a fake as a setting's env source: %d %+v", code, results)
	}
}

// ADR 0155 (Trace G4): an expect compares a Result with == or !=, by
// variant and the value inside, on both engines.
func TestAnExpectComparesResults(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"tests/results.fiig": `test resultsCompare {
    expect checkSize(3) == Ok(3);
    expect checkSize(11) == Err(Problem.TooBig(10));
    expect checkSize(3) != Ok(4);
    expect checkSize(3) != Err(Problem.Blank);
}

test aWrongOutcomeFails {
    expect checkSize(11) == Ok(11);
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 1 || results["resultsCompare"].Outcome != "pass" {
		t.Fatalf("want resultsCompare to pass, got %d: %+v", code, results)
	}
	failed := results["aWrongOutcomeFails"]
	if failed.Outcome == "pass" || len(failed.Failures) != 1 || !strings.Contains(failed.Failures[0].Left, "Err") {
		t.Fatalf("want aWrongOutcomeFails to fail showing the Err, got %+v", failed)
	}
}

// ADR 0157 (Trace G5): a shared fake in the package's Fakes.fiig applies
// to every test of the package, in any of its test files, unless a test
// fakes the same target itself.
func TestASharedFakeAppliesToEveryTest(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"config/shop.fiig": `wire Shop {
    url: string from env "SHOP_URL";
}
`,
		"activities/shop_url.fiig": `activity shopUrl() -> string {
    return Shop.url;
}
`,
		"tests/Fakes.fiig": `fake Ledger {
    gateway record(entry: string) -> Result<None, string> {
        return Err("shared ${entry}");
    }
}

fake Shop {
    url: "https://shared.test";
}
`,
		"tests/shared.fiig": `test usesTheSharedFakes {
    expect pay("a") == Err("shared a");
    expect calls(Ledger.record) == 1;
    expect shopUrl() == "https://shared.test";
}
`,
		"tests/other.fiig": `test anotherFileUsesThemToo {
    expect pay("b") == Err("shared b");
}

test itsOwnFakeWins {
    fake Ledger {
        gateway record(entry: string) -> Result<None, string> {
            return Ok(None);
        }
    }

    expect pay("c") == Ok(None);
    expect shopUrl() == "https://shared.test";
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 3 {
		t.Fatalf("want 3 passing tests and exit 0, got %d: %+v", code, results)
	}
}

// Trace G8: a test whose call goes into a sibling package and back into its
// own reaches its own package's config and group, so its fakes, shared or
// its own, stand in for them.
func TestAFakeReachesThroughASiblingAndBack(t *testing.T) {
	root := writePackage(t, map[string]string{
		"fiig.pkg.json": `{"path": "probe", "kind": "application", "version": "0.1.0", "capabilities": ["Socket"]}`,
		"src/search/SearchConfig.fiig": `wire SearchConfig {
    url: string from env "SEARCH_URL";
}
`,
		"src/search/Index.fiig": `capability Index {
    gateway push(id: string) -> string
        requires Socket
    {
        return id;
    }
}
`,
		"src/search/Sync.fiig": `activity sync(id: string) -> string {
    return "${SearchConfig.url}/${Index.push(id)}";
}
`,
		"src/items/CreateItem.fiig": `use probe.search;

activity createItem(id: string) -> string {
    return search.sync(id);
}
`,
		"test/search/Fakes.fiig": `fake SearchConfig {
    url: "https://shared.test";
}

fake Index {
    gateway push(id: string) -> string {
        return "pushed-${id}";
    }
}
`,
		"test/search/Sync.fiig": `use probe.items;

test sharedFakesReachThroughItems {
    expect items.createItem("a") == "https://shared.test/pushed-a";
    expect calls(Index.push) == 1;
}

test ownFakeReachesThroughItems {
    fake SearchConfig {
        url: "https://own.test";
    }
    expect items.createItem("b") == "https://own.test/pushed-b";
}
`,
	})
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 2 {
		t.Fatalf("want 2 passing tests and exit 0, got %d: %+v", code, results)
	}
}

// ADR 0159 §5: a test reaches Log with no fake, and its lines go nowhere.
func TestATestReachesLogAndWritesNothing(t *testing.T) {
	root := writePackage(t, withTests(map[string]string{
		"activities/note.fiig": `activity note(text: string) -> int {
    Log.warn(text);
    return 1;
}
`,
		"tests/note.fiig": `test notes {
    expect note("mail is down") == 1;
}
`,
	}))
	code, results := runJSON(t, root)
	if code != 0 || len(results) != 1 {
		t.Fatalf("want 1 passing test and exit 0, got %d: %+v", code, results)
	}
}
