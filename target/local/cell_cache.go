package local

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/cache"
	"github.com/odvcencio/eusocia/execution"
)

func preflightIR(ctx context.Context, root *eusocia.Region, rt eusocia.Runtime) error {
	if root == nil {
		return nil
	}
	var needsCell []eusocia.Node
	var walk func(r *eusocia.Region) error
	walk = func(r *eusocia.Region) error {
		for _, n := range r.Nodes {
			switch kindName(&n) {
			case "container", "cell":
				needsCell = append(needsCell, n)
			}
		}
		for i := range r.Children {
			if err := walk(&r.Children[i]); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return err
	}
	if len(needsCell) == 0 {
		return nil
	}
	if rt.Cells == nil {
		return fmt.Errorf("local-shell: preflight: node %q (%s) requires Runtime.Cells (no CellRuntime configured)", needsCell[0].ID, kindName(&needsCell[0]))
	}
	caps, err := rt.Cells.Probe(ctx)
	if err != nil {
		return fmt.Errorf("local-shell: preflight: probe cell runtime: %w", err)
	}
	for _, n := range needsCell {
		spec, requireMultiTenant, perr := cellSpecAndTrustFromStaticNode(&n)
		if perr != nil {
			return perr
		}
		if uint8(spec.MinimumTier) > caps.MaxTier {
			if caps.UnavailableReason != "" {
				return fmt.Errorf("local-shell: preflight: node %q requires isolation tier %d, runtime %q supports max tier %d (%s)", n.ID, spec.MinimumTier, caps.Backend, caps.MaxTier, caps.UnavailableReason)
			}
			return fmt.Errorf("local-shell: preflight: node %q requires isolation tier %d, runtime %q supports max tier %d", n.ID, spec.MinimumTier, caps.Backend, caps.MaxTier)
		}
		if (requireMultiTenant || (spec.MinimumTier >= eusocia.CellTierDedicatedVM && caps.TrustBoundary != "")) && !caps.MultiTenantSafe {
			if caps.UnavailableReason != "" {
				return fmt.Errorf("local-shell: preflight: node %q requires multi-tenant hardware VM safety on %q (%s)", n.ID, caps.Backend, caps.UnavailableReason)
			}
			return fmt.Errorf("local-shell: preflight: node %q requires multi_tenant_safe=true on runtime %q (trust_boundary=%q)", n.ID, caps.Backend, caps.TrustBoundary)
		}
	}
	return nil
}

func cellSpecFromStaticNode(n *eusocia.Node) (eusocia.CellSpec, error) {
	spec, _, err := cellSpecAndTrustFromStaticNode(n)
	return spec, err
}

func cellSpecAndTrustFromStaticNode(n *eusocia.Node) (eusocia.CellSpec, bool, error) {
	var spec eusocia.CellSpec
	requireMultiTenant := false
	for _, a := range n.Config {
		if a.Value.Kind != eusocia.ExprLiteral || a.Value.Literal == nil {
			continue
		}
		lit := a.Value.Literal
		switch a.Name {
		case "image":
			spec.Image = lit.String
		case "toolchain":
			spec.Toolchain = lit.String
		case "workspace":
			spec.Workspace = lit.String
		case "network":
			spec.Network.Mode = lit.String
		case "isolation":
			tier, terr := parseCellTier(lit.String)
			if terr != nil {
				return eusocia.CellSpec{}, false, terr
			}
			spec.MinimumTier = tier
			if strings.EqualFold(strings.TrimSpace(lit.String), "multi_tenant") {
				requireMultiTenant = true
			}
		case "multi_tenant":
			if lit.Bool {
				requireMultiTenant = true
				if spec.MinimumTier < eusocia.CellTierDedicatedVM {
					spec.MinimumTier = eusocia.CellTierDedicatedVM
				}
			}
		case "memory":
			spec.Limits.MemoryBytes = lit.Bytes
		case "pids":
			spec.Limits.MaxPIDs = lit.Int
		}
	}
	if n.Controls.Timeout != nil {
		spec.Limits.Timeout = *n.Controls.Timeout
	}
	return spec, requireMultiTenant, nil
}

func parseCellTier(raw string) (eusocia.CellTier, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "workspace", "t0":
		return eusocia.CellTierWorkspace, nil
	case "hardened", "t1":
		return eusocia.CellTierHardened, nil
	case "vm", "dedicated_vm", "multi_tenant", "t2":
		return eusocia.CellTierDedicatedVM, nil
	default:
		return 0, fmt.Errorf("local-shell: unknown isolation tier %q", raw)
	}
}

func (st *execState) registerCell(nodeID, imageDigest string, inst eusocia.CellInstance) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.activeCells == nil {
		st.activeCells = make(map[string]eusocia.CellInstance)
	}
	st.activeCells[nodeID] = inst
	if imageDigest != "" {
		if st.activeCellImages == nil {
			st.activeCellImages = make(map[string]string)
		}
		st.activeCellImages[nodeID] = imageDigest
		st.cellImages = append(st.cellImages, imageDigest)
	}
}

func (st *execState) cellForNode(nodeID string) eusocia.CellInstance {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.activeCells) == 0 {
		return nil
	}
	var bestPrefix string
	var best eusocia.CellInstance
	for prefix, inst := range st.activeCells {
		if nodeID == prefix || strings.HasPrefix(nodeID, prefix+".") {
			if len(prefix) > len(bestPrefix) {
				bestPrefix = prefix
				best = inst
			}
		}
	}
	return best
}

func (st *execState) cellImageForNode(nodeID string) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.activeCellImages) > 0 {
		var bestPrefix, best string
		for prefix, digest := range st.activeCellImages {
			if nodeID == prefix || strings.HasPrefix(nodeID, prefix+".") {
				if len(prefix) > len(bestPrefix) {
					bestPrefix = prefix
					best = digest
				}
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

func (st *execState) firstCellImageDigest() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.cellImages) == 0 {
		return ""
	}
	return st.cellImages[0]
}

func (st *execState) destroyCells() {
	st.mu.Lock()
	cells := make([]eusocia.CellInstance, 0, len(st.activeCells))
	for _, inst := range st.activeCells {
		cells = append(cells, inst)
	}
	st.activeCells = nil
	st.mu.Unlock()
	var firstErr error
	for _, inst := range cells {
		if inst != nil {
			if err := inst.Destroy(context.Background()); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr != nil {
		st.mu.Lock()
		if st.cellTeardownErr == nil {
			st.cellTeardownErr = firstErr
		}
		if st.firstErr == nil {
			st.firstErr = fmt.Errorf("local-shell: cell destroy: %w", firstErr)
		}
		st.mu.Unlock()
	}
}

func (st *execState) probeCells(ctx context.Context) (eusocia.CellCapabilities, error) {
	st.mu.Lock()
	if st.cellCaps != nil {
		caps := *st.cellCaps
		st.mu.Unlock()
		return caps, nil
	}
	st.mu.Unlock()
	caps, err := st.rt.Cells.Probe(ctx)
	if err != nil {
		return eusocia.CellCapabilities{}, err
	}
	st.mu.Lock()
	if st.cellCaps == nil {
		c := caps
		st.cellCaps = &c
	}
	st.mu.Unlock()
	return caps, nil
}

func execCellNode(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, envPairs []string, preds []predSnapshot) nodeResult {
	if ec.st == nil || ec.st.rt.Cells == nil {
		return infraResult(fmt.Errorf("local-shell: node %q: no CellRuntime configured", node.ID))
	}
	spec, requireMultiTenant, err := buildCellSpecAndTrust(ec, node)
	if err != nil {
		return infraResult(fmt.Errorf("local-shell: cell spec %q: %w", node.ID, err))
	}
	resolved, err := ec.st.rt.Cells.Resolve(attemptCtx, spec)
	if err != nil {
		return infraResult(fmt.Errorf("local-shell: cell resolve %q: %w", node.ID, err))
	}
	caps, err := ec.st.probeCells(attemptCtx)
	if err != nil {
		return infraResult(fmt.Errorf("local-shell: cell probe %q: %w", node.ID, err))
	}
	if uint8(resolved.Spec.MinimumTier) > caps.MaxTier {
		return infraResult(fmt.Errorf("local-shell: cell %q requires tier %d, max available %d", node.ID, resolved.Spec.MinimumTier, caps.MaxTier))
	}
	if (requireMultiTenant || (resolved.Spec.MinimumTier >= eusocia.CellTierDedicatedVM && caps.TrustBoundary != "")) && !caps.MultiTenantSafe {
		return infraResult(fmt.Errorf("local-shell: cell %q requires multi_tenant_safe=true on runtime %q", node.ID, caps.Backend))
	}

	var wsDigest string
	if ec.st.rt.WorkDir != "" {
		wsDigest = workspaceDigestForCell(ec.st.rt.WorkDir, ec.st.opts.WorkspaceDigestMode)
	}
	inst, err := ec.st.rt.Cells.Instantiate(attemptCtx, resolved, wsDigest)
	if err != nil {
		return infraResult(fmt.Errorf("local-shell: cell instantiate %q: %w", node.ID, err))
	}
	ec.st.registerCell(node.ID, resolved.ImageDigest, inst)

	if !hasNodeAttr(node, "command") && !hasNodeAttr(node, "argv") {
		// Scope-only cell/container wrapping child steps has no inline command.
		return nodeResult{
			status: statusOK,
			outputs: map[string]eusocia.Value{
				"ok":           boolVal(true),
				"cell_id":      strVal(inst.ID()),
				"image_digest": strVal(resolved.ImageDigest),
			},
		}
	}
	shellCmd, argv, cmdErr := commandForNode(ec, node, modeShell)
	if cmdErr != nil {
		return infraResult(cmdErr)
	}
	dir := workingDir(ec, node)
	stdin := stdinForNode(ec, node, preds)
	return execProcessInCell(attemptCtx, inst, node, shellCmd, argv, dir, envPairs, stdin)
}

func hasNodeAttr(node *eusocia.Node, name string) bool {
	if node == nil {
		return false
	}
	for _, a := range node.Config {
		if a.Name == name {
			return true
		}
	}
	return false
}

func buildCellSpecAndTrust(ec evalCtx, node *eusocia.Node) (eusocia.CellSpec, bool, error) {
	spec, requireMultiTenant, err := cellSpecAndTrustFromStaticNode(node)
	if err != nil {
		return eusocia.CellSpec{}, false, err
	}
	if v, ok, err := ec.attrString(node, "image"); err == nil && ok {
		spec.Image = v
	}
	if v, ok, err := ec.attrString(node, "toolchain"); err == nil && ok {
		spec.Toolchain = v
	}
	if v, ok, err := ec.attrString(node, "workspace"); err == nil && ok {
		spec.Workspace = v
	}
	if v, ok, err := ec.attrString(node, "network"); err == nil && ok {
		spec.Network.Mode = v
	}
	if v, ok, err := ec.attr(node, "network_allowlist"); err == nil && ok && v.Kind == eusocia.ValueList {
		for _, el := range v.List {
			if s := strings.TrimSpace(valueToString(el)); s != "" {
				spec.Network.Allowlist = append(spec.Network.Allowlist, s)
			}
		}
	}
	if v, ok, err := ec.attrString(node, "egress"); err == nil && ok {
		spec.Network.Gateway = v
	}
	if v, ok, err := ec.attrString(node, "gateway"); err == nil && ok && spec.Network.Gateway == "" {
		spec.Network.Gateway = v
	}
	if v, ok, err := ec.attr(node, "memory"); err == nil && ok {
		switch v.Kind {
		case eusocia.ValueInt:
			spec.Limits.MemoryBytes = v.Int
		case eusocia.ValueBytes:
			spec.Limits.MemoryBytes = v.Bytes
		}
	}
	if v, ok, err := ec.attr(node, "max_pids"); err == nil && ok && v.Kind == eusocia.ValueInt {
		spec.Limits.MaxPIDs = v.Int
	} else if v, ok, err := ec.attr(node, "pids"); err == nil && ok && v.Kind == eusocia.ValueInt {
		spec.Limits.MaxPIDs = v.Int
	}
	if v, ok, err := ec.attrString(node, "isolation"); err == nil && ok {
		tier, terr := parseCellTier(v)
		if terr != nil {
			return eusocia.CellSpec{}, false, terr
		}
		spec.MinimumTier = tier
		if strings.EqualFold(strings.TrimSpace(v), "multi_tenant") {
			requireMultiTenant = true
		}
	}
	if v, ok, err := ec.attr(node, "multi_tenant"); err == nil && ok && v.Kind == eusocia.ValueBool && v.Bool {
		requireMultiTenant = true
		if spec.MinimumTier < eusocia.CellTierDedicatedVM {
			spec.MinimumTier = eusocia.CellTierDedicatedVM
		}
	}
	if v, ok, err := ec.attr(node, "cpu"); err == nil && ok {
		switch v.Kind {
		case eusocia.ValueInt:
			spec.Limits.CPUMillis = v.Int * 1000
		case eusocia.ValueDecimal:
			var f float64
			if _, serr := fmt.Sscanf(v.Decimal, "%f", &f); serr == nil {
				spec.Limits.CPUMillis = int64(f * 1000)
			}
		}
	}
	if d := nodeTimeout(ec, node); d > 0 {
		spec.Limits.Timeout = d
	}
	if spec.Network.Mode == "" {
		spec.Network.Mode = "none"
	}
	appendArtifactMount := func(name, src string) {
		trimmed := strings.TrimSpace(src)
		if trimmed == "" {
			return
		}
		for _, existing := range spec.Artifacts {
			if existing.Source == trimmed {
				return
			}
		}
		spec.Artifacts = append(spec.Artifacts, eusocia.CellArtifactMount{
			Name:     name,
			Source:   trimmed,
			Target:   trimmed,
			ReadOnly: true,
		})
	}
	if v, ok, err := ec.attr(node, "artifacts"); err == nil && ok {
		for _, el := range v.List {
			appendArtifactMount("", valueToString(el))
		}
	}
	if v, ok, err := ec.attr(node, "inputs"); err == nil && ok && v.Kind == eusocia.ValueMap {
		for name, val := range v.Map {
			if val.Kind == eusocia.ValueArtifactRef || val.Kind == eusocia.ValuePath {
				appendArtifactMount(name, valueToString(val))
			}
		}
	}
	for _, b := range node.Inputs {
		if b.Value.Kind == eusocia.ExprLiteral && b.Value.Literal != nil &&
			(b.Value.Literal.Kind == eusocia.ValueArtifactRef || b.Value.Literal.Kind == eusocia.ValuePath) {
			appendArtifactMount(b.Port, valueToString(*b.Value.Literal))
		} else if b.Value.Kind == eusocia.ExprIdent || b.Value.Kind == eusocia.ExprPort {
			if resolved, rerr := ec.eval(b.Value); rerr == nil &&
				(resolved.Kind == eusocia.ValueArtifactRef || resolved.Kind == eusocia.ValuePath) {
				appendArtifactMount(b.Port, valueToString(resolved))
			}
		}
	}
	return spec, requireMultiTenant, nil
}

func execProcessInCell(ctx context.Context, inst eusocia.CellInstance, node *eusocia.Node, shellCmd string, argv []string, dir string, envPairs []string, stdin string) nodeResult {
	envMap := make(map[string]string, len(envPairs))
	for _, kv := range envPairs {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	var outBuf, errBuf bytes.Buffer
	streams := eusocia.CellStreams{
		Stdout: &outBuf,
		Stderr: &errBuf,
	}
	if stdin != "" {
		streams.Stdin = strings.NewReader(stdin)
	}
	cmd := eusocia.CellCommand{
		Argv:    argv,
		Command: shellCmd,
		Dir:     dir,
		Env:     envMap,
	}
	if node != nil && node.Controls.Timeout != nil {
		cmd.Timeout = *node.Controls.Timeout
	}
	exit, err := inst.Exec(ctx, cmd, streams)
	pr := procResult{
		stdout:   strings.TrimSpace(outBuf.String()),
		stderr:   strings.TrimSpace(errBuf.String()),
		exitCode: exit.Code,
	}
	switch {
	case ctx.Err() != nil:
		pr.status = statusCanceled
		pr.err = ctx.Err()
	case err != nil:
		pr.status = statusInfra
		pr.err = err
	case exit.Code != 0:
		pr.status = statusDomain
	default:
		pr.status = statusOK
	}
	outputs := processOutputs(pr)
	if snap, serr := inst.Snapshot(ctx); serr != nil {
		outputs["snapshot_error"] = strVal(serr.Error())
	} else if snap != "" {
		outputs["workspace_tree"] = strVal(snap)
	}
	res := nodeResult{status: pr.status, outputs: outputs}
	if d := processEvidence(pr); d != "" {
		res.evidence = []string{d}
	}
	if pr.status == statusInfra || pr.status == statusCanceled {
		res.err = pr.err
	}
	return res
}

func execOnceWithCache(attemptCtx, parentCtx context.Context, node *eusocia.Node, ec evalCtx, envPairs []string, secretsMap map[string]string, preds []predSnapshot) nodeResult {
	st := ec.st
	if st == nil || st.actionCache == nil || node.Controls.Cache == nil || st.opts.NoCache || len(secretsMap) > 0 || nodeHasSecrets(node) {
		return execOnce(attemptCtx, parentCtx, node, ec, envPairs, secretsMap, preds)
	}

	stepKey, treeDigest, envDigest, ok := computeStepCacheKey(ec, node, envPairs)
	if ok && !st.opts.RefreshCache {
		if cached, hit, err := st.actionCache.Get(stepKey); err == nil && hit {
			if st.rt.WorkDir == "" || st.actionCache.Restore(cached, st.rt.WorkDir) == nil {
				outputs := make(map[string]eusocia.Value, len(cached.Outputs))
				for k, v := range cached.Outputs {
					outputs[k] = v
				}
				return nodeResult{
					status:   statusOK,
					outputs:  outputs,
					cacheHit: true,
				}
			}
		}
	}

	res := execOnce(attemptCtx, parentCtx, node, ec, envPairs, secretsMap, preds)
	if ok && res.status == statusOK {
		outPaths := nodeCacheOutputPaths(ec, node)
		_ = st.actionCache.Put(stepKey, cache.CachedResult{
			NodeID:      node.ID,
			InputTree:   treeDigest,
			Environment: envDigest,
			Outputs:     res.outputs,
		}, st.rt.WorkDir, outPaths)
	}
	return res
}

func computeStepCacheKey(ec evalCtx, node *eusocia.Node, envPairs []string) (string, string, string, bool) {
	if node == nil || node.Controls.Cache == nil {
		return "", "", "", false
	}
	var wsDigest string
	if ec.st != nil && ec.st.rt.WorkDir != "" {
		var d string
		var err error
		if scoped := nodeCacheInputPaths(ec, node); len(scoped) > 0 {
			d, err = execution.ScopedPathsDigest(ec.st.rt.WorkDir, scoped, ec.st.opts.CacheDigestMode)
		} else {
			d, err = workspaceDigestForStepCache(ec.st.rt.WorkDir, ec.st.opts.WorkspaceDigestMode, ec.st.opts.CacheDigestMode)
		}
		if err != nil {
			return "", "", "", false
		}
		wsDigest = d
	}
	var resolvedKeys []string
	for _, kexpr := range node.Controls.Cache.Key {
		v, err := ec.eval(kexpr)
		if err != nil {
			return "", "", "", false
		}
		resolvedKeys = append(resolvedKeys, valueToString(v))
	}
	shellCmd, argv, _ := commandForNode(ec, node, modeShell)
	envMap := make(map[string]string, len(envPairs))
	for _, kv := range envPairs {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	params := make(map[string]string, len(ec.vars))
	for k, v := range ec.vars {
		params[k] = valueToString(v)
	}
	envDigest := execution.EnvironmentDigest(execution.EnvIdentityInput{
		TargetOS:        "local",
		CellImageDigest: ec.st.cellImageForNode(node.ID),
	})
	var adapterSHA256 string
	var adapterConfig map[string]eusocia.Value
	if ec.st != nil {
		if entry, ok := adapterEntryFor(ec.st, kindName(node), node.Kind.Dialect); ok {
			adapterSHA256 = entry.SHA256
			cfg := make(map[string]eusocia.Value)
			for _, a := range node.Config {
				if genericConfigAttrs[a.Name] || len(exprSecretNames(a.Value)) > 0 {
					continue
				}
				if v, evalErr := ec.eval(a.Value); evalErr == nil {
					cfg[a.Name] = v
				}
			}
			if len(cfg) > 0 {
				adapterConfig = cfg
			}
		}
	}
	key := execution.StepKey(execution.StepKeyInput{
		NodeSemantics:     node.Kind,
		Command:           shellCmd,
		Argv:              argv,
		WorkingDir:        workingDir(ec, node),
		Params:            params,
		Env:               envMap,
		InputTreeDigest:   wsDigest,
		EnvironmentDigest: envDigest,
		AdapterSHA256:     adapterSHA256,
		AdapterConfig:     adapterConfig,
		CacheKeys:         resolvedKeys,
	})
	return key, wsDigest, envDigest, true
}

func nodeHasSecrets(n *eusocia.Node) bool {
	if n == nil {
		return false
	}
	for _, a := range n.Config {
		if len(exprSecretNames(a.Value)) > 0 {
			return true
		}
	}
	for _, in := range n.Inputs {
		if len(exprSecretNames(in.Value)) > 0 {
			return true
		}
	}
	if n.Controls.Cache != nil {
		for _, k := range n.Controls.Cache.Key {
			if len(exprSecretNames(k)) > 0 {
				return true
			}
		}
	}
	return false
}

func nodeCacheOutputPaths(ec evalCtx, node *eusocia.Node) []string {
	var paths []string
	for _, out := range node.Outputs {
		if v, ok, err := ec.attrString(node, out.Name); err == nil && ok && v != "" {
			paths = append(paths, v)
		}
	}
	if v, ok, err := ec.attrString(node, "output"); err == nil && ok && v != "" {
		paths = append(paths, v)
	}
	if v, ok, err := ec.attr(node, "outputs"); err == nil && ok && v.Kind == eusocia.ValueMap {
		for _, mv := range v.Map {
			if s := valueToString(mv); s != "" {
				paths = append(paths, s)
			}
		}
	}
	return paths
}

func workspaceDigestForRun(workDir, mode string) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", nil
	}
	if strings.TrimSpace(mode) == "" {
		mode = execution.WorkspaceDigestAuto
	}
	return execution.WorkspaceDigestWithMode(workDir, mode)
}

func workspaceDigestForCell(workDir, mode string) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case execution.WorkspaceDigestNone, "off":
		return ""
	case execution.WorkspaceDigestFull, execution.WorkspaceDigestStat, execution.WorkspaceDigestGit:
		d, _ := execution.WorkspaceDigestWithMode(workDir, m)
		return d
	default:
		if d, err := execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestGit); err == nil && d != "" {
			return d
		}
		d, _ := execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestStat)
		return d
	}
}

func workspaceDigestForStepCache(workDir, wsMode, cacheMode string) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", nil
	}
	switch strings.ToLower(strings.TrimSpace(wsMode)) {
	case execution.WorkspaceDigestNone, "off":
		return "", nil
	case execution.WorkspaceDigestFull:
		return execution.WorkspaceDigest(workDir)
	case execution.WorkspaceDigestStat:
		return execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestStat)
	case execution.WorkspaceDigestGit:
		return execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestGit)
	}
	if d, err := execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestGit); err == nil && d != "" {
		return d, nil
	}
	if strings.EqualFold(strings.TrimSpace(cacheMode), execution.WorkspaceDigestStat) {
		return execution.WorkspaceDigestWithMode(workDir, execution.WorkspaceDigestStat)
	}
	return execution.WorkspaceDigestBounded(workDir, 1<<20)
}

func nodeCacheInputPaths(ec evalCtx, node *eusocia.Node) []string {
	var paths []string
	if v, ok, err := ec.attr(node, "artifacts"); err == nil && ok {
		for _, el := range v.List {
			if s := strings.TrimSpace(valueToString(el)); s != "" {
				paths = append(paths, s)
			}
		}
	}
	if v, ok, err := ec.attr(node, "inputs"); err == nil && ok && v.Kind == eusocia.ValueMap {
		for _, val := range v.Map {
			if val.Kind == eusocia.ValueArtifactRef || val.Kind == eusocia.ValuePath {
				if s := strings.TrimSpace(valueToString(val)); s != "" {
					paths = append(paths, s)
				}
			}
		}
	}
	for _, b := range node.Inputs {
		switch b.Value.Kind {
		case eusocia.ExprLiteral:
			if b.Value.Literal != nil && (b.Value.Literal.Kind == eusocia.ValueArtifactRef || b.Value.Literal.Kind == eusocia.ValuePath) {
				if s := strings.TrimSpace(valueToString(*b.Value.Literal)); s != "" {
					paths = append(paths, s)
				}
			}
		case eusocia.ExprIdent, eusocia.ExprPort:
			if resolved, err := ec.eval(b.Value); err == nil && (resolved.Kind == eusocia.ValueArtifactRef || resolved.Kind == eusocia.ValuePath) {
				if s := strings.TrimSpace(valueToString(resolved)); s != "" {
					paths = append(paths, s)
				}
			}
		}
	}
	return paths
}
