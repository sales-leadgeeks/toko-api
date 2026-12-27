package httpserver_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every type that wraps an http.ResponseWriter has an Unwrap method. Without it
// http.ResponseController cannot reach the connection, and a stream behind that
// wrapper can neither flush nor lift the write timeout.
func TestResponseWriterWrappersUnwrap(t *testing.T) {
	wrappers, unwraps := map[string]string{}, map[string]bool{}
	fset := token.NewFileSet()
	for _, root := range []string{"../../internal", "../../cmd"} {
		require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if ts, ok := spec.(*ast.TypeSpec); ok && embedsResponseWriter(ts.Type) {
							wrappers[filepath.Dir(path)+"."+ts.Name.Name] = fset.Position(ts.Pos()).String()
						}
					}
				case *ast.FuncDecl:
					if d.Name.Name == "Unwrap" && d.Recv != nil {
						recv := d.Recv.List[0].Type
						if star, ok := recv.(*ast.StarExpr); ok {
							recv = star.X
						}
						if id, ok := recv.(*ast.Ident); ok {
							unwraps[filepath.Dir(path)+"."+id.Name] = true
						}
					}
				}
			}
			return nil
		}))
	}
	require.NotEmpty(t, wrappers)
	for name, pos := range wrappers {
		if !unwraps[name] {
			t.Errorf("%s: %s embeds http.ResponseWriter and needs an Unwrap method", pos, name)
		}
	}
}

func embedsResponseWriter(expr ast.Expr) bool {
	st, ok := expr.(*ast.StructType)
	if !ok {
		return false
	}
	for _, field := range st.Fields.List {
		if len(field.Names) > 0 {
			continue
		}
		if sel, ok := field.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "ResponseWriter" {
			return true
		}
	}
	return false
}
