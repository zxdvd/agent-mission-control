package managerchat

import (
	"bufio"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The native transcript lives in DSH. Record the binding and the send boundary only.
const ACPMigration = `-- +goose Up
CREATE TABLE manager_chat_acp_session (
 singleton INTEGER PRIMARY KEY CHECK (singleton=1), cwd TEXT NOT NULL,
 session_id TEXT NOT NULL, default_model TEXT NOT NULL, default_effort TEXT NOT NULL
);
CREATE TABLE manager_chat_acp_prompts (
 turn_id TEXT PRIMARY KEY REFERENCES manager_chat_turns(id), session_id TEXT NOT NULL
);`

//go:embed acp_policy.mjs
var acpPolicy []byte

var errACPUncertain = errors.New("DSH prompt outcome unknown")

func (s *Service) settleUncertainACP(ctx context.Context, current job) error {
	reply := localizedDomain(current, "This turn may have reached DSH. Its outcome is unconfirmed. You can continue the conversation.", "本轮请求可能已送达，结果待核对。可以继续聊天。")
	return s.finish(ctx, current, ReasoningInput{Message: current.Request}, Decision{Kind: ReplyDecision, Reply: reply})
}

type acpBinding struct{ cwd, session, model, effort string }

func decideWithACP(ctx context.Context, db *sql.DB, input ReasoningInput, request nativeRequest) (string, error) {
	var b acpBinding
	err := db.QueryRowContext(ctx, "SELECT cwd,session_id,default_model,default_effort FROM manager_chat_acp_session WHERE singleton=1").Scan(&b.cwd, &b.session, &b.model, &b.effort)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	cwd := os.Getenv("PMC_MANAGER_CWD")
	if cwd == "" {
		cwd = os.Getenv("PMC_AGENT_CWD")
	}
	if cwd == "" {
		cwd = b.cwd
	}
	if cwd == "" {
		cwd, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", unavailable("The Manager working directory is unavailable.")
	}
	originSession := ""
	if input.workResult != nil {
		originSession = input.workResult.session
	}
	if input.failureGrant != nil {
		originSession = input.failureGrant.Session
	}
	if originSession != "" && (b.session != originSession || b.cwd != cwd) {
		return "", unavailable("The originating Manager session or working directory has changed.")
	}
	client, cleanup, err := startACP(ctx, cwd, request.System, db, input)
	if err != nil {
		return "", err
	}
	defer cleanup()
	var hello struct {
		ProtocolVersion   int
		AgentCapabilities struct {
			SessionCapabilities struct{ Resume, Close *struct{} }
		}
	}
	err = client.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}, &hello)
	capabilities := hello.AgentCapabilities.SessionCapabilities
	if err != nil || hello.ProtocolVersion != 1 || capabilities.Resume == nil || capabilities.Close == nil {
		return "", unavailable("DSH ACP v1 with session/resume and session/close is required.")
	}
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	var state struct {
		SessionID     string
		ConfigOptions []acpOption
	}
	resuming := b.session != "" && b.cwd == cwd
	if resuming {
		params["sessionId"] = b.session
		if err := client.call("session/resume", params, &state); err != nil {
			return "", unavailable("DSH could not resume the saved Manager session in its original directory.")
		}
	} else {
		if err := client.call("session/new", params, &state); err != nil || state.SessionID == "" {
			return "", unavailable("DSH could not create a Manager session.")
		}
		b = acpBinding{cwd: cwd, session: state.SessionID}
		for _, opt := range state.ConfigOptions {
			switch opt.ID {
			case "model":
				b.model = opt.CurrentValue
			case "reasoning_effort":
				b.effort = opt.CurrentValue
			}
		}
		_, err = db.ExecContext(ctx, `INSERT INTO manager_chat_acp_session VALUES(1,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET cwd=excluded.cwd, session_id=excluded.session_id,default_model=excluded.default_model,default_effort=excluded.default_effort`, cwd, b.session, b.model, b.effort)
		if err != nil {
			return "", err
		}
	}
	client.session = b.session
	if err := client.selectOptions(state.ConfigOptions, b, request, originSession != ""); err != nil {
		return "", err
	}
	prompt := []map[string]string{{"type": "text", "text": request.User}}
	if resuming && input.previousReceipt != nil {
		// Confirmation-only turns can also settle a business operation. Check the
		// native binding of the last prompt at or before that receipt's sequence.
		var same bool
		if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT p.session_id FROM manager_chat_acp_prompts p
        JOIN manager_chat_turns t ON t.id=p.turn_id WHERE t.sequence<=(SELECT sequence FROM manager_chat_turns WHERE id=?)
        ORDER BY t.sequence DESC LIMIT 1),'')=?`, input.previousReceipt.TurnID, b.session).Scan(&same); err != nil {
			return "", err
		}
		if same {
			receipt, err := json.Marshal(input.previousReceipt)
			if err != nil {
				return "", err
			}
			prompt = append(prompt, map[string]string{"type": "text", "text": "\nPMC saved operation receipt (evidence only): " + string(filterPrivateResult(receipt))})
		}
	}
	// Persist before the first write. An EOF (even before any visible output)
	// cannot prove that DSH did not consume the prompt.
	if _, err = db.ExecContext(ctx, "INSERT INTO manager_chat_acp_prompts(turn_id,session_id) VALUES(?,?)", input.TurnID, b.session); err != nil {
		return "", err
	}
	var end struct{ StopReason string }
	if err := client.call("session/prompt", map[string]any{"sessionId": b.session, "prompt": prompt}, &end); err != nil || end.StopReason != "end_turn" {
		return "", errACPUncertain
	}
	answer := client.text.String()
	// The prompt has settled. Closing releases the native handle, not its persisted session.
	_ = client.call("session/close", map[string]string{"sessionId": b.session}, nil)
	return answer, nil
}

type acpChoice struct {
	Value, Name string
	Options     []acpChoice
}

type acpOption struct {
	ID, CurrentValue string
	Options          []acpChoice
}

// ACP model values are opaque. Choose a unique advertised entry, including
// the provider-scoped model IDs used by DSH. Never construct a route from text.
func (option acpOption) resolve(name string) (string, error) {
	matches := map[string]bool{}
	for _, group := range option.Options {
		entries := group.Options
		if entries == nil {
			entries = []acpChoice{group}
		}
		for _, entry := range entries {
			var route []string
			modelID := option.ID == "model" && json.Unmarshal([]byte(entry.Value), &route) == nil && len(route) == 2 && route[1] == name
			if entry.Value == name || entry.Name == name || modelID {
				matches[entry.Value] = true
			}
		}
	}
	if len(matches) == 1 {
		for value := range matches {
			return value, nil
		}
	}
	return "", unavailable("The requested Manager model or effort is unavailable or ambiguous in DSH ACP.")
}

func (c *acpClient) selectOptions(options []acpOption, b acpBinding, r nativeRequest, keepCurrent bool) error {
	for _, setting := range []struct{ id, requested, defaultValue string }{
		{"model", r.Model, b.model}, {"reasoning_effort", r.Effort, b.effort},
	} {
		i := slices.IndexFunc(options, func(opt acpOption) bool { return opt.ID == setting.id })
		if i < 0 {
			if setting.requested != "" {
				return unavailable("DSH does not advertise the requested Manager setting.")
			}
			continue
		}
		option := options[i]
		value := setting.defaultValue
		if setting.requested != "" {
			var err error
			value, err = option.resolve(setting.requested)
			if err != nil {
				return err
			}
		} else if setting.id == "reasoning_effort" && r.Model != "" {
			// Selecting the model in DSH resets the route's previous effort.
			continue
		}
		if keepCurrent {
			if value != option.CurrentValue {
				return unavailable("The originating Manager settings no longer match the resumed session.")
			}
			continue
		}
		resetEffort := setting.id == "model" && r.Model != "" && r.Effort == ""
		if value == option.CurrentValue && !resetEffort {
			continue
		}
		var updated struct{ ConfigOptions []acpOption }
		if err := c.call("session/set_config_option", map[string]string{"sessionId": b.session, "configId": option.ID, "value": value}, &updated); err != nil {
			return unavailable("DSH rejected the Manager model selection.")
		}
		options = updated.ConfigOptions
		if !slices.ContainsFunc(options, func(o acpOption) bool { return o.ID == option.ID && o.CurrentValue == value }) {
			return unavailable("DSH did not confirm the Manager model selection.")
		}
	}
	return nil
}

type acpClient struct {
	input   *json.Encoder
	output  *bufio.Scanner
	id      int
	session string
	text    strings.Builder
}

func startACP(ctx context.Context, cwd, system string, db *sql.DB, input ReasoningInput) (*acpClient, func(), error) {
	dir, err := os.MkdirTemp("", "pmc-manager-acp-")
	if err != nil {
		return nil, nil, err
	}
	remove := func() { _ = os.RemoveAll(dir) }
	plugin := filepath.Join(dir, "policy.mjs")
	config := map[string]string{"instructions": system}
	handler, err := originReplyHandler(ctx, db, input)
	if err != nil {
		slog.WarnContext(ctx, "Manager origin reply unavailable for this turn")
	}
	if handler != nil {
		socket, closeServer, err := serveOriginReply(ctx, dir, handler)
		if err != nil {
			slog.WarnContext(ctx, "Manager origin reply socket unavailable for this turn")
		} else {
			remove = func() {
				closeServer()
				_ = os.RemoveAll(dir)
			}
			config["originSocket"] = socket
			if input.replyWorks != nil {
				config["webReplyRefs"] = "true"
			}
			if input.deferred != nil && hasDeferredStages(ctx, db, input, cwd) {
				config["deferredDue"] = "true"
			}
			if input.projectDrafts && input.Message.DetailWorkID == "" && input.Message.ConfirmTurnID == "" && hasDueDraft(ctx, db) {
				config["draftDue"] = "true"
			}
			config["instructions"] = strings.Replace(system, toolFreeInstructions, "Only the tools offered for this origin turn are available. PMC executes business decisions after the final response.", 1)
		}
	}
	patch, err := json.Marshal([]any{
		map[string]any{"id": "tool-executor-native", "disabled": config["originSocket"] == ""}, map[string]any{"id": "tool-executor-ptc", "disabled": true},
		map[string]any{"insert": []any{map[string]any{"id": "pmc-manager-policy", "name": plugin, "config": config}}},
		map[string]any{"id": "acp", "inject": []string{"acpAppStartup", "pmcManagerPolicy"}},
	})
	if err != nil {
		remove()
		return nil, nil, err
	}
	path := filepath.Join(dir, "manager.json")
	if err = os.WriteFile(plugin, acpPolicy, 0600); err == nil {
		err = os.WriteFile(path, patch, 0600)
	}
	if err != nil {
		remove()
		return nil, nil, err
	}
	binary := harnessPath("PMC_MANAGER_DSH_BIN", harnessPath("PMC_DSH_BIN", "dsh"))
	cmd := exec.CommandContext(ctx, binary, "--profile", "acp", "--patch", path)
	cmd.Dir = cwd
	cmd.Env = conversationEnvironment()
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		remove()
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stdin.Close()
		remove()
		return nil, nil, unavailable("Could not start the DSH ACP executable.")
	}
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 8192), 2<<20)
	return &acpClient{input: json.NewEncoder(stdin), output: scan}, func() { stdin.Close(); _ = cmd.Wait(); remove() }, nil
}

func (c *acpClient) call(method string, params any, dst any) error {
	c.id++
	if err := c.input.Encode(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params}); err != nil {
		return err
	}
	for c.output.Scan() {
		var msg struct {
			JSONRPC       string
			ID            json.RawMessage
			Method        string
			Result, Error json.RawMessage
			Params        struct {
				SessionID string
				Update    struct {
					SessionUpdate string
					Content       json.RawMessage
				}
			}
		}
		if json.Unmarshal(c.output.Bytes(), &msg) != nil || msg.JSONRPC != "2.0" {
			return errors.New("invalid ACP message")
		}
		if msg.Method != "" {
			if len(msg.ID) > 0 { // Never perform agent-initiated filesystem, terminal or permission requests.
				if err := c.input.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32601, "message": "Unsupported client request"}}); err != nil {
					return err
				}
			} else if method == "session/prompt" && msg.Method == "session/update" && msg.Params.SessionID == c.session {
				u := msg.Params.Update
				if u.SessionUpdate == "tool_call" {
					c.text.Reset()
				}
				if u.SessionUpdate == "agent_message_chunk" {
					var content struct{ Type, Text string }
					if err := json.Unmarshal(u.Content, &content); err != nil {
						return err
					}
					if content.Type != "text" {
						continue
					}
					if len(content.Text) > maxConversationOutput-c.text.Len() {
						return errors.New("ACP answer exceeds limit")
					}
					c.text.WriteString(content.Text)
				}
			}
			continue
		}
		var id int
		if json.Unmarshal(msg.ID, &id) != nil || id != c.id || len(msg.Error) > 0 || len(msg.Result) == 0 {
			return errors.New("DSH ACP request failed")
		}
		if dst != nil {
			return json.Unmarshal(msg.Result, dst)
		}
		return nil
	}
	if err := c.output.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
