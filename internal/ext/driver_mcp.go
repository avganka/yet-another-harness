package ext

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

type rpcRequest struct {
	Version string `json:"jsonrpc"`
	ID      int    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code int `json:"code"`
}

type rpcResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type rpcMessage struct {
	rpcResponse
	Method string `json:"method"`
}

type rpcPingReply struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  map[string]any  `json:"result"`
}

type mcpSession struct {
	send       func(rpcRequest) (rpcResponse, error)
	setVersion func(string)
	close      func()
	id         int
}

func (m *mcpSession) request(method string, params, result any) error {
	m.id++
	response, err := m.send(rpcRequest{"2.0", m.id, method, params})
	if err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("MCP %s failed (JSON-RPC code %d)", method, response.Error.Code)
	}
	if len(response.Result) == 0 || bytes.Equal(response.Result, []byte("null")) || json.Unmarshal(response.Result, result) != nil {
		return fmt.Errorf("invalid MCP %s result", method)
	}
	return nil
}

func (s *Service) startMCP(ctx context.Context, c Connector, secrets map[string]string, trusted *trustedRun) (*mcpSession, error) {
	var m *mcpSession
	var err error
	switch c.Transport {
	case "http", "sse":
		m, err = startHTTPMCP(ctx, c, secrets)
	default:
		m, err = startStdioMCP(ctx, s.Root, c, secrets, trusted)
	}
	if err != nil {
		return nil, err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := m.request("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "agent-flow", "version": "2"},
	}, &init); err != nil {
		m.close()
		return nil, err
	}
	switch init.ProtocolVersion {
	case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		m.setVersion(init.ProtocolVersion)
	default:
		m.close()
		return nil, errors.New("unsupported MCP protocol version")
	}
	if _, err := m.send(rpcRequest{Version: "2.0", Method: "notifications/initialized"}); err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

func startStdioMCP(parent context.Context, root string, c Connector, secrets map[string]string, trusted *trustedRun) (*mcpSession, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd, err := isolatedCommand(ctx, root, c.Command, secrets, trusted)
	if err != nil {
		cancel()
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		cancel()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		cancel()
		return nil, errors.New("failed to start MCP server")
	}
	// A blocked read must be released even if a descendant retains the pipe.
	var closePipesOnce sync.Once
	closePipes := func() {
		closePipesOnce.Do(func() {
			_ = stdin.Close()
			_ = stdout.Close()
		})
	}
	afterDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		closePipes()
	})
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), maxResponse)
	encoder := json.NewEncoder(stdin)
	replyPing := func(pingID json.RawMessage) error {
		if err := encoder.Encode(rpcPingReply{Version: "2.0", ID: pingID, Result: map[string]any{}}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("cannot write ping reply to MCP server")
		}
		return nil
	}
	return &mcpSession{
		setVersion: func(string) {},
		close: func() {
			stopped := stop()
			closePipes()
			cancel()
			if !stopped {
				<-afterDone
			}
			_ = cmd.Wait()
		},
		send: func(request rpcRequest) (rpcResponse, error) {
			if err := encoder.Encode(request); err != nil {
				if ctx.Err() != nil {
					return rpcResponse{}, ctx.Err()
				}
				return rpcResponse{}, errors.New("cannot write to MCP server")
			}
			if request.ID == 0 {
				return rpcResponse{}, nil
			}
			for scanner.Scan() {
				response, matched, err := handleRPCMessages(scanner.Bytes(), request.ID, replyPing)
				if matched || err != nil {
					return response, err
				}
			}
			if ctx.Err() != nil {
				return rpcResponse{}, ctx.Err()
			}
			return rpcResponse{}, errors.New("MCP server closed stdout or exceeded response limit")
		},
	}, nil
}

func parseRPCMessages(data []byte) ([]rpcMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("invalid MCP JSON-RPC response")
	}
	var messages []rpcMessage
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &messages); err != nil || len(messages) == 0 {
			return nil, errors.New("invalid MCP JSON-RPC response")
		}
	} else {
		var single rpcMessage
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, errors.New("invalid MCP JSON-RPC response")
		}
		messages = []rpcMessage{single}
	}
	for _, msg := range messages {
		if msg.Version != "2.0" {
			return nil, errors.New("invalid MCP JSON-RPC response")
		}
	}
	return messages, nil
}

func handleRPCMessages(data []byte, id int, replyPing func(json.RawMessage) error) (rpcResponse, bool, error) {
	messages, err := parseRPCMessages(data)
	if err != nil {
		return rpcResponse{}, false, err
	}
	wantID := fmt.Sprint(id)
	var matched rpcResponse
	var found bool
	for _, msg := range messages {
		if msg.Method == "ping" && len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null")) {
			if replyPing != nil {
				if err := replyPing(msg.ID); err != nil {
					return rpcResponse{}, false, err
				}
			}
			continue
		}
		if msg.Method == "" && string(msg.ID) == wantID {
			matched = msg.rpcResponse
			found = true
		}
	}
	return matched, found, nil
}

type eventReader struct{ scanner *bufio.Scanner }

func newEventReader(r io.Reader) *eventReader {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), maxResponse)
	return &eventReader{scanner: s}
}

func (r *eventReader) next() (string, []byte, error) {
	var event string
	var data bytes.Buffer
	for r.scanner.Scan() {
		line := r.scanner.Text()
		if line == "" {
			if data.Len() > 0 {
				return event, bytes.TrimSuffix(data.Bytes(), []byte("\n")), nil
			}
			event = ""
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			if len(value) >= maxResponse-data.Len() {
				return "", nil, errors.New("MCP SSE event exceeds response limit")
			}
			data.WriteString(value)
			data.WriteByte('\n')
		}
	}
	if err := r.scanner.Err(); err != nil {
		return "", nil, err
	}
	return "", nil, io.EOF
}

func eventReply(ctx context.Context, events *eventReader, id int, replyPing func(json.RawMessage) error) (rpcResponse, error) {
	for {
		kind, data, err := events.next()
		if err != nil {
			if ctx.Err() != nil {
				return rpcResponse{}, ctx.Err()
			}
			return rpcResponse{}, errors.New("MCP event stream ended before the response")
		}
		if kind != "" && kind != "message" {
			continue
		}
		reply, matched, err := handleRPCMessages(data, id, replyPing)
		if matched || err != nil {
			return reply, err
		}
	}
}

func startHTTPMCP(ctx context.Context, c Connector, secrets map[string]string) (*mcpSession, error) {
	target, _ := url.Parse(c.BaseURL)
	client := networkClient()
	var stream io.ReadCloser
	var events *eventReader
	var sessionID, version string
	closeSession := func() {
		if stream != nil {
			stream.Close()
		}
		if sessionID != "" && ctx.Err() == nil && c.Transport == "http" {
			shutdown, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			if req, err := httpRequest(shutdown, c, secrets, http.MethodDelete, target, nil); err == nil {
				req.Header.Set("Mcp-Session-Id", sessionID)
				req.Header.Set("MCP-Protocol-Version", version)
				if reply, err := client.Do(req); err == nil {
					reply.Body.Close()
				}
			}
		}
		client.CloseIdleConnections()
	}
	if c.Transport == "sse" {
		req, err := httpRequest(ctx, c, secrets, http.MethodGet, target, nil)
		if err != nil {
			closeSession()
			return nil, err
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := client.Do(req)
		if err != nil {
			closeSession()
			return nil, errors.New("MCP SSE connection failed")
		}
		stream = resp.Body
		if resp.StatusCode != http.StatusOK {
			closeSession()
			return nil, statusError(resp.StatusCode)
		}
		events = newEventReader(stream)
		for {
			kind, data, err := events.next()
			if err != nil {
				closeSession()
				return nil, errors.New("MCP SSE endpoint event missing")
			}
			if kind != "endpoint" {
				continue
			}
			endpoint, err := target.Parse(string(data))
			if err != nil || !sameOrigin(target, endpoint) {
				closeSession()
				return nil, errors.New("FORBIDDEN: MCP SSE endpoint changed origin")
			}
			target = endpoint
			break
		}
	}
	applyMCPHeaders := func(req *http.Request) {
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		if version != "" {
			req.Header.Set("MCP-Protocol-Version", version)
		}
	}
	replyPing := func(pingID json.RawMessage) error {
		payload, err := json.Marshal(rpcPingReply{Version: "2.0", ID: pingID, Result: map[string]any{}})
		if err != nil {
			return err
		}
		req, err := httpRequest(ctx, c, secrets, http.MethodPost, target, payload)
		if err != nil {
			return err
		}
		applyMCPHeaders(req)
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("MCP ping reply failed")
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return statusError(resp.StatusCode)
		}
		return nil
	}
	return &mcpSession{
		close:      closeSession,
		setVersion: func(v string) { version = v },
		send: func(request rpcRequest) (rpcResponse, error) {
			data, err := json.Marshal(request)
			if err != nil {
				return rpcResponse{}, err
			}
			req, err := httpRequest(ctx, c, secrets, http.MethodPost, target, data)
			if err != nil {
				return rpcResponse{}, err
			}
			applyMCPHeaders(req)
			resp, err := client.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return rpcResponse{}, ctx.Err()
				}
				return rpcResponse{}, errors.New("MCP HTTP request failed")
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return rpcResponse{}, statusError(resp.StatusCode)
			}
			if request.Method == "initialize" {
				sessionID = resp.Header.Get("Mcp-Session-Id")
			}
			if request.ID == 0 {
				return rpcResponse{}, nil
			}
			if events != nil {
				return eventReply(ctx, events, request.ID, replyPing)
			}
			if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				return eventReply(ctx, newEventReader(resp.Body), request.ID, replyPing)
			}
			data, err = readLimited(resp.Body)
			if err != nil {
				return rpcResponse{}, errors.New("failed to read MCP HTTP response")
			}
			reply, matched, err := handleRPCMessages(data, request.ID, replyPing)
			if err == nil && !matched {
				err = errors.New("unexpected MCP response ID")
			}
			return reply, err
		},
	}, nil
}

func (s *Service) callMCP(ctx context.Context, c Connector, secrets map[string]string, trusted *trustedRun, action string, args json.RawMessage) ([]byte, error) {
	m, err := s.startMCP(ctx, c, secrets, trusted)
	if err != nil {
		return nil, err
	}
	defer m.close()
	var result json.RawMessage
	if err := m.request("tools/call", map[string]any{"name": action, "arguments": args}, &result); err != nil {
		return nil, err
	}
	var state struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(result, &state) == nil && state.IsError {
		var texts []string
		for _, item := range state.Content {
			if item.Text != "" {
				texts = append(texts, item.Text)
			}
		}
		if stdErr := classifyStandardError(texts...); stdErr != nil {
			return nil, stdErr
		}
		if len(texts) > 0 {
			return nil, fmt.Errorf("MCP tool reported failure: %s", Compact(strings.Join(texts, "; "), 200))
		}
		return nil, errors.New("MCP tool reported failure")
	}
	return result, nil
}

const mcpToolsTTL = 5 * time.Minute

func (s *Service) mcpTools(ctx context.Context, c Connector, secrets map[string]string, trusted *trustedRun, useCache bool) ([]Tool, error) {
	fingerprint, err := c.fingerprint(s.Root)
	if err != nil {
		return nil, err
	}
	cacheKey, err := json.Marshal([]any{s.Root, c.Name, fingerprint, secrets})
	if err != nil {
		return nil, err
	}
	cacheDir := filepath.Join(s.Home, "mcp-tools")
	cachePath := filepath.Join(cacheDir, fmt.Sprintf("%x.json", sha256.Sum256(cacheKey)))
	var tools []Tool
	if useCache {
		if f, err := readPrivate(cachePath); err == nil {
			defer f.Close()
			if st, err := f.Stat(); err == nil && time.Since(st.ModTime()) >= 0 && time.Since(st.ModTime()) < mcpToolsTTL {
				if data, err := readLimited(f); err == nil && json.Unmarshal(data, &tools) == nil {
					return tools, nil
				}
			}
		}
		tools = nil
	}
	m, err := s.startMCP(ctx, c, secrets, trusted)
	if err != nil {
		return nil, err
	}
	defer m.close()
	for cursor, page, total := "", 0, 0; ; page++ {
		if page >= 100 {
			return nil, errors.New("MCP tools/list exceeded page limit")
		}
		var result struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		params := make(map[string]string)
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := m.request("tools/list", params, &result); err != nil {
			return nil, err
		}
		if result.Tools == nil {
			return nil, errors.New("MCP tools/list omitted tools")
		}
		rep := secretReplacer(redactions(c, secrets))
		for _, tool := range result.Tools {
			total += len(tool.Name) + len(tool.Description) + len(tool.InputSchema) + 32
			if total > maxResponse {
				return nil, errors.New("MCP tool catalog exceeds response limit")
			}
			if !c.allows(tool.Name) || redactWithReplacer(tool.Name, rep) != tool.Name {
				continue
			}
			tool.Description = redactWithReplacer(tool.Description, rep)
			if len(tool.InputSchema) != 0 {
				var err error
				tool.InputSchema, err = redactSchemaWithReplacer(tool.InputSchema, rep)
				if err != nil {
					return nil, err
				}
			}
			tools = append(tools, tool)
		}
		cursor = result.NextCursor
		if cursor == "" {
			break
		}
	}
	if data, err := json.Marshal(tools); err == nil && os.MkdirAll(cacheDir, 0700) == nil {
		_ = core.WriteFileAtomic(cachePath, data, 0600)
	}
	return tools, nil
}
