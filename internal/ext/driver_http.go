package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

var parameter = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func interpolate(template string, args map[string]json.RawMessage, escape func(string) string) (string, error) {
	var missing string
	value := parameter.ReplaceAllStringFunc(template, func(match string) string {
		key := match[1 : len(match)-1]
		raw, ok := args[key]
		if !ok {
			missing = key
			return ""
		}
		var text string
		if json.Unmarshal(raw, &text) == nil && string(raw) != "null" {
			return escape(text)
		}
		var number json.Number
		if json.Unmarshal(raw, &number) == nil && number != "" && string(raw)[0] != '"' {
			return escape(string(number))
		}
		if string(raw) == "true" || string(raw) == "false" {
			return escape(string(raw))
		}
		missing = key
		return ""
	})
	if missing != "" {
		return "", fmt.Errorf("missing or non-scalar HTTP parameter %q", missing)
	}
	return value, nil
}

func httpSchema(action core.ConnectorAction) json.RawMessage {
	properties := make(map[string]any)
	var required []string
	collect := func(s string) {
		for _, match := range parameter.FindAllStringSubmatch(s, -1) {
			if _, ok := properties[match[1]]; !ok {
				properties[match[1]] = map[string]string{"type": "string"}
				required = append(required, match[1])
			}
		}
	}
	collect(action.Path)
	for _, val := range action.Query {
		collect(val)
	}
	collect(action.BodyTemplate)
	if len(required) == 0 {
		return json.RawMessage(`{"type":"object"}`)
	}
	// Keep the generated schema stable across runs.
	slices.Sort(required)
	data, _ := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": required})
	return data
}

// REST calls share a transport. Credentials are set on each request and the
// client has no cookie jar. MCP sessions use their own client and lifecycle.
var restClient = networkClient()

func networkClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func sameOrigin(base, target *url.URL) bool {
	return target.User == nil && base.Scheme == target.Scheme && strings.EqualFold(base.Host, target.Host)
}

func httpRequest(ctx context.Context, c Connector, secrets map[string]string, method string, target *url.URL, body []byte) (*http.Request, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil || !sameOrigin(base, target) {
		return nil, errors.New("FORBIDDEN: connector request changed origin")
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, errors.New("invalid connector request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a := c.Auth; a != nil {
		switch a.Type {
		case "basic":
			req.SetBasicAuth(secrets[a.UsernameSecret], secrets[a.Secret])
		case "bearer":
			req.Header.Set("Authorization", "Bearer "+secrets[a.Secret])
		case "header":
			req.Header.Set(a.Header, secrets[a.Secret])
		}
	}
	return req, nil
}

var errHTTPNotFound = errors.New("connector server returned HTTP 404")

func statusError(status int) error {
	switch status {
	case http.StatusNotFound:
		return errHTTPNotFound
	case http.StatusUnauthorized:
		return errors.New("AUTH_EXPIRED: ask the user to sign in again before retrying")
	case http.StatusForbidden:
		return errors.New("FORBIDDEN: connector server returned HTTP 403")
	default:
		return fmt.Errorf("connector server returned HTTP %d", status)
	}
}

func doHTTP(ctx context.Context, c Connector, secrets map[string]string, method string, target *url.URL, body []byte) ([]byte, error) {
	var last error
	attempts := 1
	if method == http.MethodGet || method == http.MethodHead {
		attempts = 3
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		req, err := httpRequest(ctx, c, secrets, method, target, body)
		if err != nil {
			return nil, err
		}
		resp, err := restClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = errors.New("connector network request failed")
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			data, err := readLimited(resp.Body)
			resp.Body.Close()
			if err == nil {
				return data, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				last = errors.New("connector response was interrupted")
				continue
			}
			return nil, errors.New("failed to read connector response")
		}
		resp.Body.Close()
		last = statusError(resp.StatusCode)
		if resp.StatusCode < 500 {
			break
		}
	}
	return nil, last
}

func callHTTP(ctx context.Context, c Connector, secrets map[string]string, name string, args map[string]json.RawMessage) ([]byte, error) {
	action, ok := c.Actions[name]
	if !ok {
		return nil, errors.New("unknown HTTP action")
	}
	base, _ := url.Parse(c.BaseURL)
	p, err := interpolate(action.Path, args, url.PathEscape)
	if err != nil {
		return nil, err
	}
	if err := appendHTTPPath(base, p); err != nil {
		return nil, err
	}
	query := make(url.Values)
	identity := func(s string) string { return s }
	for key, template := range action.Query {
		value, err := interpolate(template, args, identity)
		if err != nil {
			return nil, err
		}
		query.Set(key, value)
	}
	base.RawQuery = query.Encode()
	var body []byte
	if action.BodyTemplate != "" {
		value, err := interpolate(action.BodyTemplate, args, func(s string) string {
			encoded, _ := json.Marshal(s)
			return string(encoded[1 : len(encoded)-1])
		})
		if err != nil {
			return nil, err
		}
		body = []byte(value)
		if !json.Valid(body) {
			return nil, errors.New("invalid interpolated HTTP JSON body")
		}
	}
	method := action.Method
	if method == "" {
		method = http.MethodGet
	}
	return doHTTP(ctx, c, secrets, method, base, body)
}

func validateHTTPPath(p string) error {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "?#") {
		return errors.New("invalid HTTP path")
	}
	decoded, err := url.PathUnescape(p)
	if err != nil || strings.ContainsAny(decoded, "\\\x00") || strings.Contains(decoded, "%") {
		return errors.New("invalid escaped HTTP path")
	}
	for _, segment := range strings.Split(decoded, "/") {
		if segment == "." || segment == ".." {
			return errors.New("invalid HTTP path segment")
		}
	}
	return nil
}

func appendHTTPPath(base *url.URL, path string) error {
	if err := validateHTTPPath(path); err != nil {
		return err
	}
	base.RawPath = strings.TrimRight(base.EscapedPath(), "/") + path
	base.Path, _ = url.PathUnescape(base.RawPath)
	return nil
}

func checkHTTP(ctx context.Context, c Connector, secrets map[string]string) error {
	base, _ := url.Parse(c.BaseURL)
	method := http.MethodHead
	if c.HealthPath != "" {
		if err := appendHTTPPath(base, c.HealthPath); err != nil {
			return err
		}
		method = http.MethodGet
	}
	_, err := doHTTP(ctx, c, secrets, method, base, nil)
	return err
}
