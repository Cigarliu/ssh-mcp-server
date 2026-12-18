package sshmcp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func (s *Session) ExecuteCommand(command string, timeout time.Duration) (*CommandResult, error) {
	return s.Run(context.Background(), command, "", timeout)
}

func (s *Session) ExecuteCommandWithWorkingDir(command, dir string, timeout time.Duration) (*CommandResult, error) {
	return s.Run(context.Background(), command, dir, timeout)
}

// Run never retries. Once an exec request was sent, loss of the channel is
// not proof the command failed or that its effects were cancelled.
func (s *Session) Run(parent context.Context, command, dir string, timeout time.Duration) (*CommandResult, error) {
	return s.RunAs(parent, command, dir, timeout, false)
}

func (s *Session) SudoMode() string {
	if s.AuthConfig != nil && s.AuthConfig.SudoPassword != "" {
		return "managed"
	}
	return "non_interactive"
}

func (s *Session) RunAs(parent context.Context, command, dir string, timeout time.Duration, elevate bool) (*CommandResult, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if dir != "" {
		if err := ValidateRemotePath(dir); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	if s.State == SessionStateClosed || s.SSHClient == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("session closed")
	}
	s.inFlight++
	s.LastUsedAt = time.Now()
	s.mu.Unlock()
	defer s.endIO()
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if timeout <= 0 {
		ctx = parent
	}
	var out, errOut outputBuffer
	marker := ""
	if elevate {
		marker = "sshmcp-" + uuid.NewString() + "-started"
	}
	done := make(chan error, 1)
	var mu sync.Mutex
	var live *ssh.Session
	go func() {
		ch, e := s.SSHClient.NewSession()
		if e != nil {
			done <- e
			return
		}
		defer ch.Close()
		mu.Lock()
		live = ch
		mu.Unlock()
		if ctx.Err() != nil {
			done <- ctx.Err()
			return
		}
		ch.Stdout = &out
		ch.Stderr = &errOut
		cmd := command
		if dir != "" {
			cmd = workingDirectoryCommand(dir) + " || exit $?\n" + cmd
		}
		if elevate {
			// Never interpolate a secret in a shell command, including when sudo
			// has cached credentials. Detach stdin before executing the payload.
			flags := "-n"
			if s.SudoMode() == "managed" {
				flags = "-k -S -p ''"
				ch.Stdin = strings.NewReader(s.AuthConfig.SudoPassword + "\n")
			}
			payload := "exec </dev/null\nprintf '%s' " + marker + " >&2\n" + cmd
			cmd = "sudo " + flags + " -- /bin/sh -c '" + strings.ReplaceAll(payload, "'", "'\"'\"'") + "'"
		}
		done <- ch.Run(cmd)
	}()
	result := &CommandResult{ExitCode: -1}
	select {
	case <-ctx.Done():
		mu.Lock()
		ch := live
		mu.Unlock()
		if ch != nil {
			go func() { _ = ch.Signal(ssh.SIGTERM); _ = ch.Close() }()
		}
		result.Error = ctx.Err()
		result.TimedOut = ctx.Err() == context.DeadlineExceeded
	case e := <-done:
		result.Error = e
		if e == nil {
			result.ExitCode = 0
		} else if se, ok := e.(*ssh.ExitError); ok {
			result.ExitCode = se.ExitStatus()
		} else {
			return nil, fmt.Errorf("OUTCOME_UNKNOWN: %w", e)
		}
	}
	var cut1, cut2 bool
	result.Stdout, cut1 = out.snapshot()
	result.Stderr, cut2 = errOut.snapshot()
	if elevate {
		result.SudoStarted = strings.Contains(result.Stderr, marker)
		result.Stderr = strings.Replace(result.Stderr, marker, "", 1)
		if s.SudoMode() == "managed" {
			result.Stdout = strings.ReplaceAll(result.Stdout, s.AuthConfig.SudoPassword, "[redacted]")
			result.Stderr = strings.ReplaceAll(result.Stderr, s.AuthConfig.SudoPassword, "[redacted]")
		}
	}
	result.Truncated = cut1 || cut2
	result.ExecutionTime = time.Since(start).String()
	return result, nil
}

// Bound memory while still draining both SSH streams. Keep the first and
// last 64 KiB separately so error summaries survive verbose build output.
const halfOutput = 64 << 10

type outputBuffer struct {
	mu          sync.Mutex
	first, last []byte
	truncated   bool
}

func (b *outputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	k := min(n, halfOutput-len(b.first))
	b.first = append(b.first, p[:k]...)
	p = p[k:]
	if over := len(b.last) + len(p) - halfOutput; over > 0 {
		b.truncated = true
		if len(p) >= halfOutput {
			b.last = b.last[:0]
			p = p[len(p)-halfOutput:]
		} else {
			b.last = b.last[:copy(b.last, b.last[over:])]
		}
	}
	b.last = append(b.last, p...)
	return n, nil
}

func (b *outputBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	mid := ""
	if b.truncated {
		mid = "\n[...]\n"
	}
	return string(b.first) + mid + string(b.last), b.truncated
}

// ExecuteCommandOutput executes a command and returns combined output
func (s *Session) ExecuteCommandOutput(command string, timeout time.Duration) (string, error) {
	result, err := s.ExecuteCommand(command, timeout)
	if err != nil {
		return "", err
	}

	// 合并 stdout 和 stderr
	output := result.Stdout
	if result.Stderr != "" {
		if output != "" {
			output += "\n"
		}
		output += result.Stderr
	}

	return output, nil
}

// ExecuteBatchCommands executes multiple commands in sequence
func (s *Session) ExecuteBatchCommands(commands []string, stopOnError bool, timeout time.Duration) ([]*CommandResult, *BatchResultSummary, error) {
	results := make([]*CommandResult, len(commands))
	summary := &BatchResultSummary{
		Total:   len(commands),
		Success: 0,
		Failed:  0,
	}

	for i, cmd := range commands {
		result, err := s.ExecuteCommand(cmd, timeout)
		if err != nil {
			// 执行出错
			results[i] = &CommandResult{
				ExitCode:      -1,
				Stdout:        "",
				Stderr:        err.Error(),
				ExecutionTime: "0s",
				Error:         err,
			}
			summary.Failed++

			if stopOnError {
				return results, summary, fmt.Errorf("command %d failed: %w", i+1, err)
			}
		} else {
			// 执行成功
			results[i] = result
			if result.ExitCode == 0 {
				summary.Success++
			} else {
				summary.Failed++
				if stopOnError {
					return results, summary, fmt.Errorf("command %d failed with exit code %d", i+1, result.ExitCode)
				}
			}
		}
	}

	return results, summary, nil
}

// BatchResultSummary represents the summary of batch command execution
type BatchResultSummary struct {
	Total   int `json:"total"`
	Success int `json:"success"`
	Failed  int `json:"failed"`
}

// ExecuteScript preserves shell control flow and the working directory.
func (s *Session) ExecuteScript(script string, timeout time.Duration) (*CommandResult, error) {
	return s.ExecuteCommand(script, timeout)
}
