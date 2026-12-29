// Package tuning sets WAL limits for new PostgreSQL databases.
package tuning

import (
	"strconv"
	"strings"
)

const (
	// smallestWAL is the minimum max_wal_size that the image sets.
	smallestWAL = 128 << 20
	// FreshMost is the largest max_wal_size for a new database. On Magic
	// Containers, 256 MB made the slowest updates 2 to 3 times slower. See the
	// README of test/tuning.
	FreshMost = smallestWAL
	// freshShare is the part of the volume for the change files of a new
	// database. The image protects a tenth of the volume or 4 GB, and gives up
	// changes below half of that. A share of 1/32 stays below this half.
	freshShare = 32
)

// Setting is one PostgreSQL option for initdb.
type Setting struct {
	Name  string
	Value int64
	// Bytes tells that Value is a size in bytes.
	Bytes bool
}

// Text writes the value for postgresql.conf.
func (s Setting) Text() string {
	if !s.Bytes || s.Value < 0 {
		return strconv.FormatInt(s.Value, 10)
	}
	for _, unit := range []struct {
		name string
		size int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"kB", 1 << 10}} {
		if s.Value >= unit.size && s.Value%unit.size == 0 {
			return strconv.FormatInt(s.Value/unit.size, 10) + unit.name
		}
	}
	return strconv.FormatInt(s.Value, 10) + "B"
}

// Fresh recommends max_wal_size and min_wal_size for a database that initdb
// makes now. Do not use it for a database that exists, or for a restore: their
// file on the volume has the decision already.
//
// It returns nothing if the size of the volume or of the change files is not
// known, if the volume is too small, or if the administrator set one of the
// two. Then the values of initdb stay.
func Fresh(volume, segment int64, assigned []string) []Setting {
	return fresh(volume, segment, FreshMost, assigned)
}

func fresh(volume, segment, most int64, assigned []string) []Setting {
	high := min(volume/freshShare, most) / smallestWAL * smallestWAL
	low := high / 4
	// Postgres does not start with less than two change files.
	if volume <= 0 || segment <= 0 || high < smallestWAL || low < 2*segment {
		return nil
	}
	for _, name := range assigned {
		switch strings.ReplaceAll(strings.ToLower(name), "-", "_") {
		case "max_wal_size", "min_wal_size":
			return nil
		}
	}
	return []Setting{{"max_wal_size", high, true}, {"min_wal_size", low, true}}
}

// InitArgs writes settings as options for initdb. It puts them into the file on
// the volume, in place of its own values. So each later value of the
// administrator wins, and no line of an existing database changes.
func InitArgs(settings []Setting) (args []string) {
	for _, s := range settings {
		args = append(args, "--set="+s.Name+"="+s.Text())
	}
	return args
}
