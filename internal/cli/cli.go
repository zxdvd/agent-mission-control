package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type invocation struct {
	args    []string
	server  string
	machine bool
	help    bool
}

func parseInvocation(args []string) (invocation, *failure) {
	var parsed invocation
	var problem *failure
	for index := 0; index < len(args); index++ {
		token := args[index]
		if token == "--" {
			parsed.args = append(parsed.args, args[index:]...)
			break
		}
		name, value, assigned := splitFlag(token)
		switch {
		case token == "-h" || token == "--help":
			parsed.help = true
		case len(parsed.args) == 0 && token == "help":
			parsed.help = true
		case strings.HasPrefix(token, "--") && name == "json":
			parsed.machine = true
			if assigned {
				enabled, err := strconv.ParseBool(value)
				if err != nil {
					problem = invalid("invalid_arguments", "--json must be true or false")
				} else {
					parsed.machine = enabled
				}
			}
		case strings.HasPrefix(token, "--") && name == "server":
			value, consumed, err := flagValue(name, value, assigned, args[index+1:])
			if err != nil {
				problem = err
			} else if value == "" {
				problem = invalid("invalid_arguments", "--server needs an absolute URL")
			} else {
				parsed.server = value
			}
			index += consumed
		default:
			parsed.args = append(parsed.args, token)
		}
	}
	return parsed, problem
}

func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	call, err := parseInvocation(args)
	if err != nil {
		return reportFailure(stdout, stderr, call.machine, err)
	}
	command, remaining, group := chooseCommand(call.args)
	if call.help || len(call.args) == 0 || group {
		if len(call.args) > 0 && command == nil && !group {
			return reportFailure(stdout, stderr, call.machine, unknownCommand(call.args))
		}
		printHelp(stdout, call, command)
		return 0
	}
	if command == nil {
		return reportFailure(stdout, stderr, call.machine, unknownCommand(call.args))
	}
	parameters, err := command.parse(remaining)
	if err != nil {
		return reportFailure(stdout, stderr, call.machine, err)
	}

	body, exit, err := execute(ctx, call, *command, parameters, stdin)
	if err != nil {
		if err.channelDiagnostic != "" {
			// The tool captures stderr in both human and JSON modes.
			_, _ = fmt.Fprintln(stderr, err.channelDiagnostic)
		}
		return reportFailure(stdout, stderr, call.machine, err)
	}
	if exit == 3 && !call.machine {
		fmt.Fprintln(stderr, "pmc: batch has failed items. Check each item's result.")
	}
	printJSON(stdout, body, call.machine)
	return exit
}

func execute(ctx context.Context, call invocation, command command, parameters arguments, stdin io.Reader) ([]byte, int, *failure) {
	if strings.HasPrefix(command.name, "config ") {
		body, err := runConfig(call, command, parameters)
		return body, 0, err
	}
	req, err := command.prepare(parameters, stdin)
	if err != nil {
		return nil, 2, err
	}
	connection, err := connect(call.server)
	if err != nil {
		return nil, 2, err
	}
	if command.name == "checkpoint" && connection.execution == "" {
		return nil, 2, invalid("execution_context_required", "checkpoint requires a PMC_EXECUTION_CONTEXT issued for the target PMC_SERVER")
	}
	if command.project && req.method == "PATCH" {
		if err := checkProjectUpdate(ctx, connection, &req); err != nil {
			return nil, 1, err
		}
	}
	body, err := connection.request(ctx, req.method, req.path, req.query, req.body)
	if err != nil {
		return nil, 1, err
	}
	if command.project && command.name == "project get" {
		if _, err := projectRevision(body); err != nil {
			return nil, 1, err
		}
	}
	if req.bulk {
		exit, err := bulkExit(body)
		return body, exit, err
	}
	return body, 0, nil
}

func runConfig(call invocation, command command, parameters arguments) ([]byte, *failure) {
	var address string
	if command.name == "config get" {
		if len(parameters.positional) != 1 || parameters.positional[0] != "server" {
			return nil, invalid("invalid_arguments", "usage: pmc config get server")
		}
		connection, err := connect(call.server)
		if err != nil {
			return nil, err
		}
		address = connection.base
	} else {
		if len(parameters.positional) != 2 || parameters.positional[0] != "server" {
			return nil, invalid("invalid_arguments", "usage: pmc config set server URL")
		}
		normalized, err := normalizeServer(parameters.positional[1])
		if err != nil {
			return nil, invalid("invalid_server", err.Error())
		}
		if err := writeLocalConfig(normalized); err != nil {
			return nil, failed("config_write_failed", err.Error())
		}
		address = normalized
	}
	body, _ := json.Marshal(localConfig{Server: address})
	return body, nil
}

func unknownCommand(args []string) *failure {
	return invalid("unknown_command", fmt.Sprintf("unknown command %q. Run pmc --help for available commands", args[0]))
}

func reportFailure(stdout, stderr io.Writer, machine bool, err *failure) int {
	if machine {
		body := err.body
		if len(body) == 0 {
			body, _ = json.Marshal(struct {
				Error *failure `json:"error"`
			}{Error: err})
		}
		printJSON(stdout, body, true)
	} else {
		fmt.Fprintf(stderr, "pmc: %s (%s)\n", err.Message, err.Code)
	}
	return err.exit
}

func printJSON(out io.Writer, body []byte, compact bool) {
	var buffer bytes.Buffer
	if compact {
		_ = json.Compact(&buffer, body)
	} else {
		_ = json.Indent(&buffer, body, "", "  ")
	}
	buffer.WriteByte('\n')
	_, _ = buffer.WriteTo(out)
}

var commands = [][]command{coreCommands, ledgerCommands, executionCommands, missionCommands, settingsCommands}

var coreCommands = []command{
	{name: "health", description: "Check whether PMC can reach its database.", method: "GET", path: "/healthz"},
	{name: "doctor", description: "Check the server, database, observer and runtime.", method: "GET", path: "/doctor"},
	{name: "overview counts", description: "Read open work and attention counts, plus delivery counts and coverage.", method: "GET", path: "/navigation/counts"},
	{name: "overview proactive-review", description: "Read suggestions for explicitly awaited GitLab merges.", method: "GET", path: "/overview/proactive-review"},
	{name: "overview desk", description: "Read open work by operational state, current focus, and Manager status.", method: "GET", path: "/overview/desk",
		options: []option{filter("state", "current, all, running, waiting, queued, reconcile, other or no_followup"), filter("limit", "Maximum work items to return"),
			filter("offset", "Continue from the previous next_offset"), filter("focus-offset", "Page through committed entries in active weekly plans")}},
	{name: "overview", description: "Summarize active responsibility and recent facts. Use pmc overview desk for work by operational state.",
		method: "GET", path: "/overview", options: []option{filter("limit", "Maximum items per overview section")}},
	{name: "context", description: "Read current context for this execution or for a selected object.", method: "GET", path: "/context",
		options: []option{keyedFilter("work", "work_id", "Work item ID"), keyedFilter("mission", "mission_id", "Mission ID"),
			filter("limit", "Maximum items per preview. Captured execution inputs are shown in full"),
			filter("cursor", "Continue from later_pending_next_cursor for this execution")}},
	{name: "search", description: "Search across PMC objects.", method: "GET", path: "/search",
		options: page("cursor", filter("q", "Text query"), filter("kind", "Object kind")), example: "pmc search --q 'release' --kind artifact --limit 10 --json"},
	{name: "activity", description: "Read recent or incremental activity.", method: "GET", path: "/activity",
		options: page("cursor", filter("kind", "Activity kind"), filter("category", "all, feed, results, external, operations or planning"),
			filter("order", "Use desc to start with the newest activity"), filter("actor", "Actor"), filter("object-id", "Object ID"),
			keyedFilter("after-id", "cursor", "Read after an activity ID"), filter("since", "Duration or RFC3339 time")),
		example: "pmc activity --since 24h --json"},
	{name: "config get", description: "Show the effective server address.", args: "server"},
	{name: "config set", description: "Store an address in the local PMC client configuration.", args: "server URL", example: "pmc config set server http://127.0.0.1:8080"},
}

func chooseCommand(args []string) (*command, []string, bool) {
	if len(args) == 0 {
		return nil, nil, false
	}
	var group bool
	for _, commands := range commands {
		for index := range commands {
			command := &commands[index]
			parts := strings.Fields(command.name)
			if len(args) < len(parts) && strings.HasPrefix(command.name, strings.Join(args, " ")+" ") {
				group = true
			}
			if len(args) >= len(parts) && strings.Join(args[:len(parts)], " ") == command.name {
				return command, args[len(parts):], false
			}
		}
	}
	return nil, nil, group
}

func printHelp(stdout io.Writer, call invocation, selected *command) {
	var help strings.Builder
	if selected == nil {
		prefix := strings.Join(call.args, " ")
		if prefix == "" {
			fmt.Fprintln(&help, "Personal Mission Control HTTP client")
			fmt.Fprintln(&help, "\nUsage: pmc [--server URL] [--json] <command> [flags]")
		} else {
			fmt.Fprintf(&help, "Usage: pmc %s <command> [flags]\n", prefix)
			prefix += " "
		}
		fmt.Fprintln(&help, "\nCommands:")
		shown := make(map[string]bool)
		for _, commands := range commands {
			for _, command := range commands {
				name, found := strings.CutPrefix(command.name, prefix)
				if !found {
					continue
				}
				first, _, group := strings.Cut(name, " ")
				if shown[first] {
					continue
				}
				shown[first] = true
				if group {
					fmt.Fprintf(&help, "  %-16s Run pmc %s%s --help for commands\n", first, prefix, first)
				} else {
					fmt.Fprintf(&help, "  %-16s %s\n", name, command.description)
				}
			}
		}
	} else {
		fmt.Fprintf(&help, "%s\n\nUsage: pmc %s", selected.description, selected.name)
		for _, argument := range strings.Fields(selected.args) {
			if name, optional := strings.CutSuffix(argument, "?"); optional {
				fmt.Fprintf(&help, " [%s]", name)
			} else {
				fmt.Fprintf(&help, " <%s>", argument)
			}
		}
		fmt.Fprintln(&help, " [flags]")
		if len(selected.options) > 0 || selected.acceptsInput() {
			fmt.Fprintln(&help, "\nOptions:")
		}
		for _, opt := range selected.options {
			name := "--" + opt.name
			if opt.kind == "list" {
				name += " VALUE (repeatable)"
			} else if opt.booleanOption() {
				name += "[=false]"
			} else {
				name += " VALUE"
			}
			fmt.Fprintf(&help, "  %-35s %s\n", name, opt.description)
		}
		if selected.acceptsInput() {
			fmt.Fprintln(&help, "  --input FILE|-                      Read JSON from a file or stdin")
		}
		if selected.bulk != "" {
			fmt.Fprintln(&help, "  A JSON array submits a batch with per-item results. Exit 3 means one or more items failed.")
		}
		if selected.wrapArray != "" {
			fmt.Fprintln(&help, "  A JSON array submits one atomic decision batch.")
		}
		if selected.example != "" {
			fmt.Fprintf(&help, "\nExample:\n  %s\n", selected.example)
		}
	}
	fmt.Fprintln(&help, "\nGlobal options:")
	fmt.Fprintln(&help, "  --server URL    Override PMC_SERVER and the local address")
	fmt.Fprintln(&help, "  --json          Write one compact JSON document to stdout")
	fmt.Fprintln(&help, "  -h, --help      Show help for the command")
	if selected == nil && len(call.args) == 0 {
		fmt.Fprintf(&help, "\nDefault address: %s\n", defaultServer)
		if path, err := configPath(); err == nil {
			fmt.Fprintf(&help, "Local config: %s\n", path)
		}
		fmt.Fprintln(&help, "PMC_API_TOKEN supplies the authorization token.")
		fmt.Fprintln(&help, "Exit codes: 0 success, 1 request failed, 2 invalid invocation, 3 batch items failed.")
	}
	if call.machine {
		body, _ := json.Marshal(map[string]string{"help": help.String()})
		printJSON(stdout, body, true)
		return
	}
	_, _ = io.WriteString(stdout, help.String())
}
