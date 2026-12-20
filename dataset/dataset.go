// Package dataset loads typed tabular manifests (TSV/CSV/JSONL) and
// paired/globbed input file collections at execution time without running any
// shell commands or polluting pure compile-time checks.
package dataset

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
)

var maxManifestBytes int64 = 32 << 20
var maxManifestRows = 250000
func resolveSafePath(workDir, relPath string) (string, string, error) {
	cleaned := strings.TrimSpace(relPath)
	if cleaned == "" {
		return "", "", fmt.Errorf("dataset: path is required")
	}
	if strings.TrimSpace(workDir) == "" {
		abs, err := filepath.Abs(cleaned)
		if err != nil {
			return "", "", fmt.Errorf("dataset: resolve %q: %w", relPath, err)
		}
		return filepath.Dir(abs), abs, nil
	}
	rootAbs, err := filepath.Abs(workDir)
	if err != nil {
		return "", "", fmt.Errorf("dataset: abs workdir %q: %w", workDir, err)
	}
	if r, rerr := filepath.EvalSymlinks(rootAbs); rerr == nil {
		rootAbs = r
	} else if _, statErr := os.Lstat(rootAbs); statErr == nil {
		return "", "", fmt.Errorf("dataset: resolve workdir symlinks %q: %w", workDir, rerr)
	}
	target := cleaned
	if !filepath.IsAbs(target) {
		target = filepath.Join(rootAbs, cleaned)
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", "", fmt.Errorf("dataset: resolve %q: %w", relPath, err)
	}
	if r, rerr := filepath.EvalSymlinks(targetAbs); rerr == nil {
		targetAbs = r
	} else {
		// Permit a missing ordinary target, but never treat a dangling symlink
		// (including one in a parent component) as an unresolved safe path.
		for p := targetAbs; ; p = filepath.Dir(p) {
			if _, lerr := os.Lstat(p); lerr == nil {
				if info, _ := os.Lstat(p); info != nil && info.Mode()&os.ModeSymlink != 0 {
					return "", "", fmt.Errorf("dataset: resolve path symlinks %q: %w", relPath, rerr)
				}
			}
			if p == rootAbs || filepath.Dir(p) == p { break }
		}
	}
	if targetAbs != rootAbs && !strings.HasPrefix(targetAbs, rootAbs+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("dataset: path %q escapes workdir %q", relPath, workDir)
	}
	return rootAbs, targetAbs, nil
}

// LoadManifest reads a delimited sample sheet (.tsv, .csv, .txt) or JSONL
// file safely rooted under workDir and returns one ValueMap per row.
func LoadManifest(workDir, relPath string, delimiter rune, requiredCols []string) ([]eusocia.Value, error) {
	rootAbs, absPath, err := resolveSafePath(workDir, relPath)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(absPath))
	if ext == ".jsonl" || ext == ".ndjson" {
		return loadJSONLManifest(rootAbs, absPath, requiredCols)
	}
	if delimiter == 0 {
		switch ext {
		case ".csv":
			delimiter = ','
		default:
			delimiter = '\t'
		}
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("dataset: open manifest %q: %w", relPath, err)
	}
	defer f.Close()

	limited := &io.LimitedReader{R: f, N: maxManifestBytes + 1}
	cr := csv.NewReader(limited)
	cr.Comma = delimiter
	cr.Comment = '#'
	cr.TrimLeadingSpace = true
	cr.FieldsPerRecord = 0

	headers, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("dataset: read manifest header %q: %w", relPath, err)
	}
	seen := make(map[string]bool, len(headers))
	for i := range headers {
		h := strings.TrimSpace(headers[i])
		if h == "" {
			return nil, fmt.Errorf("dataset: manifest %q has empty column header at index %d", relPath, i)
		}
		if seen[h] {
			return nil, fmt.Errorf("dataset: manifest %q has duplicate column header %q", relPath, h)
		}
		seen[h] = true
		headers[i] = h
	}
	for _, req := range requiredCols {
		req = strings.TrimSpace(req)
		if req != "" && !seen[req] {
			return nil, fmt.Errorf("dataset: manifest %q missing required column %q", relPath, req)
		}
	}

	var rows []eusocia.Value
	for rowNum := 2; ; rowNum++ {
		rec, rerr := cr.Read()
		if rerr == io.EOF {
			if limited.N == 0 { return nil, fmt.Errorf("dataset: manifest %q exceeds %d bytes", relPath, maxManifestBytes) }
			break
		}
		if rerr != nil {
			return nil, fmt.Errorf("dataset: manifest %q row %d: %w", relPath, rowNum, rerr)
		}
		if len(rec) != len(headers) {
			return nil, fmt.Errorf("dataset: manifest %q row %d has %d columns, want %d", relPath, rowNum, len(rec), len(headers))
		}
		if len(rows) >= maxManifestRows {
			return nil, fmt.Errorf("dataset: manifest %q exceeds %d rows", relPath, maxManifestRows)
		}
		m := make(map[string]eusocia.Value, len(headers)+1)
		for i, h := range headers {
			val := strings.TrimSpace(rec[i])
			m[h] = classifyCellValue(rootAbs, h, val)
		}
		if _, hasID := m["id"]; !hasID {
			if s, ok := m["sample"]; ok {
				m["id"] = s
			}
		}
		rows = append(rows, eusocia.Value{Kind: eusocia.ValueMap, Map: m})
	}
	return rows, nil
}

func loadJSONLManifest(rootAbs, absPath string, requiredCols []string) ([]eusocia.Value, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("dataset: open jsonl %q: %w", absPath, err)
	}
	defer f.Close()

	var rows []eusocia.Value
	scanner := bufio.NewScanner(io.LimitReader(f, maxManifestBytes+1))
	scanner.Buffer(make([]byte, 0, 64*1024), int(maxManifestBytes)+1)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		if len(rows) >= maxManifestRows { return nil, fmt.Errorf("dataset: jsonl %q exceeds %d rows", absPath, maxManifestRows) }
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return nil, fmt.Errorf("dataset: jsonl line %d: %w", lineNo, err)
		}
		for _, req := range requiredCols {
			if _, ok := raw[req]; !ok {
				return nil, fmt.Errorf("dataset: jsonl line %d missing required key %q", lineNo, req)
			}
		}
		m := make(map[string]eusocia.Value, len(raw))
		for k, v := range raw {
			switch tv := v.(type) {
			case string:
				m[k] = classifyCellValue(rootAbs, k, tv)
			case bool:
				m[k] = eusocia.Value{Kind: eusocia.ValueBool, Bool: tv}
			case float64:
				if float64(int64(tv)) == tv {
					m[k] = eusocia.Value{Kind: eusocia.ValueInt, Int: int64(tv)}
				} else {
					m[k] = eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: fmt.Sprintf("%g", tv)}
				}
			default:
				m[k] = eusocia.Value{Kind: eusocia.ValueString, String: fmt.Sprint(v)}
			}
		}
		rows = append(rows, eusocia.Value{Kind: eusocia.ValueMap, Map: m})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("dataset: read jsonl %q: %w", absPath, err)
	}
	if st, err := f.Stat(); err == nil && st.Size() > maxManifestBytes {
		return nil, fmt.Errorf("dataset: jsonl %q exceeds %d bytes", absPath, maxManifestBytes)
	}
	return rows, nil
}

func classifyCellValue(rootAbs, key, val string) eusocia.Value {
	lower := strings.ToLower(key)
	if strings.Contains(lower, "fastq") || strings.Contains(lower, "bam") ||
		strings.Contains(lower, "cram") || strings.Contains(lower, "vcf") ||
		strings.Contains(lower, "parquet") || strings.Contains(lower, "safetensors") ||
		strings.HasSuffix(lower, "_path") || lower == "path" || lower == "reads" ||
		lower == "r1" || lower == "r2" || lower == "reads_1" || lower == "reads_2" {
		if val != "" {
			if !filepath.IsAbs(val) && rootAbs != "" {
				candidate := filepath.Join(rootAbs, val)
				clean, err := filepath.Abs(candidate)
				if err != nil || !withinRoot(rootAbs, clean) { return eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: val} }
				if resolved, err := filepath.EvalSymlinks(clean); err == nil && withinRoot(rootAbs, resolved) {
					return eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: filepath.ToSlash(val)}
				}
			}
			return eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: val}
		}
	}
	return eusocia.Value{Kind: eusocia.ValueString, String: val}
}

var bracePairRE = regexp.MustCompile(`\{([^,}]+),([^,}]+)\}`)

// LoadFilePairs resolves paired or single-file glob patterns (e.g.
// "reads/*_R{1,2}.fastq.gz" or "shards/*.parquet") relative to workDir and
// returns deterministic ValueMap entries ({id, r1, r2, path, files}).
// Paired patterns fail closed when one mate is missing.
func LoadFilePairs(workDir, pattern string) ([]eusocia.Value, error) {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return nil, fmt.Errorf("dataset: file_pairs pattern is required")
	}
	root := strings.TrimSpace(workDir)
	if root == "" {
		root = "."
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("dataset: abs workdir: %w", err)
	}

	if loc := bracePairRE.FindStringSubmatchIndex(pat); loc != nil {
		mate1Tok := pat[loc[2]:loc[3]]
		mate2Tok := pat[loc[4]:loc[5]]
		prefix := pat[:loc[0]]
		suffix := pat[loc[1]:]

		p1 := prefix + mate1Tok + suffix
		p2 := prefix + mate2Tok + suffix

		m1Files, err := globWithin(rootAbs, p1)
		if err != nil {
			return nil, err
		}
		m2Files, err := globWithin(rootAbs, p2)
		if err != nil {
			return nil, err
		}

		type pairEntry struct {
			r1 string
			r2 string
		}
		byID := map[string]*pairEntry{}
		extractStem := func(rel string, tok string) string {
			base := filepath.ToSlash(rel)
			afterGlob := filepath.ToSlash(prefix)
			if idx := strings.LastIndexAny(afterGlob, "/*?]"); idx >= 0 {
				afterGlob = afterGlob[idx+1:]
			}
			tail := afterGlob + tok + filepath.ToSlash(suffix)
			if idx := strings.LastIndex(base, tail); idx >= 0 {
				stem := strings.TrimRight(base[:idx], "_-.")
				return filepath.Base(stem)
			}
			fallbackTail := tok + filepath.ToSlash(suffix)
			if idx := strings.LastIndex(base, fallbackTail); idx >= 0 {
				stem := strings.TrimRight(base[:idx], "_-.")
				return filepath.Base(stem)
			}
			return strings.TrimSuffix(filepath.Base(base), filepath.Ext(base))
		}
		for _, f := range m1Files {
			id := extractStem(f, mate1Tok)
			e := byID[id]
			if e == nil {
				e = &pairEntry{}
				byID[id] = e
			}
			if e.r1 != "" {
				return nil, fmt.Errorf("dataset: duplicate mate %q for sample %q", mate1Tok, id)
			}
			e.r1 = f
		}
		for _, f := range m2Files {
			id := extractStem(f, mate2Tok)
			e := byID[id]
			if e == nil {
				e = &pairEntry{}
				byID[id] = e
			}
			if e.r2 != "" {
				return nil, fmt.Errorf("dataset: duplicate mate %q for sample %q", mate2Tok, id)
			}
			e.r2 = f
		}

		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)

		out := make([]eusocia.Value, 0, len(ids))
		for _, id := range ids {
			pair := byID[id]
			if pair.r1 == "" || pair.r2 == "" {
				return nil, fmt.Errorf("dataset: incomplete file pair for %q (r1=%q, r2=%q)", id, pair.r1, pair.r2)
			}
			filesVal := eusocia.Value{
				Kind: eusocia.ValueList,
				List: []eusocia.Value{
					{Kind: eusocia.ValueArtifactRef, ArtifactRef: pair.r1},
					{Kind: eusocia.ValueArtifactRef, ArtifactRef: pair.r2},
				},
			}
			out = append(out, eusocia.Value{
				Kind: eusocia.ValueMap,
				Map: map[string]eusocia.Value{
					"id":    {Kind: eusocia.ValueString, String: id},
					"r1":    {Kind: eusocia.ValueArtifactRef, ArtifactRef: pair.r1},
					"r2":    {Kind: eusocia.ValueArtifactRef, ArtifactRef: pair.r2},
					"path":  {Kind: eusocia.ValueArtifactRef, ArtifactRef: pair.r1},
					"files": filesVal,
				},
			})
		}
		return out, nil
	}

	files, err := globWithin(rootAbs, pat)
	if err != nil {
		return nil, err
	}
	out := make([]eusocia.Value, 0, len(files))
	for _, rel := range files {
		base := filepath.Base(rel)
		id := strings.TrimSuffix(base, filepath.Ext(base))
		out = append(out, eusocia.Value{
			Kind: eusocia.ValueMap,
			Map: map[string]eusocia.Value{
				"id":   {Kind: eusocia.ValueString, String: id},
				"path": {Kind: eusocia.ValueArtifactRef, ArtifactRef: rel},
				"files": {
					Kind: eusocia.ValueList,
					List: []eusocia.Value{{Kind: eusocia.ValueArtifactRef, ArtifactRef: rel}},
				},
			},
		})
	}
	return out, nil
}

// LoadGlob matches single files relative to workDir, sorted lexicographically.
func LoadGlob(workDir, pattern string) ([]eusocia.Value, error) {
	root := strings.TrimSpace(workDir)
	if root == "" {
		root = "."
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("dataset: abs workdir: %w", err)
	}
	files, err := globWithin(rootAbs, pattern)
	if err != nil {
		return nil, err
	}
	out := make([]eusocia.Value, 0, len(files))
	for _, rel := range files {
		out = append(out, eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: rel})
	}
	return out, nil
}

func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func globWithin(rootAbs, pattern string) ([]string, error) {
	var err error
	rootAbs, err = filepath.Abs(rootAbs)
	if err != nil { return nil, err }
	rootAbs, err = filepath.EvalSymlinks(rootAbs)
	if err != nil { return nil, fmt.Errorf("dataset: resolve workdir %q: %w", rootAbs, err) }
	pat := filepath.Clean(pattern)
	if filepath.IsAbs(pat) || pat == ".." || strings.HasPrefix(pat, ".."+string(os.PathSeparator)) {
		return nil, fmt.Errorf("dataset: pattern %q must stay inside workdir", pattern)
	}
	matches, err := filepath.Glob(filepath.Join(rootAbs, pat))
	if err != nil {
		return nil, fmt.Errorf("dataset: glob %q: %w", pattern, err)
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		resolved, err := filepath.EvalSymlinks(m)
		if err != nil || !withinRoot(rootAbs, resolved) { continue }
		rel, rerr := filepath.Rel(rootAbs, m)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}
		out = append(out, filepath.ToSlash(rel))
	}
	sort.Strings(out)
	return out, nil
}
