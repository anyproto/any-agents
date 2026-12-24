package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// MCPServer implements the 6-tool stdio JSON-RPC 2.0 MCP server defined in 01-core-design.md §8:
// `context`, `search`, `read`, `record`, `collab`, `ask`.
//
// CRITICAL [CC2] RULE:
// MCP startup environment variables (CLAUDE_CODE_SESSION_ID, CODEX_THREAD_ID,
// ANTIGRAVITY_CONVERSATION_ID) are EXPLICITLY IGNORED as caller proof!
// Only independent per-call host proof (HostProofFn) can mark a call tracked.
type MCPServer struct {
	Client      *Client
	State       *State
	Cwd         string
	HostProofFn func(params map[string]any) *CallerProof // nil in default stdio MCP -> all calls untracked!
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      any           `json:"id"`
	Result  any           `json:"result,omitempty"`
	Error   *jsonRPCError `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpToolSchemas defines the exact 6 operations from 01-core-design.md §8.
func mcpToolSchemas() []map[string]any {
	return []map[string]any{
		{
			"name":        "context",
			"description": "Return a cache-stable digest of current Decisions and Learnings, open work, and any withdrawal notices.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope":   map[string]any{"type": "string", "enum": []string{"private", "project", "all"}},
					"space":   map[string]any{"type": "string"},
					"session": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "search",
			"description": "Search permitted spaces for missing project rules before guessing. If context is incomplete, query the specific requirement, then read the returned revision and check applicability. Results include kind, stored status, applicability and references.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":   map[string]any{"type": "string"},
					"scope":   map[string]any{"type": "string"},
					"space":   map[string]any{"type": "string"},
					"kinds":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"limit":   map[string]any{"type": "integer"},
					"session": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "read",
			"description": "Read a record by reference, returning properties, applicability, outline, and bounded body.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"ref"},
				"properties": map[string]any{
					"ref":        map[string]any{"type": "string"},
					"section":    map[string]any{"type": "string"},
					"max_tokens": map[string]any{"type": "integer"},
					"session":    map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "record",
			"description": "Create or update a Decision, Learning, Session note, Task, Doc, or custom bundle record with destination & audience validation (D4/D5/D6).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"kind"},
				"properties": map[string]any{
					"kind":    map[string]any{"type": "string"},
					"title":   map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string"},
					"body":    map[string]any{"type": "string"},
					"scope":   map[string]any{"type": "string", "enum": []string{"private", "project"}},
					"space":   map[string]any{"type": "string"},
					"key":     map[string]any{"type": "string"},
					"ref":     map[string]any{"type": "string"},
					"fields":  map[string]any{"type": "object"},
					"session": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "collab",
			"description": "Manage agent collaboration threads (open, list, show, join, say, wait, done, cancel, reopen).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action":    map[string]any{"type": "string", "enum": []string{"open", "list", "show", "join", "say", "wait", "done", "cancel", "reopen"}},
					"ref":       map[string]any{"type": "string"},
					"text":      map[string]any{"type": "string"},
					"to":        map[string]any{"type": "string"},
					"space":     map[string]any{"type": "string"},
					"done_when": map[string]any{"type": "string"},
					"met":       map[string]any{"type": "string"},
					"user":            map[string]any{"type": "string"},
					"timeout_seconds": map[string]any{"type": "integer"},
					"session":         map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "ask",
			"description": "Ask Bao for a cited brief (snapshot by default, or current verified guidance; returns no answer if no approved brief space/responder exists).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"question"},
				"properties": map[string]any{
					"question": map[string]any{"type": "string"},
					"sources":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"use":      map[string]any{"type": "string", "enum": []string{"snapshot", "current"}},
					"session":  map[string]any{"type": "string"},
				},
			},
		},
	}
}

func cmdMCP(args []string) {
	c := NewClient()
	st := mustSetup(c)
	cwd, _ := os.Getwd()
	srv := &MCPServer{
		Client: c,
		State:  st,
		Cwd:    cwd,
	}
	if err := srv.ServeStdio(os.Stdin, os.Stdout); err != nil {
		fatal(err)
	}
}

// ServeStdio reads newline-delimited JSON-RPC 2.0 messages from r and writes replies to w.
func (s *MCPServer) ServeStdio(r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		respBytes, hasReply := s.HandleMessage([]byte(line))
		if !hasReply {
			continue
		}
		if _, err := w.Write(append(respBytes, '\n')); err != nil {
			return err
		}
	}
	_ = enc
	return sc.Err()
}

// HandleMessage processes one JSON-RPC 2.0 request and returns (responseJSON, shouldReply).
func (s *MCPServer) HandleMessage(raw []byte) ([]byte, bool) {
	var req jsonRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		b, _ := json.Marshal(jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return b, true
	}

	// Notifications have no id and expect no response.
	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		return nil, false
	}

	resp := jsonRPCResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "any-connect",
				"version": version,
			},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{
			"tools": mcpToolSchemas(),
		}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta,omitempty"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			resp.Error = &jsonRPCError{Code: -32602, Message: "invalid params: " + err.Error()}
			break
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		text, isErr := s.callTool(params.Name, params.Arguments, params.Meta)
		resp.Result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}
	default:
		resp.Error = &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method}
	}

	b, _ := json.Marshal(resp)
	return b, true
}

func (s *MCPServer) callTool(name string, args map[string]any, meta map[string]any) (string, bool) {
	strArg := func(k string) string {
		v, _ := args[k].(string)
		return v
	}
	intArg := func(k string) int {
		switch v := args[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		}
		return 0
	}

	// CRITICAL [CC2]: Ignore MCP startup env vars as caller proof!
	// Only an explicit independent HostProofFn provides proof.
	var proof *CallerProof
	if s.HostProofFn != nil {
		proof = s.HostProofFn(meta)
	}
	caller, err := ValidateCaller(s.Client, strArg("session"), proof)
	if err != nil {
		return "error: " + err.Error(), true
	}

	cwd := s.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	switch name {
	case "context":
		res, err := ConnectContext(s.Client, s.State, caller, ContextArgs{
			Scope:   strArg("scope"),
			Space:   strArg("space"),
			Cwd:     cwd,
			Session: strArg("session"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		return res.Text, false

	case "search":
		res, err := ConnectSearch(s.Client, s.State, caller, SearchArgs{
			Query:   strArg("query"),
			Scope:   strArg("scope"),
			Space:   strArg("space"),
			Cwd:     cwd,
			Kinds:   toStringList(args["kinds"]),
			Limit:   intArg("limit"),
			Session: strArg("session"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		return res.Text, false

	case "read":
		res, err := ConnectRead(s.Client, s.State, caller, ReadArgs{
			Ref:       strArg("ref"),
			Section:   strArg("section"),
			MaxTokens: intArg("max_tokens"),
			Session:   strArg("session"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		return res.Text, false

	case "record":
		fields, _ := args["fields"].(map[string]any)
		res, err := ConnectRecord(s.Client, s.State, caller, RecordArgs{
			Kind:    strArg("kind"),
			Title:   strArg("title"),
			Summary: strArg("summary"),
			Body:    strArg("body"),
			Scope:   strArg("scope"),
			Space:   strArg("space"),
			Key:     strArg("key"),
			Ref:     strArg("ref"),
			Cwd:     cwd,
			Fields:  fields,
			Session: strArg("session"),
			Actor:   pureengine.ActorAgent,
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		prefix := ""
		if res.Untracked {
			prefix = "Untracked · recheck before use\n"
		}
		return fmt.Sprintf("%s%s\nref: %s\nstatus: %s", prefix, res.Receipt, res.Ref, res.Status), false

	case "collab":
		timeoutSec := 0
		if rawTO, ok := args["timeout_seconds"].(float64); ok {
			timeoutSec = int(rawTO)
		}
		out, err := ConnectCollab(s.Client, s.State, caller, CollabArgs{
			Action:         strArg("action"),
			Ref:            strArg("ref"),
			Text:           strArg("text"),
			To:             strArg("to"),
			Space:          strArg("space"),
			DoneWhen:       strArg("done_when"),
			Met:            strArg("met"),
			User:           strArg("user"),
			TimeoutSeconds: timeoutSec,
			Session:        strArg("session"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		if !caller.Tracked {
			out = "Untracked · recheck before use\n" + out
		}
		return out, false

	case "ask":
		res, err := ConnectAsk(s.Client, s.State, caller, AskArgs{
			Question: strArg("question"),
			Sources:  toStringList(args["sources"]),
			Use:      strArg("use"),
			Session:  strArg("session"),
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		if res.Untracked {
			return "Untracked · recheck before use\n" + res.Answer, false
		}
		return res.Answer, false

	default:
		return fmt.Sprintf("error: unknown tool %q", name), true
	}
}
