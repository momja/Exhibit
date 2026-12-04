package api

import (
	"reflect"
	"strings"
	"testing"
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
	config := reflect.TypeOf(Config{})
	for i := 0; i < config.NumField(); i++ {
		field := config.Field(i)
		check("Config."+field.Name, field.Type)
	}
}
