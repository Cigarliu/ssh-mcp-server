package sshmcp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/cigar/sshmcp/internal/fileio"
)

func (s *Session) checkSize(n int64) error {
	if max := s.policy.MaxFileSize; max > 0 && n > max {
		return fmt.Errorf("FILE_TOO_LARGE: limit %d bytes", max)
	}
	return nil
}

func (s *Session) copyFile(ctx context.Context, dst io.Writer, src io.Reader, size int64) (int64, error) {
	if err := s.checkSize(size); err != nil {
		return 0, err
	}
	if d := s.policy.TransferTimeout; d > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	chunk := s.policy.ChunkSize
	if chunk <= 0 {
		chunk = 128 << 10
	}
	buf := make([]byte, max(1, min(chunk, 1<<20, size+1)))
	var n int64
	for n < size {
		if e := ctx.Err(); e != nil {
			return n, e
		}
		k, e := io.ReadFull(src, buf[:min(int64(len(buf)), size-n)])
		if e != nil {
			return n, e
		}
		count, e := dst.Write(buf[:k])
		n += int64(count)
		if e != nil {
			return n, e
		}
		if count != k {
			return n, io.ErrShortWrite
		}
	}
	if k, e := src.Read(buf[:1]); k != 0 || e != io.EOF {
		return n, fmt.Errorf("file changed during transfer")
	}
	return n, ctx.Err()
}

// Fixed lock stripes bound local metadata. Canonical parent names unify
// relative and absolute spellings across cooperating clients on this host.
func (s *Session) lockPaths(names ...string) (func(), error) {
	var locks []io.Closer
	release := func() {
		for _, l := range locks {
			l.Close()
		}
	}
	if s.policy.LockBase == "" {
		return release, nil
	}
	stripes := map[int]bool{}
	var order []int
	for _, name := range names {
		parent, e := s.SFTPClient.RealPath(path.Dir(name))
		if e != nil {
			return nil, e
		}
		key := sha256.Sum256([]byte(path.Join(parent, path.Base(name))))
		i := int(key[0])
		if !stripes[i] {
			stripes[i] = true
			order = append(order, i)
		}
	}
	sort.Ints(order)
	for _, i := range order {
		l, e := fileio.Lock(fmt.Sprintf("%s.write-%02x.lock", s.policy.LockBase, i), 15*time.Second)
		if e != nil {
			release()
			return nil, e
		}
		locks = append(locks, l)
	}
	return release, nil
}

type Conflict struct{ Expected, Current string }

func (c *Conflict) Error() string {
	return "VERSION_CONFLICT: re-read the current file before applying edits"
}

func (s *Session) compare(name, want string) error {
	got, e := s.digest(name)
	if os.IsNotExist(e) {
		got = "missing"
	} else if e != nil {
		return e
	}
	if got != want {
		return &Conflict{want, got}
	}
	return nil
}

func (s *Session) digest(name string) (string, error) {
	info, err := s.SFTPClient.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	if e := s.checkSize(info.Size()); e != nil {
		return "", e
	}
	f, err := s.SFTPClient.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return digest(f, info.Size())
}

func digest(src io.Reader, size int64) (string, error) {
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(src, size+1))
	if e != nil {
		return "", e
	}
	if n != size {
		return "", fmt.Errorf("file size changed")
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

func (s *Session) Rename(from, to string) error {
	for _, name := range []string{from, to} {
		if err := transferPath(name); err != nil {
			return err
		}
		if path.Clean(name) == "/" || path.Base(name) == "." || strings.HasSuffix(name, "/") {
			return fmt.Errorf("invalid rename path")
		}
	}
	if err := s.beginFiles(from); err != nil {
		return err
	}
	defer s.endIO()
	unlock, e := s.lockPaths(from, to)
	if e != nil {
		return e
	}
	defer unlock()
	if _, err := s.SFTPClient.Lstat(to); !os.IsNotExist(err) {
		if err == nil {
			return os.ErrExist
		}
		return err
	}
	return s.SFTPClient.Rename(from, to)
}
