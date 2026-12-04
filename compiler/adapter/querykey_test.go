package adapter

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// Trace G9: a query key is read by the key, and the placeholder names the
// parameter, so a key may be a keyword such as limit.
var queryKeyProgram = []string{
	`workflow page(pageSize: int | None, from: int) -> string {
    return "${pageSize ?? 0}@${from}";
}`,
	`adapter http table {
    GET "/table?offset={from}&limit={pageSize}" -> page(pageSize: int | None, from: int)
        produces "application/json";
}`,
}

func TestAQueryKeyIsReadByItsKey(t *testing.T) {
	h := handlerFor(t, queryKeyProgram...)
	for path, want := range map[string]string{
		"/table?offset=3&limit=50":  `200 "50@3"`,
		"/table?offset=3":           `200 "0@3"`,
		"/table?from=3&pageSize=50": `400 {"error":"missing query value \"offset\""}`,
	} {
		code, _, body := serve(h, httptest.NewRequest("GET", path, nil))
		if got := fmt.Sprintf("%d %s", code, strings.TrimSpace(body)); got != want {
			t.Errorf("GET %s: got %s, want %s", path, got, want)
		}
	}

	var files []*syntax.File
	var ad *syntax.AdapterDecl
	for _, src := range queryKeyProgram {
		f, errs := parser.Parse(src)
		if len(errs) > 0 {
			t.Fatalf("parse: %v", errs)
		}
		files = append(files, f)
		for _, d := range f.Decls {
			if a, ok := d.(*syntax.AdapterDecl); ok {
				ad = a
			}
		}
	}
	u, _ := types.BuildUniverse(files)
	doc, err := GenerateOpenAPI(ad, u)
	if err != nil {
		t.Fatal(err)
	}
	get := doc["paths"].(map[string]any)["/table"].(map[string]any)["get"].(map[string]any)
	var names []string
	for _, p := range get["parameters"].([]any) {
		names = append(names, p.(map[string]any)["name"].(string))
	}
	if got, _ := json.Marshal(names); string(got) != `["offset","limit"]` {
		t.Errorf("OpenAPI parameters %s, want offset and limit", got)
	}
}
