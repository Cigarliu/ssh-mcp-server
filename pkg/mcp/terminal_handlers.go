package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/serialmcp"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/cigar/sshmcp/pkg/terminal"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *Server) handleConnectionOpen(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	transportName, _ := args["transport"].(string)
	switch transportName {
	case "ssh":
		if hasAnyArg(args, "device", "baud_rate", "data_bits", "parity", "stop_bits") {
			return terminalError(fmt.Errorf("SSH connections cannot include serial fields"))
		}
		session, err := s.openSSHConnection(ctx, args)
		if err != nil {
			return connectionFailure(err), nil, nil
		}
		caps := session.Capabilities()
		result := map[string]any{"connection_id": s.connectionIDForSession(session), "transport": "ssh", "capabilities": caps, "sudo_mode": session.SudoMode()}
		if boolArgDefault(args, "probe", true) {
			result["environment"] = session.Environment(ctx, boolArgDefault(args, "refresh", false))
		}
		if port := intArg(args, "forward_port", 0); port != 0 {
			local, err := session.Forward(port)
			if err != nil {
				return terminalError(err)
			}
			result["local_port"] = local
		}
		return terminalJSON(result)
	case "serial":
		if hasAnyArg(args, "connection_id", "description", "host", "port", "username", "password", "private_key", "passphrase", "sudo_password", "forward_port", "probe", "refresh") {
			return terminalError(fmt.Errorf("serial connections cannot include SSH fields"))
		}
		device := stringArg(args, "device")
		if device == "" {
			return terminalError(fmt.Errorf("device is required for a serial connection"))
		}
		connection, err := s.serialManager.Open(serialmcp.Config{
			Device:   device,
			BaudRate: intArg(args, "baud_rate", 115200),
			DataBits: intArg(args, "data_bits", 8),
			Parity:   stringArgDefault(args, "parity", "none"),
			StopBits: stringArgDefault(args, "stop_bits", "1"),
		})
		if err != nil {
			return terminalError(err)
		}
		return terminalJSON(map[string]any{
			"connection_id": connection.ID,
			"transport":     "serial",
			"capabilities":  []string{"terminal"},
		})
	default:
		return terminalError(fmt.Errorf("transport must be ssh or serial"))
	}
}

func (s *Server) openSSHConnection(ctx context.Context, args map[string]any) (*sshmcp.Session, error) {
	var host, username, password, privateKey string
	var profileToSave *sshmcp.HostConfig
	port := s.sessionManager.DefaultPort()
	connectionID := stringArg(args, "connection_id")
	var jump *sshmcp.Session
	if via := s.sessionManager.JumpHost(connectionID); via != "" {
		if via == connectionID || s.sessionManager.JumpHost(via) != "" || hasAnyArg(args, "host", "username") {
			return nil, fmt.Errorf("jump hosts require two distinct saved profiles and a single hop")
		}
		var err error
		jump, err = s.openSSHConnection(ctx, map[string]any{"connection_id": via})
		if err != nil {
			if errors.Is(err, state.ErrProfileMissing) {
				return nil, fmt.Errorf("jump profile unavailable")
			}
			return nil, err
		}
	}
	unlock, err := s.terminals.LockConnection(ctx, "open:"+connectionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if connectionID != "" && !hasAnyArg(args, "host", "port", "username", "password", "private_key") {
		if existing, err := s.sessionManager.GetSessionByIDOrAlias(connectionID); err == nil {
			if hasAnyArg(args, "sudo_password", "passphrase") {
				return nil, connectionInput("connection already open, credentials cannot be changed in place")
			}
			return existing, nil
		}
		saved, err := s.hostManager.GetHost(connectionID)
		if err != nil {
			return nil, err
		}
		host = saved.Host
		username = saved.Username
		port = saved.Port
		if port == 0 {
			port = s.sessionManager.DefaultPort()
		}
		password = saved.Password
		privateKey = saved.PrivateKeyPath
		if privateKey == "" && stringArg(args, "passphrase") != "" {
			return nil, connectionInput("passphrase requires a saved SSH connection with private_key_path")
		}
	} else {
		host = stringArg(args, "host")
		username = stringArg(args, "username")
		password = stringArg(args, "password")
		privateKey = stringArg(args, "private_key")
		if host == "" || username == "" {
			return nil, connectionInput("host and username are required for a direct SSH connection")
		}
		if _, present := args["port"]; present {
			port = intArg(args, "port", 0)
		}
		if password != "" && privateKey != "" {
			return nil, connectionInput("provide password or private_key for direct SSH, not both")
		}
		if privateKey == "" && stringArg(args, "passphrase") != "" {
			return nil, connectionInput("passphrase requires private_key for direct SSH")
		}
		if s.stateStore != nil {
			if connectionID == "" {
				return nil, connectionInput("first direct SSH connection requires a model-chosen connection_id")
			}
			if err := sshmcp.ValidateConnectionID(connectionID); err != nil {
				return nil, connectionInput("invalid connection_id format")
			}
			description := stringArg(args, "description")
			if description == "" {
				return nil, connectionInput("first direct SSH connection requires a description")
			}
			profileToSave = &sshmcp.HostConfig{
				Host: host, Port: port, Username: username, Password: password,
				PrivateKeyPath: privateKey, Description: description,
			}
		}
	}
	if port < 1 || port > 65535 {
		return nil, connectionInput("port must be between 1 and 65535")
	}
	auth := &sshmcp.AuthConfig{SudoPassword: stringArg(args, "sudo_password")}
	if jump != nil {
		auth.Jump = jump.SSHClient
	}
	if strings.ContainsAny(auth.SudoPassword, "\r\n") {
		return nil, connectionInput("invalid sudo credential")
	}
	if privateKey != "" {
		auth.Type = sshmcp.AuthTypePrivateKey
		auth.PrivateKey = privateKey
		auth.Passphrase = stringArg(args, "passphrase")
	} else {
		auth.Type = sshmcp.AuthTypePassword
		auth.Password = password
		if auth.Password == "" {
			return nil, connectionInput("password or private_key is required for an SSH connection")
		}
	}
	if profileToSave == nil {
		return s.sessionManager.OpenSession(ctx, host, port, username, auth, connectionID, nil)
	}
	reservation, err := s.stateStore.ReserveProfile(connectionID)
	if err != nil {
		return nil, err
	}
	defer reservation.Close()
	return s.sessionManager.OpenSession(ctx, host, port, username, auth, connectionID, func() error {
		return s.hostManager.SaveHost(connectionID, *profileToSave)
	})
}

func (s *Server) connectionIDForSession(session *sshmcp.Session) string {
	session.RLock()
	defer session.RUnlock()
	if session.Alias != "" {
		return session.Alias
	}
	return session.ID
}

func (s *Server) connectionDescription(connectionID string) string {
	host, err := s.hostManager.GetHost(connectionID)
	if err != nil {
		return ""
	}
	return host.Description
}

func hasAnyArg(args map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, present := args[key]; present {
			return true
		}
	}
	return false
}

func (s *Server) sshCapabilities() []string {
	return []string{"exec", "terminal", "tui", "files"}
}

const historyWarning = "HISTORY_NOT_SAVED: the operation was attempted but its history could not be saved. Do not repeat the operation just to restore history."

func (s *Server) recordSessionHistory(session *sshmcp.Session, kind, input, output, status string, exitCode *int) string {
	if s.stateStore == nil {
		return ""
	}
	if session == nil {
		return historyWarning
	}
	id := s.connectionIDForSession(session)
	profile, err := s.stateStore.GetProfile(id)
	if err == nil {
		err = s.stateStore.RecordHistory(state.HistoryEntry{ConnectionID: id, DescriptionSnapshot: profile.Description, Kind: kind, Input: input, Output: output, State: status, ExitCode: exitCode})
	}
	if err != nil {
		if s.logger != nil {
			s.logger.Warn().Err(err).Str("connection_id", id).Msg("Record persistent execution history")
		}
		return historyWarning
	}
	return ""
}

func (s *Server) handleConnectionClose(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	connectionID := stringArg(args, "connection_id")
	if connectionID == "" {
		return terminalError(fmt.Errorf("connection_id is required"))
	}
	if strings.HasPrefix(connectionID, "serial-") {
		unlock, err := s.terminals.LockConnection(ctx, connectionID)
		if err != nil {
			return terminalError(err)
		}
		defer unlock()
		s.terminals.RemoveByConnection(connectionID)
		if err := s.serialManager.Close(connectionID); err != nil {
			return terminalError(err)
		}
	} else {
		session, err := s.sessionManager.GetSessionByIDOrAlias(connectionID)
		if err != nil {
			return terminalError(err)
		}
		unlock, err := s.terminals.LockConnection(ctx, session.ID)
		if err != nil {
			return terminalError(err)
		}
		defer unlock()
		s.terminals.RemoveByConnection(session.ID)
		if err := s.sessionManager.RemoveSession(session.ID); err != nil {
			return terminalError(err)
		}
		connectionID = s.connectionIDForSession(session)
	}
	return terminalJSON(map[string]any{"connection_id": connectionID, "closed": true})
}

func (s *Server) handleConnectionList(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	connections := make([]map[string]any, 0)
	for _, session := range s.sessionManager.ListSessions() {
		connectionID := s.connectionIDForSession(session)
		connections = append(connections, map[string]any{
			"connection_id": connectionID,
			"transport":     "ssh",
			"description":   s.connectionDescription(connectionID),
			"active":        true,
			"capabilities":  session.KnownCapabilities(), "sudo_mode": session.SudoMode(),
		})
	}
	for _, connection := range s.serialManager.List() {
		connections = append(connections, map[string]any{
			"connection_id": connection.ID,
			"transport":     "serial",
			"device":        connection.Device,
			"baud_rate":     connection.BaudRate,
			"capabilities":  []string{"terminal"},
		})
	}
	sort.Slice(connections, func(i, j int) bool {
		leftTransport := connections[i]["transport"].(string)
		rightTransport := connections[j]["transport"].(string)
		if leftTransport != rightTransport {
			return leftTransport < rightTransport
		}
		return connections[i]["connection_id"].(string) < connections[j]["connection_id"].(string)
	})
	savedHosts := make([]map[string]any, 0)
	hosts, err := s.hostManager.ListPersistentHosts()
	if err != nil {
		return terminalError(fmt.Errorf("list persistent connections: %w", err))
	}
	for name, host := range hosts {
		entry := map[string]any{"connection_id": name, "description": host.Description, "transport": "ssh"}
		if boolArgDefault(args, "include_shared", false) {
			active, err := s.sessionManager.SharedActivity(name)
			if err != nil {
				return terminalError(err)
			}
			entry["active_on_machine"] = active
		}
		savedHosts = append(savedHosts, entry)
	}
	sort.Slice(savedHosts, func(i, j int) bool {
		return savedHosts[i]["connection_id"].(string) < savedHosts[j]["connection_id"].(string)
	})
	ports, err := serialmcp.ListPorts()
	if ports == nil {
		ports = []string{}
	}
	if boolArgDefault(args, "compact", false) {
		active := map[string]map[string]any{}
		for _, v := range connections {
			active[v["connection_id"].(string)] = v
		}
		for _, v := range savedHosts {
			id := v["connection_id"].(string)
			current, exists := active[id]
			v["active"] = exists
			if exists {
				v["sudo_mode"] = current["sudo_mode"]
				delete(active, id)
			}
		}
		connections = savedHosts
		for _, v := range active {
			connections = append(connections, v)
		}
		savedHosts = make([]map[string]any, 0)
	}
	payload := map[string]any{"connections": connections, "saved_ssh_hosts": savedHosts, "serial_ports": ports}
	if err != nil {
		payload["serial_error"] = err.Error()
	}
	return terminalJSON(payload)
}

func (s *Server) handleConnectionHistory(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	if s.stateStore == nil {
		return terminalError(fmt.Errorf("persistent history is unavailable because the state store is not configured"))
	}
	connectionID := stringArg(args, "connection_id")
	host, err := s.hostManager.GetHost(connectionID)
	if err != nil {
		return terminalError(err)
	}
	entries, err := s.stateStore.HistoryPage(connectionID, intArg(args, "limit", 10), int64(intArg(args, "before_id", 0)), stringArg(args, "instance_id"))
	if err != nil {
		return terminalError(err)
	}
	history := make([]map[string]any, 0, len(entries))
	budget := 24000
	for _, entry := range entries {
		if boolArgDefault(args, "summary", false) {
			entry.Output = ""
			entry.Input, _ = truncateText(entry.Input, 200)
		}
		if budget <= 0 {
			break
		}
		entry.Output, _ = truncateText(entry.Output, budget)
		budget -= len(entry.Input) + len(entry.Output)
		item := map[string]any{
			"id": entry.ID, "instance_id": entry.InstanceID, "kind": entry.Kind, "input": entry.Input, "output": entry.Output,
			"state": entry.State, "created_at": entry.CreatedAt.Format(time.RFC3339),
		}
		if entry.ExitCode != nil {
			item["exit_code"] = *entry.ExitCode
		}
		history = append(history, item)
	}
	result := obj{"connection_id": connectionID, "description": host.Description, "history": history}
	if len(history) > 0 {
		result["next_before_id"] = history[len(history)-1]["id"]
	}
	return terminalJSON(result)
}

func (s *Server) handleTerminalOpen(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	if failure := checkRemotePath(args, "working_dir", true); failure != nil {
		return failure, nil, nil
	}
	connectionID := stringArg(args, "connection_id")
	profile := stringArgDefault(args, "profile", "shell")
	if profile != "shell" && profile != "tui" {
		return terminalError(fmt.Errorf("profile must be shell or tui"))
	}
	if strings.HasPrefix(connectionID, "serial-") {
		if profile == "tui" {
			return terminalError(fmt.Errorf("serial terminals do not provide a TUI screen; use profile shell"))
		}
		if workingDir := stringArg(args, "working_dir"); workingDir != "" {
			return terminalError(fmt.Errorf("working_dir is supported only for SSH terminals"))
		}
		unlock, err := s.terminals.LockConnection(ctx, connectionID)
		if err != nil {
			return terminalError(err)
		}
		defer unlock()
		if existing := s.terminals.FindByConnection(connectionID); existing != nil {
			if existing.Profile != profile {
				return terminalError(fmt.Errorf("terminal %q is already open with profile %q; close it before reopening with %q", existing.ID, existing.Profile, profile))
			}
			return terminalOpenResult(existing, connectionID)
		}
		connection, err := s.serialManager.Get(connectionID)
		if err != nil {
			return terminalError(err)
		}
		entry := s.terminals.Register(connectionID, "serial", "shell", connection.Terminal(), func() error {
			return s.serialManager.Close(connectionID)
		}, nil)
		return terminalOpenResult(entry, connectionID)
	}

	session, err := s.resolve(ctx, connectionID)
	if err != nil {
		return connectionFailure(err), nil, nil
	}
	unlock, err := s.terminals.LockConnection(ctx, session.ID)
	if err != nil {
		return terminalError(err)
	}
	defer unlock()
	connectionID = session.ID
	if existing := s.terminals.FindByConnection(connectionID); existing != nil {
		if existing.Profile != profile {
			return terminalError(fmt.Errorf("terminal %q is already open with profile %q; close it before reopening with %q", existing.ID, existing.Profile, profile))
		}
		if stringArg(args, "working_dir") != "" {
			return terminalError(fmt.Errorf("working_dir can only be set when opening a new terminal; use terminal_interact to change an existing shell directory"))
		}
		return terminalOpenResult(existing, s.connectionIDForSession(session))
	}
	rows, err := terminalDimension("rows", numberArg(args, "rows"), 40, maxTerminalRows)
	if err != nil {
		return terminalError(err)
	}
	cols, err := terminalDimension("cols", numberArg(args, "cols"), 160, maxTerminalCols)
	if err != nil {
		return terminalError(err)
	}

	shell := session.GetShellSession()
	if shell != nil && shell.Terminal != nil && !shell.Terminal.Status().Closed {
		isRaw := shell.Config != nil && shell.Config.Mode == sshmcp.TerminalModeRaw
		if (profile == "tui") != isRaw {
			return terminalError(fmt.Errorf("an existing SSH shell uses a different terminal mode; close the connection before opening profile %q", profile))
		}
	}
	if shell == nil || shell.Terminal == nil || shell.Terminal.Status().Closed {
		config := sshmcp.DefaultShellConfig()
		config.ANSIMode = sshmcp.ANSIRaw
		if profile == "tui" {
			config.Mode = sshmcp.TerminalModeRaw
		}
		shell, err = session.CreateShellWithConfig("xterm-256color", rows, cols, config)
		if err != nil {
			return terminalError(err)
		}
	}
	if workingDir := stringArg(args, "working_dir"); workingDir != "" {
		if err := shell.WriteInput("cd -- " + shellQuote(workingDir) + "\n"); err != nil {
			return terminalError(err)
		}
	}
	entry := s.terminals.Register(session.ID, "ssh", profile, shell.Terminal, shell.Close, func(width, height int) error {
		return shell.Resize(uint16(height), uint16(width))
	})
	return terminalOpenResult(entry, s.connectionIDForSession(session))
}

func (s *Server) handleTerminalInteract(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	entry, err := s.terminals.Get(stringArg(args, "terminal_id"))
	if err != nil {
		return terminalError(err)
	}
	input, err := terminalInput(stringArg(args, "input"), stringArgDefault(args, "input_mode", "raw"))
	if err != nil {
		return terminalError(err)
	}
	waitKind := terminal.WaitKind(stringArgDefault(args, "wait", string(terminal.WaitQuiet)))
	switch waitKind {
	case terminal.WaitNone, terminal.WaitUntil, terminal.WaitQuiet:
	default:
		return terminalError(fmt.Errorf("invalid wait value %q", waitKind))
	}
	quietMS, err := boundedIntArg(args, "quiet_ms", 150, 1, 10000)
	if err != nil {
		return terminalError(err)
	}
	maxBytes, err := boundedIntArg(args, "max_bytes", terminal.DefaultMaxBytes, 1, 65536)
	if err != nil {
		return terminalError(err)
	}
	timeoutMS, err := boundedIntArg(args, "timeout_ms", 3000, 1, 60000)
	if err != nil {
		return terminalError(err)
	}
	request := terminal.InteractRequest{
		Input: input,
		Wait: terminal.Wait{
			Kind:  waitKind,
			Until: stringArg(args, "until"),
			Quiet: time.Duration(quietMS) * time.Millisecond,
		},
		MaxBytes: maxBytes,
	}
	if offset, ok := uintArg(args, "from_offset"); ok {
		request.FromOffset = &offset
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := entry.Session.Interact(callCtx, request)
	if err != nil {
		return terminalError(err)
	}
	if len(input) > 0 && entry.Transport == "ssh" && !boolArgDefault(args, "sensitive", false) && !secretSyntax.Match(input) && !secretSyntax.MatchString(result.Data) {
		session, _ := s.sessionManager.GetSession(entry.ConnectionID)
		if warning := s.recordSessionHistory(session, "terminal", string(input), result.Data, result.State, nil); warning != "" {
			return terminalJSON(struct {
				terminal.Result
				HistoryWarning string `json:"history_warning"`
			}{result, warning})
		}
	}
	return terminalJSON(result)
}

func (s *Server) handleTerminalView(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	entry, err := s.terminals.Get(stringArg(args, "terminal_id"))
	if err != nil {
		return terminalError(err)
	}
	if entry.Profile != "tui" {
		return terminalError(fmt.Errorf("terminal %q uses profile %q; terminal_view requires profile tui", entry.ID, entry.Profile))
	}
	screen := entry.Session.Screen()
	if screen == nil {
		return terminalError(fmt.Errorf("terminal %q has no screen projection", entry.ID))
	}
	content := screen.Snapshot()
	maxChars := intArg(args, "max_chars", 8000)
	content, truncated := truncateText(content, maxChars)
	x, y := screen.Cursor()
	width, height := screen.Size()
	return terminalJSON(map[string]any{
		"screen":      content,
		"screen_hash": terminal.ScreenHash(screen),
		"cursor":      map[string]int{"x": x, "y": y},
		"size":        map[string]int{"width": width, "height": height},
		"truncated":   truncated,
	})
}

func (s *Server) handleTerminalClose(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
	id := stringArg(args, "terminal_id")
	entry, err := s.terminals.Get(id)
	if err != nil {
		return terminalError(err)
	}
	unlock, err := s.terminals.LockConnection(ctx, entry.ConnectionID)
	if err != nil {
		return terminalError(err)
	}
	defer unlock()
	if err := s.terminals.Close(id); err != nil {
		return terminalError(err)
	}
	return terminalJSON(map[string]any{"terminal_id": id, "closed": true})
}

func terminalOpenResult(entry *terminal.Entry, publicID string) (*mcp.CallToolResult, any, error) {
	status := entry.Session.Status()
	return terminalJSON(map[string]any{
		"terminal_id":   entry.ID,
		"connection_id": publicID,
		"transport":     entry.Transport,
		"profile":       entry.Profile,
		"screen":        entry.Profile == "tui" && entry.Session.Screen() != nil,
		"start_offset":  status.StartOffset,
		"end_offset":    status.EndOffset,
	})
}

func terminalJSON(value any) (*mcp.CallToolResult, any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return terminalError(fmt.Errorf("encode terminal result: %w", err))
	}
	return &mcp.CallToolResult{Content: textContent(string(encoded))}, value, nil
}

func terminalError(err error) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: textContent(err.Error()), IsError: true}, nil, nil
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func stringArgDefault(args map[string]any, key, fallback string) string {
	if value := stringArg(args, key); value != "" {
		return value
	}
	return fallback
}

func numberArg(args map[string]any, key string) float64 {
	switch value := args[key].(type) {
	case float64:
		return value
	case float32:
		return float64(value)
	case int:
		return float64(value)
	case int64:
		return float64(value)
	default:
		return 0
	}
}

func intArg(args map[string]any, key string, fallback int) int {
	if value := numberArg(args, key); value > 0 && value == float64(int(value)) {
		return int(value)
	}
	return fallback
}

func boundedIntArg(args map[string]any, key string, fallback, minimum, maximum int) (int, error) {
	if _, present := args[key]; !present {
		return fallback, nil
	}
	value := numberArg(args, key)
	if value != float64(int(value)) || value < float64(minimum) || value > float64(maximum) {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", key, minimum, maximum)
	}
	return int(value), nil
}

func uintArg(args map[string]any, key string) (uint64, bool) {
	value := numberArg(args, key)
	if value < 0 || value != float64(uint64(value)) {
		return 0, false
	}
	if _, present := args[key]; !present {
		return 0, false
	}
	return uint64(value), true
}

func terminalInput(input, mode string) ([]byte, error) {
	switch mode {
	case "raw":
		return []byte(input), nil
	case "line":
		if input != "" && !strings.HasSuffix(input, "\n") {
			input += "\n"
		}
		return []byte(input), nil
	case "key":
		keys := map[string]string{
			"enter": "\r", "tab": "\t", "esc": "\x1b", "ctrl+c": "\x03", "ctrl+d": "\x04", "ctrl+z": "\x1a",
			"up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
		}
		value, ok := keys[strings.ToLower(input)]
		if !ok {
			return nil, fmt.Errorf("unsupported key %q", input)
		}
		return []byte(value), nil
	default:
		return nil, fmt.Errorf("input_mode must be raw, line, or key")
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
