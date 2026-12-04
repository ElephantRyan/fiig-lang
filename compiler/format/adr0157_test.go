package format

import "testing"

// ADR 0157: fiig fmt keeps a test file's shared fakes before its tests,
// with their comments, a blank line after each.
func TestFormatKeepsSharedFakes(t *testing.T) {
	src := `use shop.search;

// Search is down in every test.
fake search.SearchApi {
    gateway index(id: string) -> Result<None, string> {
        return Err("down");
    }
}

fake Clock {
    now: 1700000000000;
}

test writesAnItem {
    expect true;
}
`
	got, errs := Format(src)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	if got != src {
		t.Errorf("got\n%s\nwant\n%s", got, src)
	}
}
