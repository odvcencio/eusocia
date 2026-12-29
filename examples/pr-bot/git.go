package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func (r *Run) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.RepoDir
	out, err := cmd.CombinedOutput()
	s := strings.TrimRight(string(out), "\n")
	if err != nil {
		return s, fmt.Errorf("git %s: %w: %s", args[0], err, clip(s, 400))
	}
	return s, nil
}

// diff returns the change under review, without ignored paths.
func (r *Run) diff(ctx context.Context, from string) (string, error) {
	args := []string{"diff", "--no-ext-diff", "--no-color", from, "HEAD", "--", "."}
	for _, g := range r.team.Paths.Ignore {
		args = append(args, ":(exclude,glob)"+g)
	}
	return r.git(ctx, args...)
}

// commit records the working tree with the team's own commit command, after
// checking that the model stayed away from protected paths.
func (r *Run) commit(ctx context.Context, message string) (changed bool, err error) {
	if _, err := r.git(ctx, "add", "-A"); err != nil {
		return false, err
	}
	names, err := r.git(ctx, "diff", "--cached", "--name-only", "--no-renames")
	if err != nil || names == "" {
		return false, err
	}
	for path := range strings.SplitSeq(names, "\n") {
		if matchAny(r.team.Paths.Deny, path) {
			return false, fmt.Errorf("the change touches %s, which paths.deny protects", path)
		}
	}
	argv := slices.Clone(r.team.Commit.Argv)
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], "{message}", message)
	}
	if _, err := r.exec(ctx, "", argv[0], argv[1:]...); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

var hunk = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// diffLines maps each file in a unified diff to the new-side lines it shows.
// Added lines map to true and context lines to false. GitHub accepts an
// inline comment on either.
func diffLines(diff string) map[string]map[int]bool {
	files := map[string]map[int]bool{}
	var cur map[int]bool
	line, inHunk := 0, false
	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			cur, inHunk = nil, false
			continue
		}
		if m := hunk.FindStringSubmatch(l); m != nil {
			line, _ = strconv.Atoi(m[1])
			inHunk = true
			continue
		}
		if !inHunk {
			if name, ok := strings.CutPrefix(l, "+++ b/"); ok {
				cur = map[int]bool{}
				files[name] = cur
			}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(l, "+"):
			cur[line] = true
			line++
		case strings.HasPrefix(l, " "):
			cur[line] = false
			line++
		}
	}
	return files
}
