package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestStoreExcludesUnscopedMethods(t *testing.T) {
	check := func(name string, typ reflect.Type) {
		t.Helper()
		for i := 0; i < typ.NumMethod(); i++ {
			if method := typ.Method(i); strings.Contains(method.Name, "Unscoped") {
				t.Errorf("%s exposes %s", name, method.Name)
			}
		}
	}
	check("Store", reflect.TypeOf((*Store)(nil)).Elem())
	for _, typ := range []reflect.Type{reflect.TypeOf(Config{}), reflect.TypeOf(Router{}), reflect.TypeOf(routerStores{})} {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			check(typ.Name()+"."+field.Name, field.Type)
		}
	}
}

// Config.Store is the input to NewRouter. A handler reaching back through
// ro.cfg.Store would silently regain every subsystem's methods.
func TestOnlyNewRouterReadsConfigStore(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		ast.PreorderStack(file, nil, func(n ast.Node, stack []ast.Node) bool {
			field, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// The declaration directly under the file is a function or a
			// package-level declaration (in which case fn is nil).
			fn, _ := stack[1].(*ast.FuncDecl)
			switch field.Sel.Name {
			case "Store":
				if fn != nil && fn.Recv == nil && fn.Name.Name == "NewRouter" {
					return true
				}
				// Allow type declarations (blob.Store) and method calls
				// (atomic.Value.Store) regardless of the receiver's name.
				switch parent := stack[len(stack)-1].(type) {
				case *ast.Field, *ast.TypeSpec:
					return true
				case *ast.ValueSpec:
					if parent.Type == field {
						return true
					}
				case *ast.CallExpr:
					if parent.Fun == field {
						return true
					}
				}
				t.Errorf("%s: use the relevant subsystem in ro.stores instead of cfg.Store", fset.Position(field.Pos()))
			case "RenderReader", "RenderStore":
				// Only the explicit parameter is allowed. This also catches
				// assertions, type switches and aliases in handler code.
				if field.Sel.Name == "RenderStore" && fn != nil && fn.Name.Name == "RenderHandler" && field.End() <= fn.Type.Params.End() {
					return true
				}
				t.Errorf("%s: supply the render store explicitly to RenderHandler", fset.Position(field.Pos()))
			}
			return true
		})
	}
}

func TestRouterStoresUseNarrowInterfaces(t *testing.T) {
	stores := reflect.ValueOf(newRouterStores(&store.SQLiteStore{}))
	for i := 0; i < stores.NumField(); i++ {
		field := stores.Type().Field(i)
		require.Equal(t, reflect.Interface, field.Type.Kind(), field.Name)
		require.False(t, field.Type.Implements(reflect.TypeFor[Store]()), "%s exposes the API composite", field.Name)
		require.False(t, stores.Field(i).IsNil(), "SQLite does not supply %s", field.Name)
	}
}

func TestRenderHandlerRequiresExplicitStore(t *testing.T) {
	require.PanicsWithValue(t, "api: RenderHandler requires a render store", func() {
		new(Router).RenderHandler(nil)
	})
}
