package runprogram

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiig-lang/compiler/loader"
	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/types"
	"fiig-lang/internal/fixture"
)

// The Postgres driver's cost a query, against the fake server, for
// fiig-bench's http-db scenario (GAPS G7): one row by key, and a page of
// 20. go test -run - -bench Postgres ./tooling/runprogram

var pgBenchProgram = map[string]string{
	"fiig.pkg.json": `{
    "path": "pgbench.app",
    "kind": "application",
    "version": "1.0.0",
    "dependencies": { "com.degeneratedevelopment.postgres": "1.0.0" },
    "capabilities": ["Database", "Socket"],
    "nativeCapabilities": ["Database"]
}`,
	"product.fiig": `model Product {
    sku: string;
    name: string;
    priceCents: int;
    stock: int;
}`,
	"find_product.fiig": `gateway findProduct(sku: string) -> Product | None requires Database idempotent {
    return Database.queryOne("SELECT sku, name, price_cents AS priceCents, stock FROM products WHERE sku = ?", sku);
}`,
	"find_category.fiig": `gateway findCategory(category: string) -> List<Product> requires Database idempotent {
    return Database.queryMany("SELECT sku, name, price_cents AS priceCents, stock FROM products WHERE category = ? ORDER BY sku", category);
}`,
}

// products answers the two queries as http-db's seeded table would.
func products(sql string, params []pgParam) pgReply {
	columns := []string{"sku", "name", "pricecents", "stock"}
	oids := []int32{25, 25, 23, 23}
	row := func(i int) []*string {
		return []*string{text(fmt.Sprintf("SKU-%05d", i)), text(fmt.Sprintf("Product %d", i)),
			text(fmt.Sprint(199 + (i*37)%10000)), text(fmt.Sprint((i * 13) % 500))}
	}
	switch {
	case strings.Contains(sql, "WHERE sku"):
		return pgReply{columns: columns, oids: oids, rows: [][]*string{row(42)}, tag: "SELECT 1"}
	case strings.Contains(sql, "WHERE category"):
		var rows [][]*string
		for i := 20; i < 40; i++ {
			rows = append(rows, row(i))
		}
		return pgReply{columns: columns, oids: oids, rows: rows, tag: "SELECT 20"}
	}
	return pgReply{errCode: "42P01", errMsg: "unexpected query " + sql}
}

func pgBenchInterp(b *testing.B, port string) *runtime.Interp {
	root := b.TempDir()
	for name, src := range fixture.Module(pgBenchProgram) {
		os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	loaded, errs := loader.Load(root, nil)
	if len(errs) > 0 {
		b.Fatal(errs)
	}
	files, _, err := LoadFiles(root)
	if err != nil {
		b.Fatal(err)
	}
	if diags := Check(root, files, loaded.Packages); len(diags) > 0 {
		b.Fatal(diags)
	}
	u, _ := types.BuildUniverse(files)
	caps, err := runtime.LoadCapabilities(map[string]map[string]any{
		"Database": {"type": "driver", "driver": "com.degeneratedevelopment.postgres", "settings": pgSettings(port, "")},
	}, runtime.FactoryRegistry{"driver": runtime.DriverFactory})
	if err != nil {
		b.Fatal(err)
	}
	caps.Register("Socket", runtime.NewSocketProvider())
	RegisterDefaults(caps)
	in := runtime.New(u, caps)
	in.Imports, in.Groups, in.Packages = BuildImports(files, loaded.Packages), BuildGroups(files, loaded.Packages), loaded.Packages
	b.Cleanup(caps.Close)
	return in
}

func BenchmarkPostgres(b *testing.B) {
	server := &fakePostgres{auth: authTrust, handle: products}
	in := pgBenchInterp(b, server.listen(b))
	for _, c := range []struct {
		name, gateway, param, arg string
	}{
		{"one", "findProduct", "sku", "SKU-00042"},
		{"page", "findCategory", "category", "cat-001"},
	} {
		b.Run(c.name, func(b *testing.B) {
			args := map[string]runtime.Value{c.param: runtime.Str(c.arg)}
			if _, f := in.Call(context.Background(), c.gateway, args); f != nil {
				b.Fatal(f)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, f := in.Call(context.Background(), c.gateway, args); f != nil {
					b.Fatal(f)
				}
			}
		})
	}
}
