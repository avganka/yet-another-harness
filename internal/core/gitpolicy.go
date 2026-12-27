package core

import (
	"context"
	"fmt"
	"regexp"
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
		return "refs/heads/" + branch, nil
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
		return "", err
	}
	local, err := git.Run(ctx, root, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil || local == tip {
		return tip, nil
	}
	if _, err = git.Run(ctx, root, "merge-base", "--is-ancestor", local, tip); err == nil {
		return tip, nil
	}
	if _, err = git.Run(ctx, root, "merge-base", "--is-ancestor", tip, local); err == nil {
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
	for _, pat := range append([]string{"main", "master"}, g.EffectiveProtectedBranches()...) {
		expr := strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(pat))
		if ok, _ := regexp.MatchString("^"+expr+"$", branch); ok {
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
