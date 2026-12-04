// Package atomicfile replaces a file's contents so a reader sees either the old
// bytes or the new ones, never a truncated mix — what a crash or a concurrent
// `aws` command would otherwise leave in ~/.aws.
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Write replaces path with data via a temp file in the same directory and a
// rename. A symlinked path is written through to its target, even one that
// doesn't exist yet, so a config file kept in a dotfiles repo stays a symlink.
// An existing file keeps its permission bits; a new one is created with perm.
// The rename makes a new file, so hard links to the old one, its ACLs and its
// extended attributes don't carry over.
func Write(path string, data []byte, perm fs.FileMode) error {
	target, err := resolve(path)
	if err != nil {
		return err
	}
	if info, err := os.Stat(target); err == nil {
		perm = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op once renamed

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// maxLinks bounds a symlink chain, as the kernel's own resolution does.
const maxLinks = 40

// resolve follows path's symlinks to the file they name, which need not exist.
// filepath.EvalSymlinks can't be used: it fails on a link whose target is
// missing.
func resolve(path string) (string, error) {
	for range maxLinks {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && info.Mode()&fs.ModeSymlink == 0) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		link, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(path), link)
		}
		path = link
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}
