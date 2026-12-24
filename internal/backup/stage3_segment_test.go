package backup

import "testing"

const mb = int64(1) << 20

func segment(t *testing.T, name string) Segment {
	t.Helper()
	s, err := ParseSegment(name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSegmentNames(t *testing.T) {
	const name = "0000000A0000000100000FFF"
	if s := segment(t, name); s.String() != name || s.Timeline != 10 {
		t.Errorf("%v", s)
	}
	for _, wrong := range []string{
		"", "00000002.history", name[1:], name + "0", "0000000a0000000100000fff", "+000000A0000000100000FFF",
		"000000000000000100000001", name + ".partial", name + ".00000028.backup",
	} {
		if _, err := ParseSegment(wrong); err == nil {
			t.Errorf("%q: accepted", wrong)
		}
	}
}

func TestSegmentOrder(t *testing.T) {
	for _, c := range []struct {
		size       int64
		name, next string
	}{
		{mb, "000000010000000000000001", "000000010000000000000002"},
		{mb, "0000000100000000000000FF", "000000010000000000000100"},
		{mb, "000000010000000000000FFF", "000000010000000100000000"},
		{16 * mb, "0000000100000000000000FF", "000000010000000100000000"},
		{1024 * mb, "000000010000000000000003", "000000010000000100000000"},
	} {
		n, ok := segment(t, c.name).number(c.size)
		if got := segmentAt(1, n+1, c.size).String(); !ok || got != c.next {
			t.Errorf("%d %s: %s, want %s", c.size, c.name, got, c.next)
		}
	}
	// The name does not exist with this file size.
	if _, ok := segment(t, "000000010000000000000100").number(16 * mb); ok {
		t.Error("a name of a different file size is accepted")
	}
	for _, size := range []int64{0, -1, mb / 2, 3 * mb, 2048 * mb} {
		if _, ok := segment(t, "000000010000000000000001").number(size); ok {
			t.Errorf("file size %d is accepted", size)
		}
	}
}
