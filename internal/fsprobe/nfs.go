package fsprobe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// NFSProbe checks the shared filesystem under the same identity as Reelay.
// Hard NFS mounts can block in the kernel during an outage. Share one in-flight
// probe across callers, with no cached success and no pileup of blocked I/O.
type NFSProbe struct {
	mu      sync.Mutex
	active  *nfsResult
	measure func() (uint64, error)
}

type nfsResult struct {
	done chan struct{}
	free uint64
	err  error
}

func NewNFSProbe(root, tvDownload, tvLibrary, movieDownload, movieLibrary string) *NFSProbe {
	return &NFSProbe{measure: func() (uint64, error) {
		if err := checkNFSMount(root); err != nil {
			return 0, err
		}
		free := ^uint64(0)
		for _, pair := range [][2]string{{tvDownload, tvLibrary}, {movieDownload, movieLibrary}} {
			for _, dir := range pair {
				if err := NoSymlinks(root, dir); err != nil {
					return 0, err
				}
			}
			if result := Hardlink(pair[0], pair[1]); result.Support != Supported {
				return 0, fmt.Errorf("hardlink %s to %s: %s", result.From, result.To, result.Detail)
			}
			for _, dir := range pair {
				available, err := FreeSpace(dir)
				if err != nil {
					return 0, fmt.Errorf("free space on %s: %w", dir, err)
				}
				free = min(free, available)
			}
		}
		return free, nil
	}}
}

func (p *NFSProbe) Check(ctx context.Context) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	p.mu.Lock()
	result := p.active
	if result == nil {
		result = &nfsResult{done: make(chan struct{})}
		p.active = result
		go func() {
			result.free, result.err = p.measure()
			p.mu.Lock()
			p.active = nil
			close(result.done)
			p.mu.Unlock()
		}()
	}
	p.mu.Unlock()
	select {
	case <-ctx.Done():
		return 0, fmt.Errorf("NFS storage check did not finish: %w", ctx.Err())
	case <-result.done:
		return result.free, result.err
	}
}

// Within reports lexical containment for clean absolute paths. Equality is
// excluded so callers cannot accidentally scan or import a whole save root.
func Within(root, path string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// NoSymlinks rejects symlinks below a verified mount or library root. A
// missing suffix is allowed so a caller can check a new destination.
func NoSymlinks(root, path string) error {
	if !Within(root, path) {
		return fmt.Errorf("%s is outside %s", path, root)
	}
	rel, _ := filepath.Rel(root, path)
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink is not allowed in a managed media path: %s", current)
		}
	}
	return nil
}
