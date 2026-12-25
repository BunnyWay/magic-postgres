package restore

import (
	"errors"
	"testing"
	"time"
)

var (
	shop  = Place{Endpoint: "de-s3.storage.bunnycdn.com", Bucket: "zone", Name: "shop"}
	stage = Place{Endpoint: "de-s3.storage.bunnycdn.com", Bucket: "zone", Name: "stage"}
	noon  = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
)

// reasonOf returns the reason of a problem, and "" if there is none.
func reasonOf(err error) Reason {
	var p *Problem
	if errors.As(err, &p) {
		return p.Reason
	}
	return ""
}

func TestPlace(t *testing.T) {
	if got := shop.Receipt(); got != "/magic-postgres/shop/restore.json" {
		t.Errorf("the receipt is at %s", got)
	}
	change := func(do func(*Place)) Place { p := shop; do(&p); return p }
	for name, c := range map[string]struct {
		other Place
		same  bool
		clear bool
	}{
		"same":            {shop, true, true},
		"capital host":    {change(func(p *Place) { p.Endpoint = "DE-s3.storage.bunnycdn.com" }), true, true},
		"standard port":   {change(func(p *Place) { p.Endpoint += ":443" }), true, true},
		"other name":      {stage, false, true},
		"capital name":    {change(func(p *Place) { p.Name = "Shop" }), false, true},
		"other zone":      {change(func(p *Place) { p.Bucket = "zone2" }), false, true},
		"other address":   {change(func(p *Place) { p.Endpoint = "ny-s3.storage.bunnycdn.com" }), false, false},
		"other port":      {change(func(p *Place) { p.Endpoint += ":9000" }), false, false},
		"capital zone":    {change(func(p *Place) { p.Bucket = "Zone" }), false, false},
		"address, bucket": {Place{"ny-s3.storage.bunnycdn.com", "zone2", "shop"}, false, true},
	} {
		if same, clear := shop.same(c.other); same != c.same || clear != c.clear {
			t.Errorf("%s: %v %v", name, same, clear)
		}
	}
	for name, p := range map[string]Place{
		"nothing": {}, "no name": change(func(p *Place) { p.Name = "" }), "path": change(func(p *Place) { p.Name = "../shop" }),
		"slash": change(func(p *Place) { p.Bucket = "a/b" }), "scheme": change(func(p *Place) { p.Endpoint = "https://x" }),
	} {
		if p.check() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestSort(t *testing.T) {
	other := shop
	other.Endpoint = "ny-s3.storage.bunnycdn.com"
	good := &Approval{App: "app-1", Name: "shop", ID: idA}
	for name, c := range map[string]struct {
		in     Request
		kind   Kind
		reason Reason
	}{
		"nothing asked":     {Request{}, Newest, ""},
		"own place":         {Request{Source: &shop}, Newest, ""},
		"moment":            {Request{Target: noon}, Moment, ""},
		"moment, own place": {Request{Source: &shop, Target: noon}, Moment, ""},
		"copy":              {Request{Source: &stage}, Copy, ""},
		"copy of a moment":  {Request{Source: &stage, Target: noon}, Copy, ""},
		"unclear place":     {Request{Source: &other, Target: noon}, "", ReasonRequest},
		"wrong place":       {Request{Source: &Place{}, Target: noon}, "", ReasonRequest},
		"wrong intent":      {Request{Target: noon, Intent: "a\nb"}, "", ReasonRequest},
		"future":            {Request{Target: noon.Add(2 * time.Hour)}, "", ReasonFuture},
		"approved":          {Request{Approval: good}, Recovery, ""},
		"approved, own":     {Request{Source: &shop, Approval: good}, Recovery, ""},
		"approved, moment":  {Request{Target: noon, Approval: good}, Moment, ""},
		"approved, copy":    {Request{Source: &stage, Approval: good}, Copy, ""},
		"approved, wrong":   {Request{Target: noon, Approval: &Approval{}}, "", ReasonApproval},
	} {
		kind, err := c.in.sort(shop, noon.Add(time.Hour))
		if kind != c.kind || reasonOf(err) != c.reason {
			t.Errorf("%s: %q %v", name, kind, err)
		}
	}
}

// TestDigest shows which changes make a new request. A different way to write
// the same request must not run it again.
func TestDigest(t *testing.T) {
	first := Request{Target: noon}.digest(shop)
	address := shop
	address.Endpoint = "ny-s3.storage.bunnycdn.com"
	for name, same := range map[string]string{
		"time zone":      Request{Target: noon.In(time.FixedZone("x", 3600))}.digest(shop),
		"below 1 µs":     Request{Target: noon.Add(300)}.digest(shop),
		"source written": Request{Source: &shop, Target: noon}.digest(shop),
		"other address":  Request{Source: &address, Target: noon}.digest(shop),
		"expected id":    Request{Target: noon, SystemID: 7, Discard: "x"}.digest(shop),
		"approved":       Request{Target: noon, Approval: &Approval{App: "app-1", Name: "shop", ID: idA}}.digest(shop),
	} {
		if same != first {
			t.Errorf("%s: a new request", name)
		}
	}
	for name, other := range map[string]string{
		"moment": Request{Target: noon.Add(time.Microsecond)}.digest(shop),
		"source": Request{Source: &stage, Target: noon}.digest(shop),
		"intent": Request{Target: noon, Intent: "again"}.digest(shop),
		"newest": Request{Source: &stage}.digest(shop),
	} {
		if other == first {
			t.Errorf("%s: the same request", name)
		}
	}
}

// TestProblemHidesCause shows that the text of a tool never goes into a log.
func TestProblemHidesCause(t *testing.T) {
	cause := errors.New("key=secret")
	err := &Problem{Reason: ReasonTool, Detail: "exit 1", Err: cause}
	if got := err.Error(); got != string(ReasonTool)+": exit 1" || !errors.Is(err, cause) {
		t.Errorf("%q", got)
	}
}
