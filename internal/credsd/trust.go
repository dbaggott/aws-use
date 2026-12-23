package credsd

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkSocket fails unless only the user or root can have put the socket
// there, as the AWS CLI requires: whoever serves it says which page the user
// signs in on. It returns the path to dial, with links resolved.
func checkSocket(path string) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return "", fmt.Errorf("%s is not a socket", path)
	}
	// systemd gives the Linux system socket, and its folder, to the daemon's
	// own user; only root can have put it in /run.
	system := path == "/run/credsd/credsd.sock"
	if !system && !ownedByUserOrRoot(info) {
		return "", fmt.Errorf("%s belongs to another user", path)
	}
	dir := filepath.Dir(path)
	if system {
		dir = filepath.Dir(dir)
	}
	for ; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !ownedByUserOrRoot(info) {
			return "", fmt.Errorf("%s belongs to another user", dir)
		}
		// macOS lets a system group write to /var/run, where root's socket is.
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0 && dir != "/private/var/run" {
			return "", fmt.Errorf("other users can write to %s", dir)
		}
		if dir == filepath.Dir(dir) {
			return path, nil
		}
	}
}

func ownedByUserOrRoot(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (st.Uid == 0 || int(st.Uid) == os.Geteuid())
}
