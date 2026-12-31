package restore

import (
	"strings"
	"testing"
)

// TestLineage has a database on timeline 3 with files of 1 MB. Timeline 2 began in
// the file 5, and timeline 3 in the file 9.
func TestLineage(t *testing.T) {
	const second, third = "1\t0/500100\tx\n", "1\t0/500100\tx\n\n2\t0/900100\ty\n"
	file := func(timeline uint32, content string) History {
		return History{Name: HistoryName(timeline), Content: []byte(content)}
	}
	extent := func(timeline uint32, first, last uint64, backup LSN) Extent {
		return Extent{segmentAt(timeline, first, 1<<20).String(), segmentAt(timeline, last, 1<<20).String(), backup}
	}
	has := func(l *Lineage, extents ...Extent) {
		l.Extents = map[uint32]Extent{}
		for _, e := range extents {
			s, _ := parseSegment(e.First)
			l.Extents[s.timeline] = e
		}
	}
	for name, c := range map[string]struct {
		change  func(l *Lineage)
		missing string
		fault   Fault
		file    string
	}{
		"complete":               {func(l *Lineage) { l.Stored = l.Volume }, "", NoFault, ""},
		"complete, empty volume": {func(l *Lineage) { l.Stored, l.Volume = l.Volume, nil }, "", NoFault, ""},
		"first timeline": {func(l *Lineage) {
			*l = Lineage{Timeline: 1, SegmentSize: 1 << 20, Newest: segmentAt(1, 3, 1<<20).String()}
		}, "", NoFault, ""},
		"new place":               {func(l *Lineage) {}, "2 3", NoFault, ""},
		"the current timeline":    {func(l *Lineage) { has(l, extent(3, 9, 12, 0x900200)) }, "3", NoFault, ""},
		"no backup yet":           {func(l *Lineage) { has(l, extent(3, 9, 12, 0)) }, "3", NoFault, ""},
		"an earlier timeline too": {func(l *Lineage) { has(l, extent(2, 5, 20, 0)) }, "2 3", NoFault, ""},
		"with all timelines": {func(l *Lineage) {
			l.Stored = l.Volume[:1]
			has(l, extent(1, 2, 6, 0x200028), extent(2, 5, 9, 0x500200), extent(3, 9, 12, 0x900200))
		}, "3", NoFault, ""},
		"new timeline, old place": {func(l *Lineage) { l.Stored = l.Volume[:1] }, "3", NoFault, ""},

		"different":            {func(l *Lineage) { l.Stored = []History{file(3, "1\t0/700100\tx\n")} }, "", FaultConflict, HistoryName(3)},
		"different text":       {func(l *Lineage) { l.Stored = []History{file(3, third+"\n")} }, "", FaultConflict, HistoryName(3)},
		"empty":                {func(l *Lineage) { l.Stored = []History{file(3, "")} }, "", FaultConflict, HistoryName(3)},
		"damaged, not ours":    {func(l *Lineage) { l.Stored = []History{file(4, "x")} }, "", FaultConflict, HistoryName(4)},
		"two that disagree":    {func(l *Lineage) { l.Volume, l.Stored = nil, []History{file(2, "1\t0/400100\tx\n"), file(3, third)} }, "", FaultConflict, ""},
		"disagrees with a new": {func(l *Lineage) { l.Volume, l.Stored = l.Volume[1:], []History{file(2, "1\t0/400100\tx\n")} }, "", FaultConflict, ""},
		"file before begin":    {func(l *Lineage) { has(l, extent(3, 8, 12, 0)) }, "", FaultConflict, HistoryName(3)},
		"backup before begin":  {func(l *Lineage) { has(l, extent(3, 9, 12, 0x9000ff)) }, "", FaultConflict, HistoryName(3)},
		"newer than volume":    {func(l *Lineage) { has(l, extent(3, 9, 13, 0)) }, "", FaultConflict, HistoryName(3)},
		"earlier timeline before its begin": {func(l *Lineage) {
			l.Stored = l.Volume[:1]
			has(l, extent(2, 4, 8, 0), extent(3, 9, 12, 0))
		}, "", FaultConflict, HistoryName(2)},
		"earlier backup before its begin": {func(l *Lineage) {
			l.Stored = l.Volume[:1]
			has(l, extent(1, 2, 6, 0x200028), extent(2, 5, 8, 0x500028), extent(3, 9, 12, 0))
		}, "", FaultConflict, HistoryName(2)},
		"unclear backup":    {func(l *Lineage) { has(l, extent(3, 9, 12, 0)); l.Unclear = true }, "", FaultConflict, ""},
		"unknown file size": {func(l *Lineage) { has(l, extent(3, 9, 12, 0)); l.SegmentSize = 0 }, "", FaultConflict, HistoryName(3)},

		"no file":              {func(l *Lineage) { l.Volume = l.Volume[:1] }, "", FaultNoSource, HistoryName(3)},
		"empty file":           {func(l *Lineage) { l.Volume[1].Content = nil }, "", FaultNoSource, HistoryName(3)},
		"damaged earlier file": {func(l *Lineage) { l.Volume[0].Content = nil; has(l, extent(3, 9, 12, 0)) }, "", FaultNoSource, HistoryName(3)},
		"later timeline": {func(l *Lineage) {
			l.Volume = append(l.Volume, file(4, "1\t0/500100\tx\n"))
			l.Stored = l.Volume[:2]
			has(l, extent(4, 9, 12, 0))
		}, "", FaultNoSource, HistoryName(4)},
		"later timeline, first volume": {func(l *Lineage) {
			*l = Lineage{Timeline: 1, SegmentSize: 1 << 20}
			has(l, extent(2, 5, 6, 0))
		}, "", FaultNoSource, HistoryName(2)},
	} {
		l := Lineage{Timeline: 3, Newest: segmentAt(3, 12, 1<<20).String(), SegmentSize: 1 << 20, Volume: []History{file(2, second), file(3, third)}}
		c.change(&l)
		missing, fault, wrong := l.Missing()
		var got []string
		for _, h := range missing {
			got = append(got, strings.TrimLeft(strings.TrimSuffix(h.Name, ".history"), "0"))
		}
		if strings.Join(got, " ") != c.missing || fault != c.fault || wrong != c.file {
			t.Errorf("%s: missing %v, fault %d, file %q", name, got, fault, wrong)
		}
	}
}

// TestRenewable: a new place helps only if the volume can give it the history.
func TestRenewable(t *testing.T) {
	good, bad := History{Name: HistoryName(2), Content: []byte("1\t0/500100\tx\n")}, History{Name: HistoryName(2)}
	for name, c := range map[string]struct {
		l    Lineage
		want bool
	}{
		"valid file":     {Lineage{Timeline: 2, Volume: []History{good}, Stored: []History{bad}}, true},
		"no file":        {Lineage{Timeline: 2, Stored: []History{bad}}, false},
		"damaged file":   {Lineage{Timeline: 2, Volume: []History{bad}}, false},
		"only in S3":     {Lineage{Timeline: 2, Stored: []History{good}}, false},
		"first timeline": {Lineage{Timeline: 1, Stored: []History{bad}}, true},
	} {
		if got := c.l.Renewable(); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
