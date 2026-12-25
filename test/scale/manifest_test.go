package scale

import (
	"slices"
	"strings"
	"testing"
)

func manifest(chunks int) (Spec, Manifest) {
	s := DefaultSpec()
	s.Size = Layout{Chunks: chunks}.Size()
	m := Manifest{Run: "run", Layout: s.Layout(), Server: Server{SystemID: "1", Timeline: 1}, Data: s.Size}
	for chunk := range chunks {
		for _, t := range tables {
			m.Digests = append(m.Digests, Digest{Chunk: chunk, Table: t.name, Rows: t.rows, Sum: "-12"})
		}
	}
	return s, m
}

// TestManifest shows that a manifest fits only its own run, and that it has
// each chunk of each table exactly once.
func TestManifest(t *testing.T) {
	s, m := manifest(3)
	if err := m.Check("run", s); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Manifest){
		"other run":       func(m *Manifest) { m.Run = "other" },
		"no server":       func(m *Manifest) { m.Server.SystemID = "" },
		"no size":         func(m *Manifest) { m.Data = 0 },
		"other size":      func(m *Manifest) { m.Data = 2 * m.Data },
		"other seed":      func(m *Manifest) { m.Layout.Seed = "other" },
		"other version":   func(m *Manifest) { m.Layout.Version++ },
		"fewer chunks":    func(m *Manifest) { m.Layout.Chunks--; m.Digests = m.Digests[:6] },
		"no digests":      func(m *Manifest) { m.Digests = nil },
		"missing digest":  func(m *Manifest) { m.Digests = m.Digests[:8] },
		"extra digest":    func(m *Manifest) { m.Digests = append(m.Digests, m.Digests[0]) },
		"repeated digest": func(m *Manifest) { m.Digests[1] = m.Digests[0] },
		"unknown table":   func(m *Manifest) { m.Digests[1].Table = "x" },
		"unknown chunk":   func(m *Manifest) { m.Digests[1].Chunk = 3 },
		"wrong rows":      func(m *Manifest) { m.Digests[1].Rows-- },
		"no sum":          func(m *Manifest) { m.Digests[1].Sum = "" },
		"wrong sum":       func(m *Manifest) { m.Digests[1].Sum = "1x" },
	} {
		bad := m
		bad.Digests = slices.Clone(m.Digests)
		change(&bad)
		if err := bad.Check("run", s); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if bad.Sum() == m.Sum() {
			t.Errorf("%s: the same sum", name)
		}
	}
	// The verification refuses before it connects.
	m.Digests = nil
	if _, err := Verify(t.Context(), "postgres://a:b@127.0.0.1:1/c", m, nil, nil); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Errorf("an empty manifest: %v", err)
	}
}
