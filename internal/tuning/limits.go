package tuning

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Limits are limits of the cgroup. Zero means that no limit is known.
type Limits struct {
	Memory int64 // bytes
	CPU    int64 // 1/1000 of a CPU
}

// Read reads one file, for example os.ReadFile. If the file does not exist, the
// error is fs.ErrNotExist.
type Read func(path string) ([]byte, error)

// unlimited is the start of the numbers that mean "no limit" in cgroup v1.
const unlimited = 1 << 60

// Detect reads the smallest limits of this process and of the groups around
// it. It knows cgroup v1 and v2, and never uses the CPUs of the host.
//
// A value that it does not understand makes its resource unknown. The error
// tells why, and the other resource stays valid.
func Detect(read Read) (Limits, error) {
	mounts, err := read("/proc/self/mountinfo")
	if err != nil {
		return Limits{}, missing(err)
	}
	groups, err := read("/proc/self/cgroup")
	if err != nil {
		return Limits{}, missing(err)
	}
	memory, memoryErr := smallest(read, string(mounts), string(groups), "memory", memoryLimit)
	cpu, cpuErr := smallest(read, string(mounts), string(groups), "cpu", cpuLimit)
	return Limits{Memory: memory, CPU: cpu}, errors.Join(memoryErr, cpuErr)
}

func missing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// smallest reads one limit in each folder, from the own group up to the mount.
func smallest(read Read, mounts, groups, controller string, limit func(Read, string, bool) (int64, error)) (least int64, err error) {
	top, folder, v2, err := locate(mounts, groups, controller)
	if err != nil || top == "" {
		return 0, err
	}
	for ; ; folder = path.Dir(folder) {
		n, err := limit(read, folder, v2)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("the %s limit in %s: %w", controller, folder, err)
		}
		if n > 0 && (least == 0 || n < least) {
			least = n
		}
		if folder == top {
			return least, nil
		}
		// locate prevents this. Without it, the walk would never end.
		if folder == path.Dir(folder) {
			return 0, fmt.Errorf("the %s group is not below its mount", controller)
		}
	}
}

// locate finds the mount of a controller, and the folder of this process in
// it. An empty mount means that there is none.
func locate(mounts, groups, controller string) (top, folder string, v2 bool, err error) {
	// The own group has one line for each hierarchy: "4:memory:/path". The line
	// of cgroup v2 has no controllers: "0::/path".
	var own1, own2 string
	for line := range strings.Lines(groups) {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[1] == "" {
			own2 = parts[2]
		} else if slices.Contains(strings.Split(parts[1], ","), controller) {
			own1 = parts[2]
		}
	}
	own, root := "", ""
	for line := range strings.Lines(mounts) {
		// "ID parent device ROOT MOUNT options [fields] - TYPE source OPTIONS"
		before, after, _ := strings.Cut(strings.TrimSpace(line), " - ")
		left, right := strings.Fields(before), strings.Fields(after)
		if len(left) < 5 || len(right) < 3 {
			continue
		}
		if right[0] == "cgroup" && own1 != "" && slices.Contains(strings.Split(right[2], ","), controller) {
			own, root, top, v2 = own1, left[3], left[4], false
			break
		}
		if right[0] == "cgroup2" && own2 != "" && top == "" {
			own, root, top, v2 = own2, left[3], left[4], true
		}
	}
	if top == "" {
		return "", "", false, nil
	}
	inside, ok := strings.CutPrefix(own+"/", strings.TrimSuffix(root, "/")+"/")
	if !ok || slices.Contains(strings.Split(own+root, "/"), "..") {
		return "", "", false, fmt.Errorf("the %s group of this process is outside of the mount", controller)
	}
	top = path.Clean(top)
	return top, path.Join(top, inside), v2, nil
}

func memoryLimit(read Read, folder string, v2 bool) (int64, error) {
	name := "memory.limit_in_bytes"
	if v2 {
		name = "memory.max"
	}
	text, err := read(path.Join(folder, name))
	if err != nil {
		return 0, err
	}
	value := strings.TrimSpace(string(text))
	if v2 && value == "max" {
		return 0, nil
	}
	n, err := positive(value)
	if err != nil || n >= unlimited {
		return 0, err
	}
	return n, nil
}

func cpuLimit(read Read, folder string, v2 bool) (int64, error) {
	var quota, period string
	if v2 {
		text, err := read(path.Join(folder, "cpu.max"))
		if err != nil {
			return 0, err
		}
		fields := strings.Fields(string(text))
		if len(fields) != 2 {
			return 0, errors.New("the file does not have two values")
		}
		quota, period = fields[0], fields[1]
	} else {
		first, err := read(path.Join(folder, "cpu.cfs_quota_us"))
		if err != nil {
			return 0, err
		}
		second, err := read(path.Join(folder, "cpu.cfs_period_us"))
		if errors.Is(err, fs.ErrNotExist) {
			return 0, errors.New("the quota has no period")
		} else if err != nil {
			return 0, err
		}
		quota, period = strings.TrimSpace(string(first)), strings.TrimSpace(string(second))
	}
	if v2 && quota == "max" || !v2 && quota == "-1" {
		return 0, nil
	}
	q, err := positive(quota)
	if err != nil {
		return 0, err
	}
	p, err := positive(period)
	if err != nil {
		return 0, err
	}
	if q >= unlimited/1000 {
		return 0, errors.New("the quota is too large")
	}
	return max(q*1000/p, 1), nil
}

func positive(text string) (int64, error) {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n <= 0 {
		return 0, errors.New("the value is not a positive number")
	}
	return n, nil
}
