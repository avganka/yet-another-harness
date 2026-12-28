package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

var (
	fullCommitSHA  = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	errTagConflict = errors.New("tag already exists and does not identify a commit at the requested SHA")
)

type tagInput struct {
	Repository string `json:"repository"`
	Name       string `json:"tag"`
	SHA        string `json:"sha"`
}

type tagResult struct {
	Ref    string `json:"ref"`
	Name   string `json:"name"`
	Object struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"object"`
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
}

func checkTag(data []byte, provider forgeProvider, input tagInput) error {
	var result tagResult
	if json.Unmarshal(data, &result) != nil {
		return errors.New("tag API returned an invalid response")
	}
	return provider.checkTag(result, input)
}

func (s *Service) createTag(ctx context.Context, c Connector, secrets map[string]string, args json.RawMessage) ([]byte, error) {
	if !c.grantsRead() {
		return nil, errors.New("FORBIDDEN: create_tag requires permissions.read to check the existing tag")
	}
	provider, err := providerFor(c.Publication)
	if err != nil {
		return nil, err
	}
	var input tagInput
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !fullCommitSHA.MatchString(input.SHA) {
		return nil, errors.New("create_tag requires a repository, tag and full 40-character commit SHA")
	}
	if input.Name == "" || strings.HasPrefix(input.Name, "refs/tags/") {
		return nil, errors.New("create_tag requires a tag name without refs/tags/")
	}
	if _, err := s.git().Run(ctx, s.Root, "check-ref-format", "refs/tags/"+input.Name); err != nil {
		return nil, errors.New("invalid Git tag name")
	}
	input.SHA = strings.ToLower(input.SHA)

	repo, err := resolveForgeRepository(c, provider, input.Repository, false, false)
	if err != nil {
		return nil, err
	}
	createPath, getPath := provider.tagPaths(input.Name)
	body := provider.tagCreateBody(input.Name, input.SHA)
	get, err := repo.endpoint(getPath)
	if err != nil {
		return nil, err
	}
	lookup := func() error {
		data, err := doHTTP(ctx, c, secrets, http.MethodGet, &get, nil)
		if err != nil {
			return err
		}
		return checkTag(data, provider, input)
	}
	output := func() ([]byte, error) {
		return json.Marshal(struct {
			Tag string `json:"tag"`
			SHA string `json:"sha"`
		}{Tag: input.Name, SHA: input.SHA})
	}
	if err := lookup(); err == nil {
		return output()
	} else if !errors.Is(err, errHTTPNotFound) {
		return nil, err
	}
	if err := verifyTagCommit(ctx, c, provider, secrets, repo, input.SHA); err != nil {
		return nil, err
	}
	post, err := repo.endpoint(createPath)
	if err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(body)
	data, createErr := doHTTP(ctx, c, secrets, http.MethodPost, &post, payload)
	if createErr == nil {
		createErr = checkTag(data, provider, input)
		if createErr == nil {
			return output()
		}
	}
	// The server may have applied the write even if the response was lost.
	if err := lookup(); err == nil {
		return output()
	} else if errors.Is(err, errTagConflict) {
		return nil, err
	}
	return nil, createErr
}

// verifyTagCommit checks that the provider resolves the full SHA to a commit
// before sending a write. Neither a movable ref nor a Git object of another type
// can pass this check.
func verifyTagCommit(ctx context.Context, c Connector, provider forgeProvider, secrets map[string]string, repo forgeRepository, sha string) error {
	endpoint, err := repo.endpoint(provider.commitPath(sha))
	if err != nil {
		return err
	}
	data, err := doHTTP(ctx, c, secrets, http.MethodGet, &endpoint, nil)
	if errors.Is(err, errHTTPNotFound) {
		return errors.New("commit SHA is not available in the repository")
	}
	if err != nil {
		return err
	}
	var commit struct {
		SHA string `json:"sha"`
		ID  string `json:"id"`
	}
	if err := json.Unmarshal(data, &commit); err != nil {
		return errors.New("commit API returned an invalid response")
	}
	if !strings.EqualFold(provider.resolvedCommitSHA(commit.SHA, commit.ID), sha) {
		return errors.New("commit API did not resolve the requested SHA")
	}
	return nil
}
