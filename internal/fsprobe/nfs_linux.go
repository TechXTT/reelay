package fsprobe

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func checkNFSMount(root string) error {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	defer f.Close()
	return validateNFSMount(f, root)
}

func validateNFSMount(r io.Reader, root string) error {
	var found bool
	var escapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

	scan := bufio.NewScanner(r)
	for scan.Scan() {
		before, after, ok := strings.Cut(scan.Text(), " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			return fmt.Errorf("invalid /proc/self/mountinfo record")
		}
		mount := escapes.Replace(fields[4])
		if Within(root, mount) {
			return fmt.Errorf("nested mount %s under %s; use one filesystem", mount, root)
		}
		if mount != root {
			continue
		}
		if found || (fs[0] != "nfs" && fs[0] != "nfs4") {
			return fmt.Errorf("%s must be a single NFS mount", root)
		}
		if !slices.Contains(strings.Split(fields[5], ","), "rw") || !slices.Contains(strings.Split(fs[2], ","), "rw") {
			return fmt.Errorf("NFS mount %s is read-only", root)
		}
		if !slices.Contains(strings.Split(fs[2], ","), "hard") {
			return fmt.Errorf("NFS mount %s must use hard mounts", root)
		}
		found = true
	}
	if err := scan.Err(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%s is not mounted as NFS", root)
	}
	return nil
}

// CheckLocalDatabase checks the nearest existing path (including a symlink
// target) against the mount table before SQLite can create any files.
func CheckLocalDatabase(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			path = resolved
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(path) == path {
			return err
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return fmt.Errorf("cannot resolve database path %s", path)
		}
		path = filepath.Dir(path)
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	var matched, kind string

	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		before, after, _ := strings.Cut(line, " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if len(fields) < 6 || len(fs) < 3 {
			return fmt.Errorf("invalid /proc/self/mountinfo record")
		}
		mount := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(fields[4])
		if len(mount) >= len(matched) && (path == mount || Within(mount, path)) {
			matched, kind = mount, fs[0]
		}
	}
	switch kind {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "bcachefs", "overlay":
		return nil
	default:
		return fmt.Errorf("database path %s must use local SSD storage (filesystem %q)", path, kind)
	}
}
