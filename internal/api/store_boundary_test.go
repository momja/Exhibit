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
		ast.Inspect(file, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "NewRouter" {
				return false
			}
			field, ok := n.(*ast.SelectorExpr)
			if !ok || field.Sel.Name != "Store" {
				return true
			}
			switch cfg := ast.Unparen(field.X).(type) {
			case *ast.Ident:
				if cfg.Name != "cfg" {
					return true
				}
			case *ast.SelectorExpr:
				if cfg.Sel.Name != "cfg" {
					return true
				}
			default:
				return true
			}
			t.Errorf("%s: use the relevant subsystem in ro.stores instead of cfg.Store", fset.Position(field.Pos()))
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
