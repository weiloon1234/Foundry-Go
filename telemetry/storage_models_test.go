package telemetry

import (
	"reflect"
	"strings"
	"testing"
)

// The tables of these models are written by hand with orm.DefineGenerated, which looks up
// no method: a Mutate or Access method would silently do nothing.
func TestStorageModelsHaveNoPersistenceMethods(t *testing.T) {
	for _, model := range []reflect.Type{
		reflect.TypeFor[*runRow](), reflect.TypeFor[*flushRow](), reflect.TypeFor[*metricRow](),
		reflect.TypeFor[*issueRow](), reflect.TypeFor[*eventRow](), reflect.TypeFor[*alertRow](),
	} {
		for i := range model.NumMethod() {
			if name := model.Method(i).Name; strings.HasPrefix(name, "Mutate") || strings.HasPrefix(name, "Access") {
				t.Errorf("%s.%s: declare the table with orm.Define", model, name)
			}
		}
	}
}
