package scale

import (
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/writer"
)

// scenario is a run with one order per second. All numbers are seconds.
type scenario struct {
	orders         [][2]int // first and last order of each part
	backup, lost   int      // 0 is "not recorded"
	survive        int      // orders sent until this second survive
	alsoSurvive    []int
	unknown        bool // no order has an answer
	answersExisted bool // orders without an answer exist in the database
}

func (s scenario) loss() Loss {
	zero := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	at := func(second int) time.Time {
		if second == 0 {
			return time.Time{}
		}
		return zero.Add(time.Duration(second) * time.Second)
	}
	j := Journal{Lost: at(s.lost)}
	found := map[int64]bool{}
	for _, part := range s.orders {
		for second := part[0]; second <= part[1]; second++ {
			o := Order{N: int64(second), Sent: at(second), Confirmed: at(second).Add(100 * time.Millisecond)}
			if s.unknown {
				o.Confirmed = time.Time{}
			}
			j.Orders = append(j.Orders, o)
			if second <= s.survive {
				found[o.N] = true
			}
		}
	}
	for _, second := range s.alsoSurvive {
		found[int64(second)] = true
	}
	return j.Compare(found, at(s.backup))
}

// TestGate shows that only a meaningful measurement passes.
func TestGate(t *testing.T) {
	good := scenario{orders: [][2]int{{1, 300}}, backup: 100, lost: 301, survive: 290}
	if got := good.loss().Gate(); len(got) > 0 {
		t.Fatalf("a good run fails: %q", got)
	}
	for name, c := range map[string]struct {
		change func(*scenario)
		want   string
	}{
		"empty":                    {func(s *scenario) { s.orders = nil }, "no confirmed order"},
		"no answers":               {func(s *scenario) { s.unknown = true }, "no confirmed order"},
		"no loss":                  {func(s *scenario) { s.lost = 0; s.survive = 300 }, "no volume loss"},
		"no backup":                {func(s *scenario) { s.backup = 0 }, "no backup"},
		"all lost":                 {func(s *scenario) { s.survive = 0 }, "no confirmed order survived"},
		"all lost in a short time": {func(s *scenario) { s.orders = [][2]int{{270, 300}}; s.survive = 0 }, "no confirmed order survived"},
		"short activity":           {func(s *scenario) { s.orders = [][2]int{{250, 300}} }, "without a pause"},
		"exactly the limit":        {func(s *scenario) { s.orders = [][2]int{{240, 300}} }, "without a pause"},
		"only the backup survived": {func(s *scenario) { s.survive = 100; s.lost = 150; s.orders = [][2]int{{1, 149}} }, "after the backup survived"},
		"short after the backup":   {func(s *scenario) { s.backup = 260 }, "without a pause"},
		"ends before the loss":     {func(s *scenario) { s.lost = 900 }, "without a pause"},
		"ends 6 s before the loss": {func(s *scenario) { s.lost = 307 }, "without a pause"},
		"pause in the last minute": {func(s *scenario) { s.orders = [][2]int{{1, 250}, {257, 300}} }, "without a pause"},
		"loss above the limit":     {func(s *scenario) { s.survive = 230 }, "limit"},
		"hole":                     {func(s *scenario) { s.survive = 250; s.alsoSurvive = []int{280} }, "in the middle"},
	} {
		s := good
		c.change(&s)
		if got := strings.Join(s.loss().Gate(), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	// The shortest activity that passes.
	short := scenario{orders: [][2]int{{103, 164}}, backup: 100, lost: 165, survive: 160}
	if got := short.loss().Gate(); len(got) > 0 {
		t.Errorf("61 seconds after the backup fail: %q", got)
	}
	// The gate reads the numbers, so an empty or changed record does not pass.
	if got := (Loss{}).Gate(); len(got) < 4 {
		t.Errorf("an empty loss gives only %q", got)
	}
	l := good.loss()
	l.Window = writer.MaxLoss + 1
	if len(l.Gate()) != 1 {
		t.Error("the gate ignores the window")
	}
}

// TestUncertain shows that an order without an answer is no proof: not of a
// loss, and not of a survival.
func TestUncertain(t *testing.T) {
	l := scenario{orders: [][2]int{{1, 300}}, backup: 100, lost: 301, survive: 290, unknown: true}.loss()
	if l.Confirmed != 0 || l.Survived != 0 || l.AfterBackup != 0 || l.Missing != 0 || l.Uncertain != 300 {
		t.Errorf("%+v", l)
	}
}
