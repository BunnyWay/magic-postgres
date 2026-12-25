package tuning

import (
	"errors"
	"io/fs"
	"testing"
)

const (
	v2Mount = "30 29 0:29 / /sys/fs/cgroup ro,nosuid - cgroup2 cgroup rw,nsdelegate\n"
	v1Mount = "31 29 0:30 /docker/abc /sys/fs/cgroup/memory ro shared:9 - cgroup cgroup rw,memory\n" +
		"32 29 0:31 /docker/abc /sys/fs/cgroup/cpu,cpuacct ro shared:10 - cgroup cgroup rw,cpu,cpuacct\n"
	v1Groups = "5:cpu,cpuacct:/docker/abc\n4:memory:/docker/abc\n"
)

// files is a computer that has only these files.
func files(content map[string]string) Read {
	return func(path string) ([]byte, error) {
		text, ok := content[path]
		if !ok {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return []byte(text), nil
	}
}

func TestDetect(t *testing.T) {
	v2 := func(memory, cpu string) map[string]string {
		return map[string]string{
			"/proc/self/mountinfo": v2Mount, "/proc/self/cgroup": "0::/\n",
			"/sys/fs/cgroup/memory.max": memory, "/sys/fs/cgroup/cpu.max": cpu,
		}
	}
	v1 := func(memory, quota, period string) map[string]string {
		return map[string]string{
			"/proc/self/mountinfo": v1Mount, "/proc/self/cgroup": v1Groups,
			"/sys/fs/cgroup/memory/memory.limit_in_bytes":  memory,
			"/sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us":  quota,
			"/sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us": period,
		}
	}
	nested := map[string]string{
		"/proc/self/mountinfo": v2Mount, "/proc/self/cgroup": "0::/pod/db\n",
		"/sys/fs/cgroup/pod/memory.max": "1073741824\n", "/sys/fs/cgroup/pod/cpu.max": "50000 100000\n",
		"/sys/fs/cgroup/pod/db/memory.max": "2147483648\n", "/sys/fs/cgroup/pod/db/cpu.max": "max 100000\n",
	}
	moved := v2("1073741824", "max 100000")
	moved["/proc/self/cgroup"] = "0::/../other\n"
	noMount := v2("1073741824", "100000 100000")
	noMount["/proc/self/mountinfo"] = "1 0 0:1 / / rw - overlay overlay rw\n"

	for name, c := range map[string]struct {
		files map[string]string
		want  Limits
		fails bool
	}{
		"v2":                      {v2("1073741824\n", "150000 100000\n"), Limits{1 << 30, 1500}, false},
		"v2 without limits":       {v2("max\n", "max 100000\n"), Limits{}, false},
		"v2 only memory":          {v2("536870912\n", "max 100000\n"), Limits{Memory: 512 << 20}, false},
		"v2 smallest of the tree": {nested, Limits{1 << 30, 500}, false},
		"v2 less than 1/1000 CPU": {v2("max", "1 1000000"), Limits{CPU: 1}, false},
		"v1":                      {v1("2147483648\n", "200000\n", "100000\n"), Limits{2 << 30, 2000}, false},
		"v1 without limits":       {v1("9223372036854771712\n", "-1\n", "100000\n"), Limits{}, false},
		"no cgroup":               {noMount, Limits{}, false},
		"no files":                {nil, Limits{}, false},
		// A wrong value makes only its own resource unknown.
		"memory is no number": {v2("lots", "100000 100000"), Limits{CPU: 1000}, true},
		"memory is zero":      {v2("0", "100000 100000"), Limits{CPU: 1000}, true},
		"memory is empty":     {v2("", "100000 100000"), Limits{CPU: 1000}, true},
		"memory is too large": {v2("99999999999999999999999", "100000 100000"), Limits{CPU: 1000}, true},
		"memory is negative":  {v2("-1", "100000 100000"), Limits{CPU: 1000}, true},
		"CPU has no period":   {v2("1073741824", "100000"), Limits{Memory: 1 << 30}, true},
		"CPU period is zero":  {v2("1073741824", "100000 0"), Limits{Memory: 1 << 30}, true},
		"v1 without a period": {v1("1073741824", "100000", ""), Limits{Memory: 1 << 30}, true},
		"outside the mount":   {moved, Limits{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Detect(files(c.files))
			if got != c.want || (err != nil) != c.fails {
				t.Errorf("got %+v, %v; want %+v, error %t", got, err, c.want, c.fails)
			}
		})
	}
}

// A wrong value high in the tree can hide a smaller limit.
func TestDetectDoubtAboveWins(t *testing.T) {
	got, err := Detect(files(map[string]string{
		"/proc/self/mountinfo": v2Mount, "/proc/self/cgroup": "0::/pod\n",
		"/sys/fs/cgroup/memory.max": "?", "/sys/fs/cgroup/pod/memory.max": "4294967296",
	}))
	if got.Memory != 0 || err == nil {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestDetectReportsReadErrors(t *testing.T) {
	broken := errors.New("broken")
	got, err := Detect(func(string) ([]byte, error) { return nil, broken })
	if got != (Limits{}) || !errors.Is(err, broken) {
		t.Errorf("got %+v, %v", got, err)
	}
}

// The start of a database must never wait here, also with nonsense in the
// files. The timeout of the test finds an endless walk.
func FuzzDetect(f *testing.F) {
	f.Add("/", "/sys/fs/cgroup", "/pod")
	f.Add("/a/..", "/sys/../fs", "/../x")
	f.Add("", ".", "//")
	f.Add("/../..", "../x", "/../../y")
	f.Fuzz(func(t *testing.T, root, mount, own string) {
		reads := 0
		Detect(func(path string) ([]byte, error) {
			if reads++; reads > 10_000 {
				t.Fatal("the walk does not end")
			}
			switch path {
			case "/proc/self/mountinfo":
				return []byte("1 1 0:1 " + root + " " + mount + " ro - cgroup2 cgroup rw\n"), nil
			case "/proc/self/cgroup":
				return []byte("0::" + own + "\n"), nil
			}
			return nil, fs.ErrNotExist
		})
	})
}
