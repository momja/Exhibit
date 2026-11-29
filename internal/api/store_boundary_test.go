package api

import (
	"reflect"
	"testing"

	"github.com/momja/Exhibit/internal/store"
)

func TestStoreExcludesRenderReader(t *testing.T) {
	if reflect.TypeOf((*Store)(nil)).Elem().Implements(reflect.TypeOf((*store.RenderReader)(nil)).Elem()) {
		t.Fatal("API Store must not expose unscoped render reads")
	}
}
