package restore

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const (
	idA = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	idB = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
)

func receiptOf(t *testing.T, content []byte) *Receipt {
	t.Helper()
	r, err := parseReceipt(content, shop)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestReceiptLife goes through a request that fails, and then ends well.
func TestReceiptLife(t *testing.T) {
	r := newReceipt(shop)
	digest := Request{Target: noon}.digest(shop)
	r.claim(Attempt{ID: idA, Request: digest, Kind: Moment, Source: shop.String(), At: noon})
	r = receiptOf(t, r.encode())
	if r.Open == nil || r.Open.ID != idA || r.Open.Failed || r.consumed(digest) {
		t.Fatalf("claimed: %+v", r)
	}
	r.Open.Failed = true
	r = receiptOf(t, r.encode())
	r.claim(Attempt{ID: idB, Request: digest, Kind: Moment, Source: shop.String(), At: noon})
	r.complete(Done{ID: r.Open.ID, Request: r.Open.Request, SystemID: 7, Timeline: 2, At: noon})
	r = receiptOf(t, r.encode())
	if r.Open != nil || r.Done.ID != idB || r.Done.Request != digest || !r.consumed(digest) {
		t.Fatalf("done: %+v", r)
	}
	// A later request does not make the first one new again.
	other := Request{Target: noon, Intent: "2"}.digest(shop)
	r.claim(Attempt{ID: idA, Request: other, Kind: Moment, Source: shop.String(), At: noon})
	r.complete(Done{ID: r.Open.ID, Request: r.Open.Request, SystemID: 7, Timeline: 3, At: noon})
	if r = receiptOf(t, r.encode()); !r.consumed(digest) || !r.consumed(other) || r.Done.Timeline != 3 {
		t.Errorf("second: %+v", r)
	}
}

func TestReceiptRefuses(t *testing.T) {
	good := newReceipt(shop)
	good.claim(Attempt{ID: idA, Request: Request{Target: noon}.digest(shop), Kind: Moment, Source: shop.String(), At: noon})
	good.complete(Done{ID: good.Open.ID, Request: good.Open.Request, SystemID: 7, Timeline: 2, At: noon})
	good.claim(Attempt{ID: idB, Request: Request{Source: &stage}.digest(shop), Approval: sum([]byte("a")), Kind: Copy, Source: stage.String(), At: noon})
	good.claim(Attempt{ID: idB, Request: Request{Source: &stage}.digest(shop), Approval: sum([]byte("b")), Kind: Copy, Source: stage.String(), At: noon})
	if !good.givenUp(sum([]byte("a"))) || good.givenUp(sum([]byte("b"))) {
		t.Errorf("given up: %v", good.GivenUp)
	}
	receiptOf(t, good.encode())

	change := func(do func(map[string]any)) string {
		var m map[string]any
		if err := json.Unmarshal(good.encode(), &m); err != nil {
			t.Fatal(err)
		}
		do(m)
		out, _ := json.Marshal(m)
		return string(out)
	}
	in := func(name, field string, value any) string {
		return change(func(m map[string]any) { m[name].(map[string]any)[field] = value })
	}
	for name, content := range map[string]string{
		"empty":               "",
		"null":                "null",
		"text":                "<html>",
		"cut":                 string(good.encode()[:40]),
		"two":                 string(good.encode()) + string(good.encode()),
		"newer version":       change(func(m map[string]any) { m["version"] = 2 }),
		"no version":          change(func(m map[string]any) { delete(m, "version") }),
		"unknown field":       change(func(m map[string]any) { m["more"] = 1 }),
		"other place":         change(func(m map[string]any) { m["place"] = "zone/other" }),
		"done, not used":      change(func(m map[string]any) { m["consumed"] = []string{} }),
		"used two times":      change(func(m map[string]any) { m["consumed"] = append(m["consumed"].([]any), m["consumed"].([]any)...) }),
		"used, not a sum":     change(func(m map[string]any) { m["consumed"] = append(m["consumed"].([]any), "x") }),
		"open and given up":   change(func(m map[string]any) { m["given_up"] = []any{m["open"].(map[string]any)["approval"]} }),
		"given up, not a sum": change(func(m map[string]any) { m["given_up"] = []any{"x"} }),
		"wrong adopted":       change(func(m map[string]any) { m["adopted"] = "x" }),
		"no timeline":         in("done", "timeline", 1),
		"no system":           in("done", "system_id", "0"),
		"no attempt":          in("open", "id", ""),
		"no request":          in("open", "request", ""),
		"newest is no plan":   in("open", "kind", "newest"),
		"no time":             in("open", "at", "0001-01-01T00:00:00Z"),
		"open and used":       change(func(m map[string]any) { m["open"].(map[string]any)["request"] = m["done"].(map[string]any)["request"] }),
		"too large":           strings.Repeat(" ", maxDocument+1) + string(good.encode()),
	} {
		if r, err := parseReceipt([]byte(content), shop); reasonOf(err) != ReasonReceipt {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	if !reflect.DeepEqual(receiptOf(t, good.encode()), good) {
		t.Error("the receipt changes when it is written and read")
	}
}
