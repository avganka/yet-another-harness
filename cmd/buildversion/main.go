// Command buildversion supplies the same local build metadata to both installers.
package main

import (
	"context"
	"fmt"
	"regexp"

	"yah/internal/core"
)

var releaseBranch = regexp.MustCompile(`^release/v?([0-9]+\.[0-9]+\.[0-9]+)$`)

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
	if tag := read("describe", "--tags", "--exact-match"); tag != "" {
		return tag + dirty
	}
	base := read("describe", "--tags", "--abbrev=0")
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
	n := read("rev-list", "--count", revision)
	if m := releaseBranch.FindStringSubmatch(read("branch", "--show-current")); m != nil {
		return "v" + m[1] + "-rc." + n + "+g" + sha + dirty
	}
	return base + "+dev." + n + ".g" + sha + dirty
}

func main() { fmt.Println(version(".")) }
