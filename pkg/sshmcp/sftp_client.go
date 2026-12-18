package sshmcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/cigar/sshmcp/internal/fileio"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

// The SFTP client supports parallel operations. Track activity for idle
// cleanup, but don't hold the session metadata lock across network I/O.
func (s *Session) beginFiles(p string) error {
	if err := ValidateRemotePath(p); err != nil {
		return err
	}
	if err := s.ensureFiles(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.State == SessionStateClosed || s.SFTPClient == nil {
		return fmt.Errorf("SFTP connection is closed")
	}
	s.inFlight++
	s.LastUsedAt = time.Now()
	return nil
}

func (s *Session) endIO() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight--
	s.LastUsedAt = time.Now()
}

func transferResult(op, src string, start time.Time, n int64, err error) (*FileTransferResult, error) {
	elapsed := time.Since(start)
	r := &FileTransferResult{Operation: op, FilePath: src, Duration: elapsed.String(), BytesTransferred: n, FileSize: n, Error: err}
	if err != nil {
		return r, err
	}
	r.Status = "success"
	r.Progress = 100
	if elapsed > 0 {
		r.Speed = formatBytes(float64(n)/elapsed.Seconds()) + "/s"
	}
	return r, nil
}

func (s *Session) UploadFile(local, remote string, createDirs, overwrite bool) (*FileTransferResult, error) {
	return s.UploadChecked(context.Background(), local, remote, createDirs, overwrite, "")
}

func (s *Session) UploadChecked(ctx context.Context, local, remote string, createDirs, overwrite bool, expected string) (*FileTransferResult, error) {
	if expected != "" && ((expected == "missing") == overwrite) {
		return nil, fmt.Errorf("existing revision requires overwrite=true and missing requires overwrite=false")
	}
	if err := transferPath(remote); err != nil {
		return nil, err
	}
	if err := s.beginFiles(remote); err != nil {
		return nil, err
	}
	defer s.endIO()
	start := time.Now()
	info, err := os.Lstat(local)
	if err != nil {
		return nil, err
	}
	var total int64
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("not a regular source file")
		}
		if createDirs {
			if err := s.SFTPClient.MkdirAll(path.Dir(remote)); err != nil {
				return nil, err
			}
		}
		var f *os.File
		f, err = os.Open(local)
		if err == nil {
			defer f.Close()
			total, err = s.uploadOne(ctx, f, remote, overwrite, expected)
		}
	} else {
		if expected != "" {
			return nil, fmt.Errorf("expected_revision requires a single file")
		}
		root, e := os.OpenRoot(local)
		if e != nil {
			return nil, e
		}
		defer root.Close()
		err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
			if e := ctx.Err(); e != nil {
				return e
			}
			if walkErr != nil {
				return walkErr
			}
			if rel != "." {
				if err := childName(entry.Name()); err != nil {
					return err
				}
			}
			// io/fs always supplies slash-separated names, including on Windows.
			dest := path.Join(remote, rel)
			if entry.IsDir() {
				if createDirs {
					return s.SFTPClient.MkdirAll(dest)
				}
				d, err := s.SFTPClient.Stat(dest)
				if err != nil {
					return err
				}
				if !d.IsDir() {
					return fmt.Errorf("%q is not a directory", dest)
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("unsupported source entry %q", rel)
			}
			f, err := root.Open(filepath.FromSlash(rel))
			if err != nil {
				return err
			}
			defer f.Close()
			n, err := s.uploadOne(ctx, f, dest, overwrite, "")
			total += n
			return err
		})
	}
	return transferResult("upload", local, start, total, err)
}

// Only publish closed, complete files. Never emulate no-replace with a
// Stat/Create pair, or emulate POSIX rename by first deleting the target.
func (s *Session) uploadOne(ctx context.Context, src *os.File, dest string, overwrite bool, expected string) (int64, error) {
	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("not a regular source file")
	}
	return s.publish(ctx, src, info.Size(), dest, overwrite, expected)
}

func (s *Session) publish(ctx context.Context, src io.Reader, size int64, dest string, overwrite bool, expected string) (int64, error) {
	c := s.SFTPClient
	ext := "hardlink@openssh.com"
	if overwrite {
		ext = "posix-rename@openssh.com"
	}
	if _, ok := c.HasExtension(ext); !ok {
		return 0, fmt.Errorf("atomic upload requires server extension %s", ext)
	}
	if err := s.checkSize(size); err != nil {
		return 0, err
	}
	mode := os.FileMode(0600)
	if old, err := c.Lstat(dest); err == nil {
		if !overwrite {
			return 0, fmt.Errorf("%s: %w", dest, os.ErrExist)
		}
		if !old.Mode().IsRegular() {
			return 0, fmt.Errorf("not a regular destination: %s", dest)
		}
		mode = old.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	tmp := path.Join(path.Dir(dest), ".sshmcp-"+uuid.NewString()+".tmp")
	dst, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return 0, err
	}
	defer c.Remove(tmp)
	var n int64
	if err = dst.Chmod(0600); err == nil {
		n, err = s.copyFile(ctx, dst, src, size)
	}
	if err == nil && n != size {
		err = fmt.Errorf("source size changed during upload")
	}
	if err == nil && mode != 0600 {
		err = dst.Chmod(mode)
	}
	if _, ok := c.HasExtension("fsync@openssh.com"); ok && err == nil {
		err = dst.Sync()
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return n, err
	}
	unlock, e := s.lockPaths(dest)
	if e != nil {
		return n, e
	}
	defer unlock()
	if err = ctx.Err(); err != nil {
		return n, err
	}
	if expected != "" {
		if e := s.compare(dest, expected); e != nil {
			return n, e
		}
	}
	if overwrite {
		return n, replaceRemote(c, tmp, dest)
	}
	return n, c.Link(tmp, dest)
}

// Windows SFTP servers may report SSH_FX_FAILURE when simultaneous
// replacements contend for a handle. Only retry the final rename after a
// negative acknowledgement and confirmation the staged file still exists.
type remoteRenamer interface {
	PosixRename(string, string) error
	Lstat(string) (os.FileInfo, error)
}

func replaceRemote(c remoteRenamer, tmp, dest string) error {
	for attempt := 0; ; attempt++ {
		err := c.PosixRename(tmp, dest)
		var status *sftp.StatusError
		if attempt >= 5 || !errors.As(err, &status) || status.FxCode() != sftp.ErrSSHFxFailure {
			return err
		}
		info, checkErr := c.Lstat(tmp)
		if checkErr != nil || !info.Mode().IsRegular() {
			return err
		}
		time.Sleep((10 * time.Millisecond) << attempt)
	}
}

func (s *Session) DownloadFile(remote, local string, createDirs, overwrite bool) (*FileTransferResult, error) {
	if err := transferPath(remote); err != nil {
		return nil, err
	}
	if err := s.beginFiles(remote); err != nil {
		return nil, err
	}
	defer s.endIO()
	start := time.Now()
	info, err := s.SFTPClient.Stat(remote)
	if err != nil {
		return nil, err
	}
	dir, name := filepath.Dir(local), filepath.Base(local)
	if info.IsDir() {
		dir, name = local, "."
	}
	if createDirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	n, err := s.downloadEntry(root, name, remote, info, createDirs, overwrite)
	return transferResult("download", remote, start, n, err)
}

// Use a rooted handle so a server-supplied name or local symlink cannot
// redirect a recursive download outside the selected local directory.
func (s *Session) downloadEntry(root *os.Root, local, remote string, info os.FileInfo, createDirs, overwrite bool) (int64, error) {
	if info.IsDir() {
		if createDirs && local != "." {
			if err := root.MkdirAll(local, 0755); err != nil {
				return 0, err
			}
		} else if d, err := root.Stat(local); err != nil {
			return 0, err
		} else if !d.IsDir() {
			return 0, fmt.Errorf("%q is not a directory", local)
		}
		entries, err := s.SFTPClient.ReadDir(remote)
		if err != nil {
			return 0, err
		}
		var total int64
		for _, entry := range entries {
			if err := childName(entry.Name()); err != nil {
				return total, err
			}
			n, err := s.downloadEntry(root, filepath.Join(local, entry.Name()), path.Join(remote, entry.Name()), entry, createDirs, overwrite)
			total += n
			if err != nil {
				return total, err
			}
		}
		return total, nil
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("unsupported remote entry %q", remote)
	}
	mode := os.FileMode(0600)
	if old, err := root.Lstat(local); err == nil {
		if !overwrite {
			return 0, fmt.Errorf("%s: %w", local, os.ErrExist)
		}
		if !old.Mode().IsRegular() {
			return 0, fmt.Errorf("not a regular destination: %s", local)
		}
		mode = old.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	src, err := s.SFTPClient.Open(remote)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	var n int64
	err = fileio.Publish(root, local, mode, overwrite, func(dst *os.File) error {
		var err error
		n, err = s.copyFile(context.Background(), dst, src, info.Size())
		if err == nil && n != info.Size() {
			return fmt.Errorf("remote size changed during download")
		}
		return err
	})
	return n, err
}

// formatBytes converts bytes to human-readable format
func formatBytes(bytes float64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%.1f B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", bytes/float64(div), "KMGTPE"[exp])
}

// ListDirectory lists the contents of a remote directory
func (s *Session) ListDirectory(remotePath string, recursive bool) ([]FileInfo, error) {
	return s.ListPage(remotePath, recursive, 0, 0)
}

func (s *Session) ListPage(remotePath string, recursive bool, skip, limit int) ([]FileInfo, error) {
	if err := s.beginFiles(remotePath); err != nil {
		return nil, err
	}
	defer s.endIO()

	var files []FileInfo

	if recursive {
		// 递归列出
		remotePath = path.Clean(remotePath)
		walker := s.SFTPClient.Walk(remotePath)
		for walker.Step() {
			if err := walker.Err(); err != nil {
				return nil, fmt.Errorf("walk remote directory: %w", err)
			}

			current := walker.Path()
			info := walker.Stat()

			// 跳过根目录
			if current == remotePath {
				continue
			}

			fileInfo := FileInfo{
				Name:     strings.TrimPrefix(current, strings.TrimRight(remotePath, "/")+"/"),
				Type:     getFileType(info),
				Size:     info.Size(),
				Mode:     info.Mode().String(),
				Modified: info.ModTime(),
			}
			if skip > 0 {
				skip--
				continue
			}
			files = append(files, fileInfo)
			if limit > 0 && len(files) >= limit {
				break
			}
		}
	} else {
		// 非递归列出
		entries, err := s.SFTPClient.ReadDir(remotePath)
		if err != nil {
			return nil, fmt.Errorf("read remote directory: %w", err)
		}

		for _, entry := range entries {
			fileInfo := FileInfo{
				Name:     entry.Name(),
				Type:     getFileType(entry),
				Size:     entry.Size(),
				Mode:     entry.Mode().String(),
				Modified: entry.ModTime(),
			}
			if skip > 0 {
				skip--
				continue
			}
			files = append(files, fileInfo)
			if limit > 0 && len(files) >= limit {
				break
			}
		}
	}

	return files, nil
}

// getFileType returns the file type as a string
func getFileType(info os.FileInfo) string {
	if info.IsDir() {
		return "directory"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "symlink"
	}
	return "file"
}

// MakeDirectory creates a remote directory
func (s *Session) MakeDirectory(remotePath string, recursive bool, mode os.FileMode) error {
	if err := s.beginFiles(remotePath); err != nil {
		return err
	}
	defer s.endIO()

	if recursive {
		if info, err := s.SFTPClient.Lstat(remotePath); err == nil {
			if !info.IsDir() {
				return fmt.Errorf("not a directory")
			}
			return nil
		}
		if err := s.SFTPClient.MkdirAll(remotePath); err != nil {
			return err
		}
	} else if err := s.SFTPClient.Mkdir(remotePath); err != nil {
		return err
	}

	return s.SFTPClient.Chmod(remotePath, mode)
}

// RemoveFile removes a remote file or directory
func (s *Session) RemoveFile(remotePath string, recursive bool) error {
	if err := s.beginFiles(remotePath); err != nil {
		return err
	}
	defer s.endIO()

	if err := transferPath(remotePath); err != nil {
		return err
	}
	if path.Clean(remotePath) == "/" || path.Clean(remotePath) == "." || path.Base(remotePath) == "." {
		return fmt.Errorf("refusing to delete root or current directory")
	}
	remotePath = strings.TrimRight(remotePath, "/")
	unlock, err := s.lockPaths(remotePath)
	if err != nil {
		return err
	}
	defer unlock()
	info, err := s.SFTPClient.Lstat(remotePath)
	if err != nil {
		return fmt.Errorf("stat remote path: %w", err)
	}

	if info.IsDir() {
		// 删除目录
		if recursive {
			return s.SFTPClient.RemoveAll(remotePath)
		}
		return s.SFTPClient.RemoveDirectory(remotePath)
	}

	// 删除文件
	return s.SFTPClient.Remove(remotePath)
}

// GetFileInfo gets information about a remote file
func (s *Session) GetFileInfo(remotePath string) (*FileInfo, error) {
	if err := s.beginFiles(remotePath); err != nil {
		return nil, err
	}
	defer s.endIO()

	info, err := s.SFTPClient.Lstat(remotePath)
	if err != nil {
		return nil, fmt.Errorf("stat remote file: %w", err)
	}

	return &FileInfo{
		Name:     path.Base(remotePath),
		Type:     getFileType(info),
		Size:     info.Size(),
		Mode:     info.Mode().String(),
		Modified: info.ModTime(),
	}, nil
}
