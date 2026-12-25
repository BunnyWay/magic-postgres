package scale

import "math"

// LayoutVersion changes when the same seed gives different data.
const LayoutVersion = 1

const (
	// chunkSize is the physical size of one chunk, with its indexes. A test
	// compares it with a real database.
	chunkSize = 33_500_000
	// baseSize is the size of an empty database.
	baseSize = 8_000_000
)

// Layout describes all data. Each chunk is one transaction, and depends only on
// the seed and its number. So a load can stop and continue at each chunk.
type Layout struct {
	Version int    `json:"version"`
	Seed    string `json:"seed"`
	Chunks  int    `json:"chunks"`
}

// Layout returns the data that gives the size.
func (s Spec) Layout() Layout {
	chunks := math.Round(float64(s.Size-baseSize) / chunkSize)
	return Layout{Version: LayoutVersion, Seed: s.Seed, Chunks: max(1, int(chunks))}
}

// Size returns the expected physical size of the database.
func (l Layout) Size() Bytes { return Bytes(baseSize + l.Chunks*chunkSize) }
