package sshmcp

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// ValidateRemotePath defines the slash-only contract shared by SFTP and
// POSIX working_dir. Never reinterpret a literal backslash on a remote host.
func ValidateRemotePath(p string) error {
	if strings.TrimSpace(p) == "" || strings.Contains(p, `\`) || strings.IndexFunc(p, unicode.IsControl) >= 0 ||
		(len(p) >= 2 && p[1] == ':' && (p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z')) {
		return fmt.Errorf("INVALID_REMOTE_PATH: use a non-empty remote path with forward slashes, e.g. /tmp/project or ./project; no Windows drives, backslashes or control characters")
	}
	return nil
}

// SFTP joins clean paths lexically. Do not silently resolve ".." across
// symlinks as that can change the actual destination.
func transferPath(p string) error {
	if err := ValidateRemotePath(p); err != nil {
		return err
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return fmt.Errorf("INVALID_REMOTE_PATH: use a resolved transfer path without '..'")
		}
	}
	return nil
}

func childName(name string) error {
	if err := ValidateRemotePath(name); err != nil {
		return err
	}
	if name == "." || name == ".." || path.Base(name) != name || !filepath.IsLocal(name) {
		return fmt.Errorf("INVALID_REMOTE_PATH: unsafe directory entry %q", name)
	}
	return nil
}

func workingDirectoryCommand(dir string) string {
	return "cd -- '" + strings.ReplaceAll(dir, "'", "'\"'\"'") + "'"
}
