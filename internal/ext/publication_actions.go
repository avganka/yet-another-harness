package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const createTag = "create_tag"

var forgeTools = []Tool{
	{
		Name:        createTag,
		Description: "Create a lightweight remote tag at a full commit SHA without moving an existing tag",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"repository":{"type":"string","description":"owner/repo or group/project, without the hostname"},"tag":{"type":"string","description":"Tag name without refs/tags/"},"sha":{"type":"string","pattern":"^[a-fA-F0-9]{40}$"}},"required":["repository","tag","sha"],"additionalProperties":false}`),
	},
	{
		Name:        findChangeRequest,
		Description: "Find an open PR or MR for two branches in the same repository",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"repository":{"type":"string","description":"owner/repo or group/project, without the hostname"},"head":{"type":"string"},"base":{"type":"string"}},"required":["repository","head","base"],"additionalProperties":false}`),
	},
	{
		Name:        createChangeRequest,
		Description: "Open a PR or MR for an already pushed branch, or reuse the existing request",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"repository":{"type":"string","description":"owner/repo or group/project, without the hostname"},"head":{"type":"string"},"base":{"type":"string"},"title":{"type":"string"},"description":{"type":"string"},"draft":{"type":"boolean"}},"required":["repository","head","base","title"],"additionalProperties":false}`),
	},
}

func isForgeAction(action string) bool {
	return action == findChangeRequest || action == createChangeRequest || action == createTag
}

func (s *Service) callPublication(ctx context.Context, c Connector, action string, args json.RawMessage) ([]byte, error) {
	var input struct {
		Repository  string `json:"repository"`
		Head        string `json:"head"`
		Base        string `json:"base"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Draft       *bool  `json:"draft"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, errors.New("invalid PR/MR action arguments")
	}
	if action == findChangeRequest && (input.Title != "" || input.Description != "" || input.Draft != nil) {
		return nil, errors.New("find_change_request accepts only repository, head and base")
	}
	publisher, err := newPublisher(c, PublicationTarget{
		Repository: input.Repository, Head: input.Head, Base: input.Base, Title: input.Title,
		Options: core.PRConfig{Draft: input.Draft != nil && *input.Draft},
	}, false)
	if err != nil {
		return nil, err
	}
	var link string
	if action == createChangeRequest {
		link, err = publisher.EnsureOpen(ctx, s, input.Description)
	} else {
		link, err = publisher.Find(ctx, s)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		URL string `json:"url"`
	}{URL: link})
}
