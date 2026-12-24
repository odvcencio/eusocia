package local

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
)

// scope is one repetition that encloses a step: an item of a for_each, a round
// of a loop, or a retry of a region. Nested repetitions link to their parent.
type scope struct {
	parent   *scope
	regionID string
	tag      string
}

type scopeKey struct{}

func inScope(ctx context.Context, regionID, tag string) context.Context {
	parent, _ := ctx.Value(scopeKey{}).(*scope)
	return context.WithValue(ctx, scopeKey{}, &scope{parent: parent, regionID: regionID, tag: tag})
}

// iterationScope marks work done for item or round i of a region.
func iterationScope(ctx context.Context, regionID string, i int) context.Context {
	return inScope(ctx, regionID, fmt.Sprintf("[%d]", i))
}

// retryScope marks work done by a repeated attempt at a region. The first
// attempt keeps the plain ID, so most journals never show a retry tag.
func retryScope(ctx context.Context, regionID string, attempt int) context.Context {
	if attempt == 0 {
		return ctx
	}
	return inScope(ctx, regionID, fmt.Sprintf("~%d", attempt+1))
}

// instanceID adds the enclosing repetitions to a node or region ID, in the
// style the compiler uses for unrolled loops: node "p.for_row.work" is
// "p.for_row[3].work" in the fourth item of region "p.for_row".
func instanceID(ctx context.Context, id string) string {
	type insert struct {
		at  int
		tag string
	}
	var inserts []insert
	suffix := ""
	s, _ := ctx.Value(scopeKey{}).(*scope)
	for ; s != nil; s = s.parent {
		if strings.HasPrefix(id, s.regionID+".") {
			inserts = append(inserts, insert{len(s.regionID), s.tag})
		} else {
			// Plans that did not come from the compiler may not nest IDs.
			suffix = "@" + s.regionID + s.tag + suffix
		}
	}
	// Insert from the right so earlier positions stay valid. Tags for the same
	// region arrive innermost first, which leaves the outer one on the left.
	slices.SortStableFunc(inserts, func(a, b insert) int { return cmp.Compare(b.at, a.at) })
	for _, in := range inserts {
		id = id[:in.at] + in.tag + id[in.at:]
	}
	return id + suffix
}

func nodeRef(ctx context.Context, node *eusocia.Node) journal.NodeRef {
	return journal.NodeRef{NodeID: node.ID, InstanceID: instanceID(ctx, node.ID)}
}

func (ec evalCtx) ref(node *eusocia.Node) journal.NodeRef {
	if ec.ctx == nil {
		return journal.NodeRef{NodeID: node.ID}
	}
	return nodeRef(ec.ctx, node)
}

// iteratedID returns the instance ID for a diagnostic, or "" when it would only
// repeat the node ID.
func iteratedID(ctx context.Context, node *eusocia.Node) string {
	if ref := nodeRef(ctx, node); ref.Iterated() {
		return ref.InstanceID
	}
	return ""
}

// ErrInterrupted, given as the cause when a run's context is canceled, says that
// the engine is shutting down, for example on Ctrl-C or a service restart. The
// engine stops the running steps and leaves the journal as a crash would, so
// the run can be resumed. Canceling with any other cause ends the run for good.
var ErrInterrupted = errors.New("interrupted")

// StopLeftovers ends the processes of steps that are still running after their
// engine died. Call it only for a run that no engine is working on.
func StopLeftovers(ctx context.Context, state journal.RunState) error {
	if state.Token == "" {
		return nil
	}
	// Processes that a finished step left running on purpose, such as a server
	// for later steps, are not leftovers.
	origins := map[string]bool{origin(state.Token, adapterOrigin): true}
	for _, step := range state.Started {
		origins[origin(state.Token, step.IdempotencyKey)] = true
	}
	return stopLeftovers(ctx, origins)
}

// originEnv tells every process which runs and steps it belongs to: one origin
// for the step that started it, after those of any engines around that step.
const originEnv = "EUSOCIA_ORIGIN"

// Adapters serve many steps, so they belong to the run as a whole.
const adapterOrigin = "adapter"

func origin(token, key string) string {
	return token + "/" + key[strings.LastIndex(key, ":")+1:]
}

func (st *execState) originVar(key string) string {
	own := origin(st.token, key)
	if outer := os.Getenv(originEnv); outer != "" {
		own = outer + "," + own
	}
	return originEnv + "=" + own
}

// idempotencyEnv carries the step's idempotency key to the processes it runs.
const idempotencyEnv = "EUSOCIA_IDEMPOTENCY_KEY"

// idempotencyKey names one logical step of one run. It stays the same when the
// step is retried or run again after a crash, so an outside service can use it
// to recognize work it has already done.
func idempotencyKey(runID string, ref journal.NodeRef) string {
	sum := sha256.Sum256([]byte(ref.Key()))
	return runID + ":" + hex.EncodeToString(sum[:8])
}

// checkIDs refuses a plan in which a label looks like the tag that marks an item,
// round or retry of another region, because two steps would share one ID.
func checkIDs(root *eusocia.Region) error {
	var ids, tagged []string
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		ids = append(ids, r.ID)
		if r.Kind == eusocia.RegionLoop || r.Collection != nil {
			tagged = append(tagged, r.ID+"[")
		}
		if r.Controls.Retry != nil {
			tagged = append(tagged, r.ID+"~")
		}
		for i := range r.Nodes {
			ids = append(ids, r.Nodes[i].ID)
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(root)
	for _, prefix := range tagged {
		for _, id := range ids {
			if rest, ok := strings.CutPrefix(id, prefix); ok && rest != "" && rest[0] >= '0' && rest[0] <= '9' {
				return fmt.Errorf("local-shell: %q looks like an item or retry of %q: rename it", id, prefix[:len(prefix)-1])
			}
		}
	}
	return nil
}

// repeatedNodes lists the nodes that can run more than once in a run.
func repeatedNodes(r *eusocia.Region) map[string]bool {
	out := map[string]bool{}
	var walk func(r *eusocia.Region, repeated bool)
	walk = func(r *eusocia.Region, repeated bool) {
		repeated = repeated || r.Kind == eusocia.RegionLoop || r.Collection != nil
		for i := range r.Nodes {
			if repeated {
				out[r.Nodes[i].ID] = true
			}
		}
		for i := range r.Children {
			walk(&r.Children[i], repeated)
		}
	}
	walk(r, false)
	return out
}

// ambiguousCompletion finds a completed step that an older journal format
// recorded without its iteration.
func ambiguousCompletion(st journal.RunState, root *eusocia.Region) string {
	repeated := repeatedNodes(root)
	for id := range st.Completed {
		if repeated[id] {
			return id
		}
	}
	return ""
}
