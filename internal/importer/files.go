package importer

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/TechXTT/reelay/internal/config"
	"github.com/TechXTT/reelay/internal/fsprobe"
)

func collectVideos(contentPath string, cfg config.Library) ([]string, error) {
	if strings.TrimSpace(contentPath) == "" {
		return nil, errors.New("download client returned an empty content path")
	}
	info, err := os.Stat(contentPath)
	if err != nil {
		return nil, fmt.Errorf("inspect content path %s: %w", contentPath, err)
	}
	allowed := stringSet(cfg.VideoExtensions)
	minSize := int64(cfg.MinVideoSizeMB) * 1024 * 1024
	var out []string
	consider := func(path string, info os.FileInfo) {
		if info.Mode().IsRegular() && info.Size() >= minSize &&
			allowed[strings.ToLower(filepath.Ext(path))] && !ignoredPath(path, cfg.IgnorePatterns) {
			out = append(out, path)
		}
	}
	if !info.IsDir() {
		consider(contentPath, info)
		return out, nil
	}
	err = filepath.Walk(contentPath, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		consider(path, info)
		return nil
	})
	return out, err
}

func (s *Service) land(source, dest, root string) (method, replaced string, skipped bool, err error) {
	if err = ensureInside(root, dest); err != nil {
		return "", "", false, err
	}
	if s.cfg.Library.NFSRoot != "" {
		return s.landNFS(source, dest, root)
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return "", "", false, fmt.Errorf("create destination folder: %w", err)
	}
	if current, statErr := os.Stat(dest); statErr == nil {
		sourceInfo, sourceErr := os.Stat(source)
		if sourceErr != nil {
			return "", "", false, sourceErr
		}
		if current.Size() == sourceInfo.Size() {
			return "copy", "", true, nil
		}
		replaced, err = s.recycle(dest, root)
		if err != nil {
			return "", "", false, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", false, statErr
	}

	method, err = s.place(source, dest)
	return method, replaced, false, err
}

// landNFS publishes new files with an exclusive hardlink. For upgrades it
// stages the replacement and keeps the previous inode at its published path
// until the final rename. The old torrent can continue seeding either inode.
func (s *Service) landNFS(source, dest, root string) (string, string, bool, error) {
	if err := fsprobe.NoSymlinks(s.cfg.Library.NFSRoot, dest); err != nil {
		return "", "", false, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return "", "", false, err
	}
	current, err := os.Lstat(dest)
	if errors.Is(err, os.ErrNotExist) {
		return "hardlink", "", false, s.link(source, dest)
	}
	if err != nil {
		return "", "", false, err
	}
	if !current.Mode().IsRegular() {
		return "", "", false, fmt.Errorf("destination is not a regular file: %s", dest)
	}
	input, err := os.Lstat(source)
	if err != nil {
		return "", "", false, err
	}
	if os.SameFile(current, input) {
		return "hardlink", "", true, nil
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".reelay-import-")
	if err != nil {
		return "", "", false, err
	}
	defer os.Remove(stage)
	replacement := filepath.Join(stage, "replacement")
	if err := s.link(source, replacement); err != nil {
		return "", "", false, err
	}
	defer os.Remove(replacement)

	var recycled string
	if s.cfg.Library.RecycleDir != "" {
		dir := filepath.Join(root, s.cfg.Library.RecycleDir)
		if err := fsprobe.NoSymlinks(root, dir); err != nil {
			return "", "", false, err
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", "", false, err
		}
		slot, err := os.MkdirTemp(dir, "upgrade-")
		if err != nil {
			return "", "", false, err
		}
		recycled = filepath.Join(slot, filepath.Base(dest))
		if err := s.link(dest, recycled); err != nil {
			_ = os.Remove(slot)
			return "", "", false, err
		}
	}
	if err := os.Rename(replacement, dest); err != nil {
		if recycled != "" {
			_ = os.Remove(recycled)
			_ = os.Remove(filepath.Dir(recycled))
		}
		return "", "", false, err
	}
	return "hardlink", recycled, false, nil
}

// place lands source at dest using the first enabled strategy that works:
// hardlink, move, then a verified copy. Only hardlink failures other than
// cross-device or unsupported filesystems are fatal; move errors fall through.
func (s *Service) place(source, dest string) (string, error) {
	if s.cfg.Library.Hardlink {
		err := s.link(source, dest)
		if err == nil {
			return "hardlink", nil
		}
		if !errors.Is(err, syscall.EXDEV) && !isUnsupportedLink(err) {
			return "", fmt.Errorf("hardlink %s: %w", dest, err)
		}
	}
	if s.cfg.Library.AllowMove && os.Rename(source, dest) == nil {
		return "move", nil
	}
	if err := copyVerified(source, dest); err != nil {
		return "", err
	}
	return "copy", nil
}

func (s *Service) recycle(dest, root string) (string, error) {
	if s.cfg.Library.RecycleDir == "" {
		if err := os.Remove(dest); err != nil {
			return "", fmt.Errorf("remove replaced file: %w", err)
		}
		return dest, nil
	}
	dir := filepath.Join(root, s.cfg.Library.RecycleDir)
	if err := ensureInside(root, dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	target := filepath.Join(dir, filepath.Base(dest))
	for i := 1; ; i++ {
		if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
			break
		}
		ext := filepath.Ext(dest)
		target = filepath.Join(dir, fmt.Sprintf("%s.%d%s",
			strings.TrimSuffix(filepath.Base(dest), ext), i, ext))
	}
	if err := os.Rename(dest, target); err != nil {
		return "", fmt.Errorf("recycle replaced file: %w", err)
	}
	return target, nil
}

func copyVerified(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dest), ".reelay-part-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	if err := out.Chmod(0o640); err != nil {
		_ = out.Close()
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		return errors.Join(copyErr, closeErr)
	}
	want := h.Sum(nil)
	got, err := fileHash(tmp)
	if err != nil {
		return fmt.Errorf("verify copied file %s: %w", dest, err)
	}
	if !bytes.Equal(want, got) {
		return fmt.Errorf("verify copied file %s: checksum mismatch", dest)
	}
	return os.Rename(tmp, dest)
}

func fileHash(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return h.Sum(nil), err
}

func isUnsupportedLink(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not supported") || strings.Contains(text, "invalid function")
}

func ensureInside(root, path string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to write outside library root %s: %s", root, path)
	}
	return nil
}

func stringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[strings.ToLower(value)] = true
	}
	return out
}

func ignoredPath(path string, patterns []string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	for _, pattern := range patterns {
		if strings.Contains(lower, strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}
