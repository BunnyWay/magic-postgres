package applog

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"strings"
	"testing"
)

// answer is the log with one entry for each text, in a field that no tool knows.
func answer(texts ...string) []byte {
	items := []map[string]any{}
	for _, s := range texts {
		items = append(items, map[string]any{"at": 7, "entry": map[string]any{"lines": []string{"other", s}}})
	}
	out, _ := json.Marshal(map[string]any{"items": items})
	return out
}

func TestCodes(t *testing.T) {
	full := make([]string, Limit)
	for i := range full {
		full[i] = "a customer writes MP201"
	}
	for name, x := range map[string]struct {
		answer []byte
		word   string
		want   map[string]int
	}{
		"one code":          {answer("[magic] INFO MP201: ready", "[magic] INFO MP201: ready", "[magic] INFO MP202: x"), "MP201", map[string]int{"MP201": 2}},
		"two in one entry":  {answer("[magic] INFO MP201: a\n[magic] INFO MP201: b"), "MP201", map[string]int{"MP201": 1}},
		"only the start":    {answer("see [magic] MP201", "MP201: ready", "[magic] INFO MP2011: x"), "MP201", map[string]int{}},
		"refusals":          {answer("[magic] REFUSED MP420: a", "[magic] REFUSED MP304: b", "[magic] ERROR MP305: REFUSED"), AnyRefusal, map[string]int{"MP420": 1, "MP304": 1}},
		"nothing":           {answer(), "MP201", map[string]int{}},
		"full, with a line": {answer(append(full[1:], "[magic] INFO MP201: x")...), "MP201", map[string]int{"MP201": 1}},
		"full":              {answer(full...), "MP201", nil},
		"no list":           {[]byte(`{"data": []}`), "MP201", nil},
		"no JSON":           {[]byte("MP201"), "MP201", nil},
	} {
		if got, err := Codes(x.answer, x.word); (err == nil) != (x.want != nil) || !maps.Equal(got, x.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestApproval(t *testing.T) {
	code := strings.Repeat("A", 26)
	line := "[magic] - The setting is " + ApprovalName + "=app/place/" + code
	for name, x := range map[string]struct {
		answer []byte
		want   string
		err    bool
	}{
		"good":               {answer(line), "app/place/" + code, false},
		"two times":          {answer(line, line+"\n"), "app/place/" + code, false},
		"nothing":            {answer("x"), "", false},
		"lower case":         {answer(strings.ToLower(line)), "", false},
		"longer code":        {answer(line + "B"), "", false},
		"different app":      {answer(strings.Replace(line, "=app/", "=other/", 1)), "", true},
		"different place":    {answer(strings.Replace(line, "/place/", "/other/", 1)), "", true},
		"a second approval":  {answer(line, strings.Replace(line, "AAA", "BBB", 1)), "", true},
		"a good one is last": {answer(strings.Replace(line, "=app/", "=other/", 1), line), "", true},
	} {
		if got, err := Approval(x.answer, "app", "place"); got != x.want || errors.Is(err, ErrOtherApproval) != x.err || !x.err && err != nil {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if _, err := Approval([]byte(`{}`), "app", "place"); err == nil || errors.Is(err, ErrOtherApproval) {
		t.Errorf("no list: %v", err)
	}
}
