// Command buildversion supplies the same local build metadata to both installers.
package main

import (
	"context"
	"fmt"
	"regexp"

	"yah/internal/core"
)

var (
	releaseBranch = regexp.MustCompile(`^release/v?([0-9]+\.[0-9]+\.[0-9]+)$`)
	safeVersionRe = regexp.MustCompile(`^[0-9A-Za-z.+_-]+$`)
)

func sanitizeVersion(v string) string {
	if safeVersionRe.MatchString(v) {
		return v
	}
	return "dev"
}

func version(root string) string {
	git := core.NewExecGitRunner()
	read := func(args ...string) string {
		out, _ := git.Run(context.Background(), root, args...)
		return out
	}
	sha := read("rev-parse", "--short", "HEAD")
	if sha == "" {
		return "dev"
	}
	dirty := ""
	if read("status", "--porcelain") != "" {
		dirty = "-dirty"
	}
	if tag := read("describe", "--tags", "--exact-match", "--match", "v[0-9]*"); tag != "" {
		return sanitizeVersion(tag + dirty)
	}
	base := read("describe", "--tags", "--abbrev=0", "--match", "v[0-9]*")
	revision := "HEAD"
	if base != "" {
		revision = base + "..HEAD"
	} else {
		base = "v0.0.0"
		for _, primary := range []string{"master", "main"} {
			if fork := read("merge-base", "HEAD", "refs/heads/"+primary); fork != "" {
				revision = fork + "..HEAD"
				break
			}
		}
	}
	n := read("rev-list", "--count", "--end-of-options", revision)
	if m := releaseBranch.FindStringSubmatch(read("branch", "--show-current")); m != nil {
		return sanitizeVersion("v" + m[1] + "-rc." + n + "+g" + sha + dirty)
	}
	return sanitizeVersion(base + "+dev." + n + ".g" + sha + dirty)
}

func main() { fmt.Println(version(".")) }
