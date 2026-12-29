package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// roundCeiling mirrors the ceiling param in pr-bot.eus.
const roundCeiling = 6

// Team is everything a team can tune. The base team directory holds the
// defaults and documents each key; a team overrides only what differs.
type Team struct {
	Name    string `toml:"name"`
	Extends string `toml:"extends"`

	Bot struct {
		Handle string `toml:"handle"`
		Login  string `toml:"login"`
	} `toml:"bot"`

	Repo struct {
		Default string `toml:"default"`
		Base    string `toml:"base"`
		Branch  string `toml:"branch"`
	} `toml:"repo"`

	Intake struct {
		GitHub struct {
			Allow       []string `toml:"allow"`
			AutoAddress bool     `toml:"auto_address"`
		} `toml:"github"`
		Jira struct {
			URL           string            `toml:"url"`
			Projects      []string          `toml:"projects"`
			TriggerLabel  string            `toml:"trigger_label"`
			TriggerStatus string            `toml:"trigger_status"`
			Components    map[string]string `toml:"components"`
		} `toml:"jira"`
		Slack struct {
			Channels []string `toml:"channels"`
		} `toml:"slack"`
	} `toml:"intake"`

	Engine struct {
		Use          string            `toml:"use"`
		RunBudgetUSD float64           `toml:"run_budget_usd"`
		Parallel     int               `toml:"parallel"`
		KeepEnv      []string          `toml:"keep_env"`
		Claude       map[string]string `toml:"claude"`
		Buckley      map[string]string `toml:"buckley"`
	} `toml:"engine"`

	Agents struct {
		Plan      Agent `toml:"plan"`
		Triage    Agent `toml:"triage"`
		Implement Agent `toml:"implement"`
		Review    Agent `toml:"review"`
		Confirm   Agent `toml:"confirm"`
	} `toml:"agents"`

	Review struct {
		Guidance  []string          `toml:"guidance"`
		MaxPasses int               `toml:"max_passes"`
		Lenses    map[string]string `toml:"lenses"`
	} `toml:"review"`

	Verify struct {
		Commands [][]string `toml:"commands"`
		Timeout  duration   `toml:"timeout"`
		OnReview bool       `toml:"on_review"`
	} `toml:"verify"`

	Converge Converge `toml:"converge"`

	Paths struct {
		Deny         []string `toml:"deny"`
		Ignore       []string `toml:"ignore"`
		MaxDiffBytes int      `toml:"max_diff_bytes"`
	} `toml:"paths"`

	Commit struct {
		Argv []string `toml:"argv"`
	} `toml:"commit"`

	Publish struct {
		Labels       []string `toml:"labels"`
		Reviewers    []string `toml:"reviewers"`
		JiraComment  bool     `toml:"jira_comment"`
		SlackChannel string   `toml:"slack_channel"`
	} `toml:"publish"`

	dirs []string // this team first, then each parent
}

// Agent configures one model step.
type Agent struct {
	Engine           string   `toml:"engine"`
	Tier             string   `toml:"tier"`
	Effort           string   `toml:"effort"`
	BudgetUSD        float64  `toml:"budget_usd"`
	Timeout          duration `toml:"timeout"`
	Prompts          []string `toml:"prompts"`
	Bash             []string `toml:"bash"`
	RepoInstructions bool     `toml:"repo_instructions"`
}

// Converge decides when a review loop is finished.
type Converge struct {
	StopAt       Severity `toml:"stop_at"`
	MaxRounds    int      `toml:"max_rounds"`
	MaxAttempts  int      `toml:"max_attempts"`
	LateSeverity Severity `toml:"late_severity"`
	MaxNits      int      `toml:"max_nits"`
}

type duration time.Duration

func (d *duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = duration(v)
	return err
}

// LoadTeam reads dir/team.toml on top of the teams it extends.
func LoadTeam(dir string) (*Team, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var chain []string
	for next := dir; next != ""; {
		if slices.Contains(chain, next) {
			return nil, fmt.Errorf("team %s extends itself", next)
		}
		chain = append(chain, next)
		var head struct {
			Extends string `toml:"extends"`
		}
		if _, err := toml.DecodeFile(filepath.Join(next, "team.toml"), &head); err != nil {
			return nil, fmt.Errorf("team config: %w", err)
		}
		if head.Extends == "" {
			break
		}
		if filepath.IsAbs(head.Extends) {
			next = filepath.Clean(head.Extends)
		} else {
			next = filepath.Join(next, head.Extends)
		}
	}
	t := &Team{dirs: chain}
	for _, d := range slices.Backward(chain) {
		path := filepath.Join(d, "team.toml")
		md, err := toml.DecodeFile(path, t)
		if err != nil {
			return nil, fmt.Errorf("team config: %w", err)
		}
		// A typo in a policy file must not silently fall back to a default.
		if extra := md.Undecoded(); len(extra) > 0 {
			return nil, fmt.Errorf("%s: unknown key %q", path, extra[0].String())
		}
	}
	return t, t.validate()
}

func (t *Team) validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if !strings.HasPrefix(t.Bot.Handle, "@") {
		bad("bot.handle must start with @")
	}
	if c := t.Converge; c.MaxRounds < 1 || c.MaxRounds > roundCeiling {
		bad("converge.max_rounds must be 1 to %d", roundCeiling)
	} else if c.StopAt == "" || c.LateSeverity == "" {
		bad("converge.stop_at and converge.late_severity are required")
	}
	if t.Engine.Parallel < 1 {
		bad("engine.parallel must be 1 or more")
	}
	if len(t.lenses()) == 0 || t.Review.MaxPasses < 1 {
		bad("review needs at least one lens and max_passes of 1 or more")
	}
	if len(t.Commit.Argv) == 0 {
		bad("commit.argv is required")
	}
	for name, a := range map[string]Agent{"plan": t.Agents.Plan, "triage": t.Agents.Triage, "implement": t.Agents.Implement, "review": t.Agents.Review, "confirm": t.Agents.Confirm} {
		if a.BudgetUSD <= 0 || a.Timeout <= 0 {
			bad("agents.%s needs budget_usd and timeout", name)
		}
		if _, _, err := t.model(a); err != nil {
			bad("agents.%s: %w", name, err)
		}
		if _, err := t.prompt(a); err != nil {
			bad("agents.%s: %w", name, err)
		}
	}
	return errors.Join(errs...)
}

// lenses names the review lenses in use. A team switches off one it inherits
// by setting it to "".
func (t *Team) lenses() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(t.Review.Lenses)), func(n string) bool { return t.Review.Lenses[n] == "" })
}

// model resolves an agent's tier to an engine and a model name, so switching
// engines never means editing the agents.
func (t *Team) model(a Agent) (engine, model string, err error) {
	engine = t.Engine.Use
	if a.Engine != "" {
		engine = a.Engine
	}
	tiers, ok := map[string]map[string]string{"claude": t.Engine.Claude, "buckley": t.Engine.Buckley}[engine]
	if !ok {
		return "", "", fmt.Errorf("unknown engine %q", engine)
	}
	if model = tiers[a.Tier]; model == "" {
		return "", "", fmt.Errorf("engine %s has no %q tier", engine, a.Tier)
	}
	return engine, model, nil
}

// prompt joins an agent's prompt files. Each file comes from the team
// directory when present there, otherwise from the nearest parent.
func (t *Team) prompt(a Agent) (string, error) {
	var parts []string
	for _, name := range a.Prompts {
		path, err := t.file(name)
		if err != nil {
			return "", fmt.Errorf("prompt %s: %w", name, err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("prompt %s: %w", name, err)
		}
		parts = append(parts, strings.TrimSpace(string(body)))
	}
	return strings.Join(parts, "\n\n"), nil
}

// file finds a team file: the team's own if it has one, else its parent's.
func (t *Team) file(name string) (string, error) {
	for _, dir := range t.dirs {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return path, err
		}
	}
	return "", os.ErrNotExist
}

// matchAny reports whether path matches one of the globs. ** crosses
// directories, * does not.
func matchAny(globs []string, path string) bool {
	return slices.ContainsFunc(globs, func(g string) bool {
		p := regexp.QuoteMeta(g)
		p = strings.ReplaceAll(p, `\*\*/`, `(?:.*/)?`)
		p = strings.ReplaceAll(p, `\*\*`, `.*`)
		p = strings.ReplaceAll(p, `\*`, `[^/]*`)
		ok, _ := regexp.MatchString("^"+p+"$", path)
		return ok
	})
}
