package runtime_test

import (
	"reflect"
	"testing"

	"nekocode/runtime"
)

func TestPublicCapabilitiesAreExplicit(t *testing.T) {
	typ := reflect.TypeFor[runtime.Runtime]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.Anonymous && field.Type.Kind() != reflect.Interface {
			t.Errorf("%s implicitly publishes controller methods", field.Name)
		}
	}
	// Assembly may bind a recording before the controllers are available.
	var rt runtime.Runtime
	rt.BindRecordedSession("session")
	(*runtime.Runtime)(nil).BindRecordedSession("session")
}
