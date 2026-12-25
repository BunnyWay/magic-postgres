package backup

import (
	"slices"
	"testing"
)

func TestOthers(t *testing.T) {
	for name, c := range map[string]struct {
		out  Output
		want []string
		ok   bool
	}{
		"empty zone":         {Output{Stdout: []byte(`{}`)}, nil, true},
		"only the own place": {Output{Stdout: []byte(`{".":{"type":"path"},"shop":{"type":"path"}}`)}, nil, true},
		"others": {Output{Stdout: []byte(`{"shop":{"type":"path"},"b_2":{"type":"path"},"a-1":{"type":"path"},"notes":{"type":"file","size":1},
			"a\n[magic] b":{"type":"path"},"key=secret":{"type":"path"}}`)}, []string{"a-1", "b_2"}, true},
		"failed":        {Output{Exit: 49, Stdout: []byte(`{}`)}, nil, false},
		"no answer":     {Output{}, nil, false},
		"wrong answer":  {Output{Stdout: []byte(`{"a":null}`)}, nil, false},
		"not an object": {Output{Stdout: []byte(`null`)}, nil, false},
	} {
		got, err := others(c.out, "shop")
		if (err == nil) != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
