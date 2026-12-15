package dataset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
)

func TestLoadManifestTSVAndRequiredCols(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "reads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "reads", "s1_R1.fastq.gz"), []byte("fq1"), 0o644); err != nil {
		t.Fatal(err)
	}
	tsv := "sample\tr1\ttissue\ns1\treads/s1_R1.fastq.gz\tlung\n"
	if err := os.WriteFile(filepath.Join(ws, "samples.tsv"), []byte(tsv), 0o644); err != nil {
		t.Fatal(err)
	}

	rows, err := LoadManifest(ws, "samples.tsv", 0, []string{"sample", "r1"})
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1", len(rows))
	}
	row := rows[0].Map
	if row["id"].String != "s1" || row["tissue"].String != "lung" {
		t.Fatalf("unexpected row fields: %+v", row)
	}
	if row["r1"].Kind != eusocia.ValueArtifactRef || row["r1"].ArtifactRef != "reads/s1_R1.fastq.gz" {
		t.Fatalf("expected ValueArtifactRef for r1, got %+v", row["r1"])
	}

	if _, err := LoadManifest(ws, "samples.tsv", 0, []string{"missing_col"}); err == nil {
		t.Fatal("expected error for missing required column")
	}
	if _, err := LoadManifest(ws, "../escape.tsv", 0, nil); err == nil {
		t.Fatal("expected error for workdir escape")
	}
}

func TestLoadFilePairsAndMissingMateFailure(t *testing.T) {
	ws := t.TempDir()
	readsDir := filepath.Join(ws, "reads")
	if err := os.MkdirAll(readsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a_R1.fastq.gz", "a_R2.fastq.gz", "b_R1.fastq.gz", "b_R2.fastq.gz"} {
		if err := os.WriteFile(filepath.Join(readsDir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	pairs, err := LoadFilePairs(ws, "reads/*_R{1,2}.fastq.gz")
	if err != nil {
		t.Fatalf("LoadFilePairs: %v", err)
	}
	if len(pairs) != 2 {
		t.Fatalf("len(pairs) = %d, want 2", len(pairs))
	}
	if pairs[0].Map["id"].String != "a" || pairs[0].Map["r1"].ArtifactRef != "reads/a_R1.fastq.gz" || pairs[0].Map["r2"].ArtifactRef != "reads/a_R2.fastq.gz" {
		t.Fatalf("unexpected pair[0]: %+v", pairs[0].Map)
	}

	// Remove one mate and ensure fail-closed behavior.
	if err := os.Remove(filepath.Join(readsDir, "b_R2.fastq.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFilePairs(ws, "reads/*_R{1,2}.fastq.gz"); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("expected incomplete pair error, got %v", err)
	}
}
