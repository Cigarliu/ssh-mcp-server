package sshmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/encoding/unicode"
)

const textLimit = 8 << 20

type Edit struct {
	Old   string `json:"old_text"`
	New   string `json:"new_text"`
	Count int    `json:"count"`
}
type Patch struct {
	Expected string  `json:"expected_revision"`
	Edits    []Edit  `json:"edits"`
	Preview  bool    `json:"dry_run"`
	Backup   bool    `json:"backup"`
	Restore  string  `json:"restore_from"`
	Content  *string `json:"content"`
}
type document struct {
	raw                              []byte
	text, encoding, ending, revision string
}

func revision(raw []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) }

func (s *Session) document(name string) (document, error) {
	var d document
	info, e := s.SFTPClient.Lstat(name)
	if e != nil {
		return d, e
	}
	if !info.Mode().IsRegular() || info.Size() > textLimit {
		return d, fmt.Errorf("requires a regular text file up to 8 MiB")
	}
	if e = s.checkSize(info.Size()); e != nil {
		return d, e
	}
	f, e := s.SFTPClient.Open(name)
	if e != nil {
		return d, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, textLimit+1))
	if e != nil {
		return d, e
	}
	if int64(len(data)) != info.Size() {
		return d, fmt.Errorf("file changed while reading")
	}
	return decodeDocument(data)
}

func decodeDocument(data []byte) (document, error) {
	d := document{raw: data, revision: revision(data), encoding: "utf-8", ending: "LF"}
	switch {
	case bytes.HasPrefix(data, []byte{239, 187, 191}):
		d.encoding = "utf-8-bom"
		data = data[3:]
	case bytes.HasPrefix(data, []byte{255, 254}) || bytes.HasPrefix(data, []byte{254, 255}):
		d.encoding = "utf-16le"
		if data[0] == 254 {
			d.encoding = "utf-16be"
		}
		var err error
		data, err = unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM).NewDecoder().Bytes(data)
		if err != nil || !bytes.Equal(d.encode(string(data)), d.raw) {
			return d, fmt.Errorf("invalid UTF-16")
		}
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return d, fmt.Errorf("unsupported binary or text encoding")
	}
	d.text = string(data)
	if strings.Contains(d.text, "\r\n") {
		d.ending = "CRLF"
		if strings.Count(d.text, "\r\n") != strings.Count(d.text, "\n") {
			d.ending = "mixed"
		}
	}
	return d, nil
}

func (d document) encode(v string) []byte {
	switch d.encoding {
	case "utf-8-bom":
		return []byte("\ufeff" + v)
	case "utf-16le", "utf-16be":
		order := unicode.LittleEndian
		if d.encoding == "utf-16be" {
			order = unicode.BigEndian
		}
		data, _ := unicode.UTF16(order, unicode.UseBOM).NewEncoder().String(v)
		return []byte(data)
	}
	return []byte(v)
}

func (d document) normalize(v string) string {
	if d.ending == "CRLF" {
		return strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\n", "\r\n")
	}
	return v
}

func (s *Session) ReadText(name string, start, end, maxChars int, contains string) (map[string]any, error) {
	if err := transferPath(name); err != nil {
		return nil, err
	}
	if start < 1 || end != 0 && end < start || maxChars < 1 || maxChars > 65536 {
		return nil, fmt.Errorf("invalid line range or output limit")
	}
	if e := s.beginFiles(name); e != nil {
		return nil, e
	}
	defer s.endIO()
	d, e := s.document(name)
	if e != nil {
		return nil, e
	}
	total := strings.Count(d.text, "\n")
	if len(d.text) > 0 && !strings.HasSuffix(d.text, "\n") {
		total++
	}
	if end == 0 || end > total {
		end = total
	}
	var b strings.Builder
	n, next := 0, 0
	partial := false
	for line := range strings.SplitAfterSeq(d.text, "\n") {
		n++
		if n > end {
			break
		}
		if n < start || !strings.Contains(line, contains) {
			continue
		}
		if contains != "" {
			line = fmt.Sprintf("%d:%s", n, line)
		}
		size := utf8.RuneCountInString(line)
		if size > maxChars {
			if b.Len() > 0 {
				next = n
				break
			}
			b.WriteString(string([]rune(line)[:maxChars]))
			partial = true
			if n < end {
				next = n + 1
			}
			break
		}
		b.WriteString(line)
		maxChars -= size
	}
	return map[string]any{"content": b.String(), "revision": d.revision, "total_lines": total, "line_ending": d.ending, "encoding": d.encoding, "next_line": next, "truncated": partial || next > 0, "partial_line": partial}, nil
}

func (d document) apply(edits []Edit) ([]byte, error) {
	v := d.text
	for i, x := range edits {
		old, repl := d.normalize(x.Old), d.normalize(x.New)
		if old == "" || strings.ContainsRune(repl, 0) {
			return nil, fmt.Errorf("edit %d requires nonempty old_text and valid text", i+1)
		}
		count := strings.Count(v, old)
		want := x.Count
		if want == 0 {
			want = 1
		}
		if count != want {
			return nil, fmt.Errorf("MATCH_COUNT: edit %d matched %d, expected %d", i+1, count, want)
		}
		if len(v)+count*(len(repl)-len(old)) > textLimit {
			return nil, fmt.Errorf("edit exceeds 8 MiB")
		}
		v = strings.ReplaceAll(v, old, repl)
	}
	return d.encode(v), nil
}

func (s *Session) EditText(ctx context.Context, name string, p Patch) (map[string]any, error) {
	if err := transferPath(name); err != nil {
		return nil, err
	}
	if p.Expected == "" || path.Base(name) == "." || strings.HasSuffix(name, "/") {
		return nil, fmt.Errorf("expected_revision and a file path required")
	}
	if e := s.beginFiles(name); e != nil {
		return nil, e
	}
	defer s.endIO()
	d, e := s.document(name)
	create := p.Expected == "missing"
	if os.IsNotExist(e) {
		d = document{revision: "missing", encoding: "utf-8", ending: "LF"}
	} else if e != nil {
		return nil, e
	}
	if d.revision != p.Expected {
		return nil, &Conflict{p.Expected, d.revision}
	}
	var data []byte
	switch {
	case create && p.Content != nil && p.Restore == "" && len(p.Edits) == 0:
		data = []byte(*p.Content)
	case !create && p.Restore != "" && len(p.Edits) == 0 && p.Content == nil:
		prefix := name + ".sshmcp-backup-"
		id, valid := strings.CutPrefix(p.Restore, prefix)
		if !valid || len(id) != 36 || uuid.Validate(id) != nil {
			return nil, fmt.Errorf("restore_from must be a backup of this path")
		}
		previous, e := s.document(p.Restore)
		if e != nil {
			return nil, e
		}
		data = previous.raw
	case !create && len(p.Edits) > 0 && p.Content == nil && p.Restore == "":
		data, e = d.apply(p.Edits)
		if e != nil {
			return nil, e
		}
	default:
		return nil, fmt.Errorf("supply edits, restore_from, or content for a missing file")
	}
	if len(data) > textLimit {
		return nil, fmt.Errorf("edit exceeds 8 MiB")
	}
	after, e := decodeDocument(data)
	if e != nil {
		return nil, e
	}
	result := map[string]any{"dry_run": p.Preview, "changed": d.revision != after.revision, "previous_revision": d.revision, "revision": after.revision, "committed": false}
	if p.Preview {
		result["diff"] = preview(d.text, after.text)
		return result, nil
	}
	if d.revision == after.revision {
		return result, s.compare(name, p.Expected)
	}
	if p.Backup && !create {
		backup := name + ".sshmcp-backup-" + uuid.NewString()
		if _, e = s.publish(ctx, bytes.NewReader(d.raw), int64(len(d.raw)), backup, false, ""); e != nil {
			return nil, e
		}
		result["backup_path"] = backup
	}
	_, e = s.publish(ctx, bytes.NewReader(data), int64(len(data)), name, !create, p.Expected)
	if e != nil {
		return result, e
	}
	result["committed"] = true
	return result, nil
}

// A bounded preview of the changed span, not a patch to be executed.
func preview(a, b string) string {
	i := 0
	for len(a) > 0 && len(b) > 0 {
		x, r, ok := strings.Cut(a, "\n")
		y, t, ok2 := strings.Cut(b, "\n")
		if x != y || ok != ok2 {
			break
		}
		a, b = r, t
		i++
	}
	for len(a) > 0 && len(b) > 0 {
		x, y := strings.LastIndexByte(a, '\n'), strings.LastIndexByte(b, '\n')
		if x < 0 || y < 0 || a[x:] != b[y:] {
			break
		}
		a, b = a[:x], b[:y]
	}
	short := func(v string) string {
		if len(v) > 4096 {
			return strings.ToValidUTF8(v[:4096], "") + "…"
		}
		return v
	}
	return fmt.Sprintf("@@ line %d @@\n-%s\n+%s", i+1, strings.ReplaceAll(short(a), "\n", "\n-"), strings.ReplaceAll(short(b), "\n", "\n+"))
}
