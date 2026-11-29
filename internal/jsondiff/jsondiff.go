// Package jsondiff compares decoded JSON against a reference, for tests that
// pin a shape to recorded real-world output.
package jsondiff

import (
	"fmt"
	"reflect"
)

// Mismatch is one difference; Path locates it ("$.a[].b", array indexes
// collapsed), and for a key present on one side only it names that key.
type Mismatch struct{ Path, Msg string }

// Diff checks key sets both ways and value types recursively, and exact
// values for scalars. got and want come from json.Unmarshal into any.
func Diff(path string, got, want any) []Mismatch {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []Mismatch{{path, fmt.Sprintf("got %T, want object", got)}}
		}
		var out []Mismatch
		for k := range w {
			if _, ok := g[k]; !ok {
				out = append(out, Mismatch{path + "." + k, fmt.Sprintf("missing key %q", k)})
			}
		}
		for k, gv := range g {
			wv, ok := w[k]
			if !ok {
				out = append(out, Mismatch{path + "." + k, fmt.Sprintf("unexpected key %q", k)})
				continue
			}
			out = append(out, Diff(path+"."+k, gv, wv)...)
		}
		return out
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return []Mismatch{{path, fmt.Sprintf("got %v, want array of %d", got, len(w))}}
		}
		var out []Mismatch
		for i := range w {
			out = append(out, Diff(path+"[]", g[i], w[i])...)
		}
		return out
	default:
		if !reflect.DeepEqual(got, want) {
			return []Mismatch{{path, fmt.Sprintf("got %#v, want %#v", got, want)}}
		}
		return nil
	}
}
