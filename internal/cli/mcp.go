package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/node"
)

// The MCP server: `dblaunch mcp` speaks the Model Context Protocol over
// stdio (JSON-RPC 2.0, one message per line), so an agent can plan,
// deploy, verify, run commands on and destroy environments. Every tool
// runs the same code as the CLI, with --json, and returns its output and
// exit code; a failed deploy or check is an error result with the
// structured events that explain it.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var (
	strProp  = map[string]any{"type": "string"}
	boolProp = map[string]any{"type": "boolean"}
	argsProp = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "deploy arguments, exactly as on the command line, for example [\"ps:8.4\", \"node1\", \"ps:8.4,master=node0\"]"}
	nsProp   = map[string]any{"type": "string", "description": "namespace; empty for the default one"}
	mcpTools = []mcpTool{
		{Name: "plan", Description: "Show what a deploy would create (nodes, OS, resolved versions, vendor images of image nodes) without creating anything. Use it to check arguments first.",
			InputSchema: obj(map[string]any{"args": argsProp, "namespace": nsProp, "fast": boolProp}, "args")},
		{Name: "deploy", Description: "Deploy an environment with anydbver's syntax. Replaces the namespace's environment unless keep is true. Returns the step events and the result; a failed deploy returns the failing step's output.",
			InputSchema: obj(map[string]any{"args": argsProp, "namespace": nsProp, "fast": boolProp, "keep": boolProp}, "args")},
		{Name: "verify", Description: "Prove a deployed environment works: replication, backups, monitoring, proxies. Returns every check and its result.",
			InputSchema: obj(map[string]any{"namespace": nsProp})},
		{Name: "info", Description: "Show a deployed environment: each node's address, and each service's port, user, password and client command. Kubernetes operator passwords are read from the cluster.",
			InputSchema: obj(map[string]any{"namespace": nsProp})},
		{Name: "exec", Description: "Run a shell script as root on a node (bash -eo pipefail). Database clients log in without passwords (mysql, psql, mongosh).",
			InputSchema: obj(map[string]any{"namespace": nsProp, "node": map[string]any{"type": "string", "description": "node0, node1, ..."}, "script": strProp}, "node", "script")},
		{Name: "list", Description: "List the environments and their nodes.", InputSchema: obj(map[string]any{})},
		{Name: "destroy", Description: "Remove a namespace's environment.", InputSchema: obj(map[string]any{"namespace": nsProp})},
		{Name: "versions", Description: "List the versions a keyword can deploy on an OS.",
			InputSchema: obj(map[string]any{"keyword": strProp, "os": strProp, "latest": boolProp}, "keyword")},
		{Name: "keywords", Description: "List every keyword, or the options and defaults of one keyword.",
			InputSchema: obj(map[string]any{"keyword": strProp})},
	}
)

func mcpCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Serve the Model Context Protocol on stdio, for agents",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return serveMCP(cmd.Context(), os.Stdin, g.stdout)
		},
	}
}

func serveMCP(ctx context.Context, in io.Reader, out io.Writer) error {
	var mu sync.Mutex
	send := func(r rpcResponse) {
		r.JSONRPC = "2.0"
		b, _ := json.Marshal(r)
		mu.Lock()
		defer mu.Unlock()
		out.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			send(rpcResponse{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if len(req.ID) == 0 {
			continue // a notification
		}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}
			send(rpcResponse{ID: req.ID, Result: map[string]any{
				"protocolVersion": p.ProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "dblaunch", "version": Version},
				"instructions": "dblaunch deploys throwaway database environments with anydbver's syntax. " +
					"Call plan first, then deploy, then verify. Use exec to run SQL or shell commands on nodes. " +
					"Use one namespace per task and destroy it when done.",
			}})
		case "ping":
			send(rpcResponse{ID: req.ID, Result: map[string]any{}})
		case "tools/list":
			send(rpcResponse{ID: req.ID, Result: map[string]any{"tools": mcpTools}})
		case "tools/call":
			wg.Add(1)
			go func(req rpcRequest) {
				defer wg.Done()
				send(rpcResponse{ID: req.ID, Result: callTool(ctx, req.Params)})
			}(req)
		default:
			send(rpcResponse{ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}})
		}
	}
	wg.Wait()
	return sc.Err()
}

type toolArgs struct {
	Args      []string `json:"args"`
	Namespace string   `json:"namespace"`
	Fast      bool     `json:"fast"`
	Keep      bool     `json:"keep"`
	Node      string   `json:"node"`
	Script    string   `json:"script"`
	Keyword   string   `json:"keyword"`
	OS        string   `json:"os"`
	Latest    bool     `json:"latest"`
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}

func callTool(ctx context.Context, raw json.RawMessage) map[string]any {
	var p struct {
		Name      string   `json:"name"`
		Arguments toolArgs `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return toolResult("bad arguments: "+err.Error(), true)
	}
	a := p.Arguments
	base := []string{"--json"}
	if a.Namespace != "" {
		base = append(base, "-n", a.Namespace)
	}
	var argv []string
	switch p.Name {
	case "plan", "deploy":
		argv = append(append(base, p.Name), a.Args...)
		if a.Fast {
			argv = append(argv, "--fast")
		}
		if a.Keep && p.Name == "deploy" {
			argv = append(argv, "--keep")
		}
	case "verify", "destroy", "info":
		argv = append(base, p.Name)
	case "list":
		argv = []string{"--json", "list", "--all-namespaces"}
	case "versions":
		argv = []string{"--json", "versions", a.Keyword}
		if a.OS != "" {
			argv = append(argv, "--os", a.OS)
		}
		if a.Latest {
			argv = append(argv, "--latest")
		}
	case "keywords":
		k := a.Keyword
		if k == "" {
			k = "keywords"
		}
		argv = []string{"--json", "deploy", "help", k}
	case "exec":
		idx, ok := dsl.NodeIndex(a.Node)
		if !ok {
			return toolResult(fmt.Sprintf("%q is not a node name", a.Node), true)
		}
		g := &globals{namespace: a.Namespace}
		// The profile sets PGUSER, PBM_MONGODB_URI and PATH, as in a login
		// shell, so the clients the description promises work.
		script := "if [ -f /etc/profile ]; then . /etc/profile >/dev/null 2>&1 || true; fi\n" +
			"if [ -f ~/.bash_profile ]; then . ~/.bash_profile >/dev/null 2>&1 || true; fi\n" + a.Script
		out, err := node.Exec(ctx, g.scope().Container(dsl.NodeName(idx)), script)
		if err != nil {
			return toolResult(strings.TrimSpace(out+"\n"+err.Error()), true)
		}
		return toolResult(out, false)
	default:
		return toolResult("unknown tool "+p.Name, true)
	}
	var stdout, stderr bytes.Buffer
	code := Main(argv, &stdout, &stderr)
	text := stdout.String()
	if s := strings.TrimSpace(stderr.String()); s != "" {
		text += "\n" + s
	}
	if code != 0 {
		text += fmt.Sprintf("\nexit code %d", code)
	}
	return toolResult(strings.TrimSpace(text), code != 0)
}
