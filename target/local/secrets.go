package local

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/stepenv"
)

// Masking very short values would garble ordinary output.
const minMaskedSecret = 4

// EnvSecrets resolves secret("deploy-token") from EUSOCIA_SECRET_DEPLOY_TOKEN.
// Steps do not inherit variables with that prefix, so only a step that asks for
// a secret receives it.
func EnvSecrets(_ context.Context, name string) (string, error) {
	key := stepenv.SecretPrefix + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, name)
	value, ok := os.LookupEnv(key)
	if !ok {
		return "", fmt.Errorf("local-shell: secret %q is not set: export %s", name, key)
	}
	return value, nil
}

// rememberSecret adds a secret to the values that results are searched for. The
// name goes into the journal with the next step that starts.
func (st *execState) rememberSecret(name, value string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !slices.Contains(st.secretNames, name) {
		st.secretNames = append(st.secretNames, name)
	}
	if st.secrets == nil {
		st.secrets = map[string]bool{}
	}
	// Output is trimmed before it is searched, so look for the trimmed value too.
	for _, v := range []string{value, strings.TrimSpace(value)} {
		if len(v) >= minMaskedSecret {
			st.secrets[v] = true
		}
	}
}

// unrecordedSecrets returns the names that the journal does not have yet.
func (st *execState) unrecordedSecrets() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	names := slices.Clone(st.secretNames[st.secretsRecorded:])
	st.secretsRecorded = len(st.secretNames)
	return names
}

// recallSecrets looks up the secrets that the run used before it was resumed.
// Finished steps do not run again, but what they left behind can still hold
// the values.
func (st *execState) recallSecrets(ctx context.Context) error {
	for _, name := range st.replayState.Secrets {
		if _, err := (evalCtx{ctx: ctx, st: st}).resolveSecret(name); err != nil {
			return fmt.Errorf("local-shell: resume %s: the run used secret %q, which is needed to keep it out of the results: %w", st.runID, name, err)
		}
	}
	st.unrecordedSecrets()
	return nil
}

// mask removes every secret this run has used from a step's result. Results go
// into the journal, the run history and the inputs of later steps.
func (st *execState) mask(res *nodeResult) {
	st.mu.Lock()
	secrets := slices.Collect(maps.Keys(st.secrets))
	st.mu.Unlock()
	if len(secrets) == 0 {
		return
	}
	// One secret can start with another. The longer one has to go first, or its
	// end would stay readable.
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(secrets))
	for _, s := range secrets {
		pairs = append(pairs, s, "***")
	}
	r := strings.NewReplacer(pairs...)
	res.stepError = r.Replace(res.stepError)
	masked := make(map[string]eusocia.Value, len(res.outputs))
	for k, v := range res.outputs {
		masked[k] = maskValue(r, v)
	}
	res.outputs = masked
}

func maskValue(r *strings.Replacer, v eusocia.Value) eusocia.Value {
	v.String = r.Replace(v.String)
	v.Command = r.Replace(v.Command)
	v.Path = r.Replace(v.Path)
	if v.List != nil {
		list := make([]eusocia.Value, len(v.List))
		for i, item := range v.List {
			list[i] = maskValue(r, item)
		}
		v.List = list
	}
	if v.Map != nil {
		m := make(map[string]eusocia.Value, len(v.Map))
		for k, item := range v.Map {
			m[k] = maskValue(r, item)
		}
		v.Map = m
	}
	return v
}
