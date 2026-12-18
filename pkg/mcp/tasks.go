package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A private workspace per job. The transient supervisor alone signals
// its own child group. Clients never signal PIDs from stale records.
const jobRoot = `set -eu
umask 077
root="$HOME/.sshmcp-v2-jobs"
test -n "$HOME" && test ! -L "$root" || exit 71
`
const supervisor = `set -u
d=$1
mkfifo "$d/pipe" || exit 73
( head -c 16777216; cat >/dev/null ) < "$d/pipe" > "$d/output" &
pump=$!
setsid sh "$d/run" </dev/null > "$d/pipe" 2>&1 &
child=$!
echo "$$" > "$d/pid"
state=finished
while kill -0 "$child" 2>/dev/null; do
 if test -f "$d/cancel" && kill -TERM -"$child" 2>/dev/null; then
  state=cancelled
  sleep 1
  kill -KILL -"$child" 2>/dev/null || :
  break
 fi
 sleep 0.2
done
wait "$child"
rc=$?
wait "$pump" || state=unknown
if test "$state" = finished && test "$rc" != 0; then state=failed; fi
rm -f "$d/run" "$d/pipe"
echo "$state $rc" > "$d/tmp"
mv "$d/tmp" "$d/result"
`
const jobState = `
state=unknown
rc=-1
if test -f "$d/result"; then
 read -r state rc < "$d/result"
elif test -s "$d/pid" && kill -0 "$(cat "$d/pid")" 2>/dev/null; then
 state=running
 if test -f "$d/cancel"; then state=cancelling; fi
fi
`

var jobPattern = regexp.MustCompile(`^job-[0-9a-f]{32}$`)

func launch(ctx context.Context, session *sshmcp.Session, command, dir string) (map[string]any, error) {
	if len(command) > 65536 || strings.ContainsRune(command, 0) {
		return nil, fmt.Errorf("invalid background command or over 64 KiB")
	}
	id := "job-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if dir != "" {
		command = "cd -- " + shellQuote(dir) + " || exit $?\n" + command
	}
	script := jobRoot + `for util in nohup setsid mkfifo head tail base64; do command -v "$util" >/dev/null || exit 72; done
mkdir -p "$root"
d="$root/` + id + `"
mkdir "$d"
printf '%s\n' ` + shellQuote(command) + ` > "$d/run"
: > "$d/output"
nohup setsid sh -c ` + shellQuote(supervisor) + ` sshmcp "$d" </dev/null >/dev/null 2>&1 &
n=0
until test -s "$d/pid"; do
 n=$((n+1)); test "$n" -lt 50 || exit 75
 sleep 0.1
done
echo ready`
	r, e := session.Run(ctx, script, "", 10*time.Second)
	result := map[string]any{"task_id": id, "state": "unknown"}
	if e != nil || r.ExitCode != 0 || strings.TrimSpace(r.Stdout) != "ready" {
		if e == nil && r.ExitCode == 72 {
			return nil, fmt.Errorf("TASK_UNSUPPORTED: need a POSIX shell, setsid, nohup, mkfifo, head, tail, base64")
		}
		return result, fmt.Errorf("TASK_START_UNKNOWN: inspect %s before retrying", id)
	}
	result["state"] = "running"
	return result, nil
}

func taskScript(id, op string, offset, limit int) string {
	if op == "list" {
		return jobRoot + `n=0
for d in "$root"/job-*; do
 test -d "$d" && test ! -L "$d" || continue
 ` + jobState + `
 printf '%s %s %s\n' "$(basename "$d")" "$state" "$rc"
 n=$((n+1)); test "$n" -lt 101 || break
done`
	}
	script := jobRoot + `d="$root/` + id + `"
test -d "$d" && test ! -L "$d" || exit 74
` + jobState
	if op == "cancel" {
		script += `if test "$state" = running; then : > "$d/cancel"; state=cancelling; fi
`
	}
	if op == "forget" {
		return script + `case "$state" in finished|failed|cancelled)
 rm -f "$d/output" "$d/result" "$d/cancel" "$d/pid"
 rmdir "$d"
 echo 'forgotten -1 0';; *) exit 76;; esac`
	}
	script += `echo "$state $rc $(wc -c < "$d/output")"
`
	if op == "wait" {
		script += "if test \"$state\" != running && test \"$state\" != cancelling; then\n"
	}
	if op == "read" || op == "wait" {
		script += fmt.Sprintf(`tail -c +%d "$d/output" | head -c %d | base64`, offset+1, limit)
	}
	if op == "wait" {
		script += "\nfi"
	}
	return script
}

func (s *Server) handleTask(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	op, id := stringArg(args, "operation"), stringArg(args, "task_id")
	if op != "list" && !jobPattern.MatchString(id) {
		return terminalError(fmt.Errorf("valid task_id required"))
	}
	session, fail := s.activeSSHSession(ctx, stringArg(args, "connection_id"))
	if fail != nil {
		return fail, nil, nil
	}
	limit := intArg(args, "max_bytes", 8192)
	offset := intArg(args, "offset", 0)
	deadline := time.Now().Add(time.Duration(intArg(args, "timeout_ms", 5000)) * time.Millisecond)
	for {
		request := op
		if op == "wait" && !time.Now().Before(deadline) {
			request = "read"
		}
		r, e := session.Run(ctx, taskScript(id, request, offset, limit), "", 10*time.Second)
		if e != nil {
			return terminalError(e)
		}
		if r.ExitCode != 0 {
			return terminalError(fmt.Errorf("task unavailable or operation rejected (status %d)", r.ExitCode))
		}
		if op == "list" {
			items := []map[string]any{}
			for _, line := range strings.Split(r.Stdout, "\n") {
				f := strings.Fields(line)
				if len(f) == 3 && jobPattern.MatchString(f[0]) {
					items = append(items, map[string]any{"task_id": f[0], "state": f[1]})
				}
			}
			return terminalJSON(map[string]any{"tasks": items[:min(100, len(items))], "truncated": len(items) > 100})
		}
		line, encoded, _ := strings.Cut(r.Stdout, "\n")
		var state string
		var code, size int
		if _, err := fmt.Sscan(line, &state, &code, &size); err != nil {
			return terminalError(fmt.Errorf("invalid task response"))
		}
		running := state == "running" || state == "cancelling"
		if request == "wait" && running {
			select {
			case <-ctx.Done():
				return terminalError(ctx.Err())
			case <-time.After(min(300*time.Millisecond, time.Until(deadline))):
			}
			continue
		}
		body := map[string]any{"task_id": id, "state": state, "size": size, "output_limit_reached": size >= 16777216}
		if code >= 0 {
			body["exit_code"] = code
		}
		if op == "read" || op == "wait" {
			data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
			if err != nil {
				return terminalError(err)
			}
			if utf8.Valid(data) {
				body["data"] = string(data)
				body["encoding"] = "utf-8"
			} else {
				body["data"] = base64.StdEncoding.EncodeToString(data)
				body["encoding"] = "base64"
			}
			body["next_offset"] = offset + len(data)
			body["has_more"] = offset+len(data) < size
			body["timed_out"] = op == "wait" && running
		}
		return terminalJSON(body)
	}
}
