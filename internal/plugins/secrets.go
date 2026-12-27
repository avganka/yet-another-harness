package plugins

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const AllowSecretMarker = "gate:allow-secret"

var (
	forbiddenSecretFiles = []*regexp.Regexp{
		regexp.MustCompile(`(?:^|/)\.env(?:\.[^/]+)?$`),
		regexp.MustCompile(`(?:^|/)(?:id_rsa|id_ed25519|id_ecdsa|id_dsa)$`),
		regexp.MustCompile(`(?i)\.(?:pem|key|p12|pfx)$`),
		regexp.MustCompile(`(?i)(?:^|/)credentials\.json$`),
	}
	allowedEnvExamples = regexp.MustCompile(`(?i)(?:^|/)\.env(?:\.[^/]+)*\.(?:example|sample|template|dist)$`)

	secretPatterns = []struct {
		label string
		rx    *regexp.Regexp
	}{
		{"private key", regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----`)},
		{"AWS access key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
		{"GitHub token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b`)},
		{"GitHub PAT", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
		{"API secret key", regexp.MustCompile(`\bsk-(?:proj-|ant-api\d+-)?[A-Za-z0-9_-]{20,}\b`)},
		{"Slack token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
		{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)},
		{"Stripe live key", regexp.MustCompile(`\b(?:sk|rk)_live_[0-9a-zA-Z]{24,}\b`)},
	}
)

// SecretsPlugin scans diffs in parallel across all RepoScope targets on builder done.
type SecretsPlugin struct{}

func NewSecretsPlugin() *SecretsPlugin { return &SecretsPlugin{} }
func (p *SecretsPlugin) Name() string  { return "secrets" }

func (p *SecretsPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(20, p.validate)
	return nil
}

func (p *SecretsPlugin) validate(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.FromStage == "reviewing" {
		return nil
	}
	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	if len(targets) == 0 {
		return nil
	}
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(idx int, target core.RepoTarget) {
			defer wg.Done()
			if err := CheckSecrets(ctx, hctx.Git, target.Path, target.BaseSHA, target.EndSHA); err != nil {
				if hctx.Scope.IsWorkspace() {
					errs[idx] = fmt.Errorf("[%s] %w", target.Name, err)
				} else {
					errs[idx] = err
				}
			}
		}(i, t)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckSecrets fails if forbidden secret files or high-confidence secret patterns appear in baseSHA..endSHA.
func CheckSecrets(ctx context.Context, git core.GitRunner, root, baseSHA, endSHA string) error {
	changed, err := git.Lines(ctx, root, "diff", "--name-only", baseSHA+".."+endSHA)
	if err != nil {
		return err
	}
	var badFiles []string
	for _, rel := range changed {
		if allowedEnvExamples.MatchString(rel) {
			continue
		}
		for _, rx := range forbiddenSecretFiles {
			if rx.MatchString(rel) {
				badFiles = append(badFiles, rel)
				break
			}
		}
	}
	if len(badFiles) > 0 {
		return fmt.Errorf("Гейт секретов: запрещённые файлы в коммитах: %s.", strings.Join(badFiles, ", "))
	}

	diff, err := git.RunRaw(ctx, root, "diff", "-U0", baseSHA+".."+endSHA)
	if err != nil {
		return err
	}
	currentFile := ""
	seen := map[string]bool{}
	var findings []string
	for _, line := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "+++ b/") {
			currentFile = line[6:]
			continue
		}
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		added := line[1:]
		if strings.Contains(added, AllowSecretMarker) {
			continue
		}
		for _, pat := range secretPatterns {
			if pat.rx.MatchString(added) {
				fileLabel := currentFile
				if fileLabel == "" {
					fileLabel = "diff"
				}
				finding := fmt.Sprintf("%s в %s", pat.label, fileLabel)
				if !seen[finding] {
					seen[finding] = true
					findings = append(findings, finding)
				}
				break
			}
		}
	}
	if len(findings) > 0 {
		if len(findings) > 5 {
			findings = findings[:5]
		}
		return fmt.Errorf("Гейт секретов: найдены возможные секреты — %s.", strings.Join(findings, "; "))
	}
	return nil
}
