package sshmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type SyncOptions struct {
	Exclude     []string `json:"exclude"`
	DryRun      bool     `json:"dry_run"`
	Overwrite   bool     `json:"overwrite"`
	DeleteExtra bool     `json:"delete_extra"`
	Plan        string   `json:"plan_revision"`
}
type change struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Size   int64  `json:"size"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

func excluded(patterns []string, name string) bool {
	for _, p := range patterns {
		if yes, _ := path.Match(p, name); yes {
			return true
		}
		if yes, _ := path.Match(p, path.Base(name)); yes {
			return true
		}
	}
	return false
}

// Prefer an on-device checksum to avoid downloading unchanged files. A
// missing utility (including SFTP-only accounts) falls back to streaming.
// Writes always verify the SFTP target again under the publication lock.
func (s *Session) syncDigest(ctx context.Context, name string) (string, error) {
	if s.SSHClient != nil {
		cmd := "sha256sum < '" + strings.ReplaceAll(name, "'", "'\"'\"'") + "'"
		r, e := s.Run(ctx, cmd, "", 15*time.Second)
		if e == nil && r.ExitCode == 0 {
			fields := strings.Fields(r.Stdout)
			if len(fields) > 0 && len(fields[0]) == 64 {
				if _, err := hex.DecodeString(fields[0]); err == nil {
					return "sha256:" + fields[0], nil
				}
			}
		}
	}
	return s.digest(name)
}

// Sync is unidirectional. Destructive pruning is restricted to unchanged,
// explicitly previewed regular files, never a recursive directory deletion.
func (s *Session) Sync(ctx context.Context, local, remote string, o SyncOptions) (map[string]any, error) {
	if e := transferPath(remote); e != nil {
		return nil, e
	}
	if o.DeleteExtra && (path.Clean(remote) == "/" || path.Clean(remote) == ".") {
		return nil, fmt.Errorf("refusing to prune root or working directory")
	}
	for _, p := range o.Exclude {
		if _, e := path.Match(p, ""); e != nil {
			return nil, e
		}
	}
	if e := s.beginFiles(remote); e != nil {
		return nil, e
	}
	defer s.endIO()
	if info, e := os.Lstat(local); e != nil || !info.IsDir() {
		return nil, fmt.Errorf("select a local directory")
	}
	root, e := os.OpenRoot(local)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	c := s.SFTPClient
	changes := []change{}
	seen := map[string]bool{}
	unchanged, scanned := 0, 0
	var planned int64
	e = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if rel != "." {
			if e := childName(entry.Name()); e != nil {
				return e
			}
			if excluded(o.Exclude, rel) {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if len(changes) >= 100000 {
			return fmt.Errorf("plan too large, choose a smaller subtree")
		}
		if o.DeleteExtra {
			seen[rel] = true
		}
		dest := path.Join(remote, rel)
		info, e := c.Lstat(dest)
		missing := os.IsNotExist(e)
		if e != nil && !missing {
			return e
		}
		if entry.IsDir() {
			if missing {
				changes = append(changes, change{Path: rel, Action: "mkdir"})
			} else if !info.IsDir() {
				return fmt.Errorf("directory conflict: %s", rel)
			}
			return nil
		}
		if !entry.Type().IsRegular() || (!missing && !info.Mode().IsRegular()) {
			return fmt.Errorf("unsupported entry: %s", rel)
		}
		f, e := root.Open(filepath.FromSlash(rel))
		if e != nil {
			return e
		}
		defer f.Close()
		stat, e := f.Stat()
		if e != nil {
			return e
		}
		if e = s.checkSize(stat.Size()); e != nil {
			return e
		}
		hash, e := digest(f, stat.Size())
		if e != nil {
			return e
		}
		scanned++
		item := change{Path: rel, Size: stat.Size(), Action: "create", Before: "missing", After: hash}
		if !missing {
			before, e := s.syncDigest(ctx, dest)
			if e != nil {
				return e
			}
			if hash == before {
				unchanged++
				return nil
			}
			item.Before = before
			item.Action = "update"
		}
		planned += item.Size
		changes = append(changes, item)
		return nil
	})
	if e != nil {
		return nil, e
	}
	if o.DeleteExtra {
		var visit func(string) error
		visit = func(rel string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := c.ReadDir(path.Join(remote, rel))
			if err != nil {
				return err
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, entry := range entries {
				if e := childName(entry.Name()); e != nil {
					return e
				}
				child := path.Join(rel, entry.Name())
				if excluded(o.Exclude, child) || strings.HasPrefix(entry.Name(), ".sshmcp-") || strings.Contains(child, ".sshmcp-backup-") {
					continue
				}
				if entry.IsDir() {
					if e := visit(child); e != nil {
						return e
					}
					continue
				}
				if seen[child] || !entry.Mode().IsRegular() {
					continue
				}
				if len(changes) >= 100000 {
					return fmt.Errorf("plan too large")
				}
				hash, e := s.syncDigest(ctx, path.Join(remote, child))
				if e != nil {
					return e
				}
				changes = append(changes, change{Path: child, Action: "delete", Before: hash})
			}
			return nil
		}
		if len(changes) == 0 || changes[0].Path != "." {
			if e = visit("."); e != nil {
				return nil, e
			}
		}
	}
	raw, _ := json.Marshal([]any{s.Alias, remote, changes})
	plan := revision(raw)
	result := map[string]any{"dry_run": o.DryRun, "scanned": scanned, "unchanged": unchanged, "bytes_planned": planned, "plan_revision": plan, "total_changes": len(changes), "changes": changes[:min(len(changes), 100)], "truncated": len(changes) > 100, "completed": 0}
	if o.DryRun {
		return result, nil
	}
	if o.Plan != "" && o.Plan != plan {
		return result, &Conflict{o.Plan, plan}
	}
	for _, x := range changes {
		if x.Action == "update" && !o.Overwrite {
			return result, fmt.Errorf("updates require overwrite=true")
		}
		if x.Action == "delete" && (o.Plan == "" || len(changes) > 100) {
			return result, fmt.Errorf("pruning requires a complete dry_run preview and its plan_revision")
		}
	}
	for i, x := range changes {
		if e = ctx.Err(); e != nil {
			return result, e
		}
		dest := path.Join(remote, x.Path)
		switch x.Action {
		case "mkdir":
			e = c.MkdirAll(dest)
		case "delete":
			var unlock func()
			unlock, e := s.lockPaths(dest)
			if e != nil {
				return result, e
			}
			err := s.compare(dest, x.Before)
			if err == nil {
				err = c.Remove(dest)
			}
			unlock()
			if err != nil {
				return result, err
			}
		default:
			f, err := root.Open(filepath.FromSlash(x.Path))
			if err != nil {
				return result, err
			}
			h := sha256.New()
			src := &checkedReader{Reader: io.TeeReader(f, h), verify: func() bool { return fmt.Sprintf("sha256:%x", h.Sum(nil)) == x.After }}
			_, e = s.publish(ctx, src, x.Size, dest, x.Action == "update", x.Before)
			f.Close()
		}
		if e != nil {
			return result, e
		}
		result["completed"] = i + 1
	}
	return result, nil
}

type checkedReader struct {
	io.Reader
	verify func() bool
}

func (r *checkedReader) Read(b []byte) (int, error) {
	n, e := r.Reader.Read(b)
	if e == io.EOF && !r.verify() {
		return n, fmt.Errorf("source changed during sync")
	}
	return n, e
}
