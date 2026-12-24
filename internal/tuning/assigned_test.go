package tuning

import (
	"slices"
	"testing"
)

func TestAssigned(t *testing.T) {
	for text, want := range map[string][]string{
		"":                              nil,
		"# shared_buffers = 1GB\n\n \t": nil,
		"shared_buffers = 1GB":          {"shared_buffers"},
		"  Work_Mem 4MB # more\r\nmax_connections=7": {"work_mem", "max_connections"},
		"cron.database_name = 'a'":                   {"cron.database_name"},
		"log_line_prefix = '# work_mem = 1'":         {"log_line_prefix"},
	} {
		got, err := Assigned(text)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: got %v, %v", text, got, err)
		}
	}
	// The other file can have each setting.
	for _, text := range []string{"include 'x'", "INCLUDE_DIR = 'x'", "include_if_exists 'x'", "= 5", "'a' = 5"} {
		if got, err := Assigned("work_mem = 1MB\n" + text); err == nil {
			t.Errorf("%q: got %v, and no error", text, got)
		}
	}
}

func TestAssignedArgs(t *testing.T) {
	got := AssignedArgs([]string{"-c", "work_mem=1MB", "-cshared_buffers=1GB", "--max-connections=5", "-B", "1GB", "-N7", "-S", "64",
		"-p", "5432", "-F", "plain", "-c"})
	want := []string{"work_mem", "shared_buffers", "max-connections", "shared_buffers", "max_connections", "work_mem"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}
