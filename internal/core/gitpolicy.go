package core

import (
	"context"
	"fmt"
	"strings"
)

// RefreshBase prefers a fast-forward remote tip, without modifying the main checkout.
func RefreshBase(ctx context.Context, git GitRunner, root, remote, branch, explicit string) (string, error) {
	if remote == "" {
		remote = "origin"
	}
	remotes, err := git.Run(ctx, root, "remote")
	if err != nil {
		return "", err
	}
	if remotes == "" {
		if explicit != "" {
			return explicit, nil
		}
		return CachedBase(ctx, git, root, remote, branch), nil
	}
	if !strings.Contains("\n"+remotes+"\n", "\n"+remote+"\n") {
		return "", fmt.Errorf("нет remote %s", remote)
	}
	if _, err = git.Run(ctx, root, "fetch", "--quiet", "--", remote); err != nil {
		return "", err
	}
	if explicit != "" {
		return explicit, nil
	}
	tip, err := git.Run(ctx, root, "rev-parse", "--verify", "refs/remotes/"+remote+"/"+branch+"^{commit}")
	if err != nil {
		ref := "refs/heads/" + branch
		if _, localErr := git.Run(ctx, root, "rev-parse", "--verify", ref+"^{commit}"); localErr == nil {
			return ref, nil
		}
		return "", err
	}
	local, err := git.Run(ctx, root, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil || local == tip {
		return tip, nil
	}
	if _, err = git.Run(ctx, root, "merge-base", "--is-ancestor", "--end-of-options", local, tip); err == nil {
		return tip, nil
	}
	if _, err = git.Run(ctx, root, "merge-base", "--is-ancestor", "--end-of-options", tip, local); err == nil {
		return local, nil
	}
	return "", fmt.Errorf("ветки %s и %s/%s разошлись, синхронизируй их или задай --base", branch, remote, branch)
}

func (g GitConfig) ValidateTicket(ticket string) error {
	if ticket == "" {
		return nil
	}
	if strings.ContainsAny(ticket, " \t\r\n") || (g.TicketPattern != "" && g.ExtractTicket(ticket) != ticket) {
		return fmt.Errorf("неверный ID задачи %q", ticket)
	}
	return nil
}

func (g GitConfig) Protected(branch string) bool {
	for _, pat := range g.GuardedBranches() {
		if matches(pat, branch) {
			return true
		}
	}
	return false
}

func RememberTicket(ctx context.Context, store StateStore, root, slug, ticket string) error {
	if ticket == "" {
		return nil
	}
	return store.WithLock(ctx, root, slug, func(s *FlowState, save func(string) error) error {
		if s.Ticket != "" && s.Ticket != ticket {
			return fmt.Errorf("для %s уже задан тикет %s", slug, s.Ticket)
		}
		s.Ticket = ticket
		return save(s.EffectiveStage())
	})
}

// CachedBase avoids network access. Prefer a local branch even if its tracking ref is newer.
func CachedBase(ctx context.Context, git GitRunner, root, remote, branch string) string {
	local := "refs/heads/" + branch
	if _, err := git.Run(ctx, root, "rev-parse", "--verify", local+"^{commit}"); err == nil {
		return local
	}
	if remote == "" {
		remote = "origin"
	}
	tracking := "refs/remotes/" + remote + "/" + branch
	if _, err := git.Run(ctx, root, "rev-parse", "--verify", tracking+"^{commit}"); err == nil {
		return tracking
	}
	return local
}

// ResolveTargetBase picks the base ref for target, fetching from remote when fetch is true.
func ResolveTargetBase(ctx context.Context, git GitRunner, root string, fetch bool, remote, target, explicit string) (string, error) {
	if fetch {
		return RefreshBase(ctx, git, root, remote, target, explicit)
	}
	if explicit != "" {
		return explicit, nil
	}
	return CachedBase(ctx, git, root, remote, target), nil
}

// ValidateFeatureBranchTarget rejects attempts to use main, defaultBranch or target as a feature branch.
func ValidateFeatureBranchTarget(branch, target, defaultBranch string) error {
	if target == "" {
		target = defaultBranch
	}
	if branch == "main" || branch == target || branch == defaultBranch {
		return fmt.Errorf("Для фичи нужна отдельная ветка. В %s пишет только подтверждённый FLOW finish.", target)
	}
	return nil
}

// ResolveTargetRef returns the local branch ref if present, otherwise the remote tracking ref.
func ResolveTargetRef(ctx context.Context, git GitRunner, repoMain, branch, remote string) string {
	localRef := "refs/heads/" + branch
	if _, err := git.Run(ctx, repoMain, "rev-parse", "--verify", "--end-of-options", localRef+"^{commit}"); err == nil {
		return localRef
	}
	if remote == "" {
		if cfg, err := LoadGateConfig(repoMain); err == nil {
			remote = cfg.EffectiveGit().Normalized().Remote
		}
		if remote == "" {
			remote = "origin"
		}
	}
	remoteRef := "refs/remotes/" + remote + "/" + branch
	if _, err := git.Run(ctx, repoMain, "rev-parse", "--verify", "--end-of-options", remoteRef+"^{commit}"); err == nil {
		return remoteRef
	}
	return localRef
}

// VerifyAndDeleteMergedRef verifies commit ancestry against targetBranch and atomically removes branch at expectedSourceSHA.
func VerifyAndDeleteMergedRef(ctx context.Context, git GitRunner, repoMain, branch, targetBranch, expectedSourceSHA, mergedCommitSHA, mergeStrategy string) error {
	return VerifyAndDeleteMergedRefForRemote(ctx, git, repoMain, branch, targetBranch, "", expectedSourceSHA, mergedCommitSHA, mergeStrategy)
}

// VerifyAndDeleteMergedRefForRemote is like VerifyAndDeleteMergedRef, using remote when resolving a remote-only targetBranch.
func VerifyAndDeleteMergedRefForRemote(ctx context.Context, git GitRunner, repoMain, branch, targetBranch, remote, expectedSourceSHA, mergedCommitSHA, mergeStrategy string) error {
	targetRef := ResolveTargetRef(ctx, git, repoMain, targetBranch, remote)
	if _, err := git.Run(ctx, repoMain, "merge-base", "--is-ancestor", "--end-of-options", mergedCommitSHA, targetRef); err != nil {
		return err
	}
	if mergeStrategy == "squash" {
		return nil
	}
	if _, err := git.Run(ctx, repoMain, "merge-base", "--is-ancestor", "--end-of-options", expectedSourceSHA, mergedCommitSHA); err != nil {
		return err
	}
	_, err := git.Run(ctx, repoMain, "update-ref", "-d", "refs/heads/"+branch, expectedSourceSHA)
	return err
}
