package core

import "encoding/json"

// ConnectorConfig describes a connector without storing credential values.
type ConnectorConfig struct {
	Permissions     *ConnectorPermissions      `json:"permissions,omitempty"`
	WriteActions    []string                   `json:"write_actions,omitempty"`
	Kind            string                     `json:"kind"`
	Description     string                     `json:"description,omitempty"`
	Roles           []string                   `json:"roles,omitempty"`
	AllowActions    []string                   `json:"allow_actions,omitempty"`
	DenyActions     []string                   `json:"deny_actions,omitempty"`
	Secrets         []string                   `json:"secrets,omitempty"`
	TimeoutSeconds  int                        `json:"timeout_seconds,omitempty"`
	MaxOutputBytes  int                        `json:"max_output_bytes,omitempty"`
	Skill           string                     `json:"skill,omitempty"`
	Command         []string                   `json:"command,omitempty"`
	DescribeCommand []string                   `json:"describe_command,omitempty"`
	Publication     string                     `json:"publication,omitempty"`
	HealthPath      string                     `json:"health_path,omitempty"`
	HealthCommand   []string                   `json:"health_command,omitempty"`
	TrustFiles      []string                   `json:"trust_files,omitempty"`
	BaseURL         string                     `json:"base_url,omitempty"`
	Transport       string                     `json:"transport,omitempty"`
	Auth            *ConnectorAuth             `json:"auth,omitempty"`
	AllowedHosts    []string                   `json:"allowed_hosts,omitempty"`
	Actions         map[string]ConnectorAction `json:"actions,omitempty"`
}

// ConnectorPermissions controls invocation capability before the action allow list is checked.
type ConnectorPermissions struct {
	Read  bool `json:"read"`
	Write bool `json:"write"`
}

type ConnectorAuth struct {
	Type           string `json:"type"`
	Secret         string `json:"secret,omitempty"`
	UsernameSecret string `json:"username_secret,omitempty"`
	Header         string `json:"header,omitempty"`
}

type ConnectorAction struct {
	Method       string            `json:"method,omitempty"`
	Path         string            `json:"path,omitempty"`
	Query        map[string]string `json:"query,omitempty"`
	BodyTemplate string            `json:"body_template,omitempty"`
	Description  string            `json:"description,omitempty"`
	InputSchema  json.RawMessage   `json:"input_schema,omitempty"`
}
