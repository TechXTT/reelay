package fsprobe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNFSMountValidation(t *testing.T) {
	const root = "21 20 0:42 / /media rw - nfs4 nas:/tank/media rw,hard\n"
	for _, tt := range []struct{ name, mounts, detail string }{
		{"NFS bind", root, ""},
		{"missing mount", "20 19 8:1 / / rw - ext4 /dev/sda rw\n", "not mounted"},
		{"local bind", "21 20 8:1 /srv/media /media rw - ext4 /dev/sda rw\n", "single NFS"},
		{"read-only bind", strings.Replace(root, "/media rw", "/media ro", 1), "read-only"},
		{"read-only export", strings.Replace(root, "rw,hard", "ro,hard", 1), "read-only"},
		{"soft mount", strings.Replace(root, "rw,hard", "rw,soft", 1), "hard mounts"},
		{"separate dataset", root + "22 21 0:43 / /media/downloads rw - nfs4 nas:/downloads rw,hard\n", "nested mount"},
		{"sibling mount", root + "22 20 0:43 / /media-local rw - tmpfs tmpfs rw\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNFSMount(strings.NewReader(tt.mounts), "/media")
			if (tt.detail == "" && err != nil) || (tt.detail != "" && (err == nil || !strings.Contains(err.Error(), tt.detail))) {
				t.Fatalf("check returned %v, want %q", err, tt.detail)
			}
		})
	}
}

func TestNFSProbeRejectsLocalDirectoryWithoutWriting(t *testing.T) {
	root := t.TempDir()
	probe := NewNFSProbe(root, root+"/downloads/tv", root+"/library/tv", root+"/downloads/movies", root+"/library/movies")
	if _, err := probe.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "not mounted as NFS") {
		t.Fatalf("local directory probe: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("local media directory changed: %v, %v", entries, err)
	}
}

func TestNFSProbeSharesBlockedCheckAndRetriesAfterRecovery(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32

	probe := &NFSProbe{measure: func() (uint64, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return 0, os.ErrPermission
		}
		return 4096, nil
	}}
	first := make(chan error, 1)
	go func() {
		_, err := probe.Check(context.Background())
		first <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := probe.Check(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller returned %v", err)
	}
	close(release)
	if err := <-first; !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission failure was lost: %v", err)
	}
	if free, err := probe.Check(context.Background()); err != nil || free != 4096 || calls.Load() != 2 {
		t.Fatalf("recovery check: %d bytes, %v, %d calls", free, err, calls.Load())
	}
}

func TestManagedNFSPathsRejectEscapeAndSymlinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "movies")
	if err := os.Symlink(t.TempDir(), target); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, root + "-local/file", root + "/downloads/../file", target + "/file"} {
		if err := NoSymlinks(root, path); err == nil {
			t.Errorf("accepted unsafe path %s", path)
		}
	}
	if err := NoSymlinks(root, root+"/library/new/movie.mkv"); err != nil {
		t.Fatal(err)
	}
}
