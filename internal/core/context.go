package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

var slugRegex = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// ValidSlug checks whether slug matches lowercase kebab-case.
func ValidSlug(slug string) bool {
	return slugRegex.MatchString(slug)
}

// Require returns an error with msg when ok is false.
func Require(ok bool, msg string) error {
	if !ok {
		return errors.New(msg)
	}
	return nil
}

// Context is the DI container passed to the thin core and all plugins.
type Context struct {
	Root          string
	Git           GitRunner
	Orca          OrcaClient
	Runtime       Runtime
	Scope         RepoScope
	Store         StateStore
	Config        GateConfig
	Hooks         *HookBus
	Stdout        io.Writer
	Stderr        io.Writer
	Now           func() time.Time
	Version       string
	UsageSnapshot func(ctx context.Context, root, slug string) any
	Services      map[string]any

	registered map[string]bool
}

// NewContext initializes a Harness Context with sensible defaults for optional fields.
func NewContext(root string, git GitRunner, orca OrcaClient, scope RepoScope, store StateStore, cfg GateConfig) *Context {
	if git == nil {
		git = NewExecGitRunner()
	}
	if orca == nil {
		orca = NewExecOrcaClient()
	}
	if store == nil {
		store = NewFileStateStore(git)
	}
	if scope == nil {
		scope = NewSingleRepoScope(root, cfg.EffectiveGit().DefaultBranch)
	}
	return &Context{
		Root:       root,
		Git:        git,
		Orca:       orca,
		Scope:      scope,
		Store:      store,
		Config:     cfg,
		Hooks:      NewHookBus(),
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Now:        time.Now,
		Services:   map[string]any{},
		registered: map[string]bool{},
	}
}

// Register applies one or more plugins to the Context, rejecting duplicate names.
func (c *Context) Register(plugins ...Plugin) error {
	if c.registered == nil {
		c.registered = map[string]bool{}
	}
	for _, p := range plugins {
		if p == nil {
			continue
		}
		name := p.Name()
		if name == "" {
			return errors.New("plugin has empty name")
		}
		if c.registered[name] {
			return fmt.Errorf("plugin %q already registered", name)
		}
		if err := p.Apply(c); err != nil {
			return fmt.Errorf("plugin %q apply failed: %w", name, err)
		}
		c.registered[name] = true
	}
	return nil
}

// HasPlugin reports whether a plugin with the given name has been registered.
func (c *Context) HasPlugin(name string) bool {
	return c.registered[name]
}
