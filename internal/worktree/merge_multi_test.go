package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeWorkingStatesMergesMultipleReposCleanly(t *testing.T) {
	repoA := newMergeFixture(t, "a1")
	repoB := newMergeFixture(t, "b1")

	reviewTestWrite(t, filepath.Join(repoA["a1"], "f.txt"), "A\nb\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(repoA["a1"], "added-a.txt"), "hello-a\n")
	reviewTestWrite(t, filepath.Join(repoB["b1"], "f.txt"), "a\nb\nc\nd\ne\nf\nG\n")
	reviewTestWrite(t, filepath.Join(repoB["b1"], "added-b.txt"), "hello-b\n")

	err := MergeWorkingStates([]WorkingStateMerge{
		{DstDir: repoA["repo"], SrcDirs: []string{repoA["a1"]}},
		{DstDir: repoB["repo"], SrcDirs: []string{repoB["b1"]}},
	})
	if err != nil {
		t.Fatalf("MergeWorkingStates failed: %v", err)
	}

	gotA, err := os.ReadFile(filepath.Join(repoA["repo"], "f.txt"))
	if err != nil || string(gotA) != "A\nb\nc\nd\ne\nf\ng\n" {
		t.Fatalf("repoA f.txt = %q (err=%v)", string(gotA), err)
	}
	gotAddedA, err := os.ReadFile(filepath.Join(repoA["repo"], "added-a.txt"))
	if err != nil || string(gotAddedA) != "hello-a\n" {
		t.Fatalf("repoA added-a.txt = %q (err=%v)", string(gotAddedA), err)
	}
	gotB, err := os.ReadFile(filepath.Join(repoB["repo"], "f.txt"))
	if err != nil || string(gotB) != "a\nb\nc\nd\ne\nf\nG\n" {
		t.Fatalf("repoB f.txt = %q (err=%v)", string(gotB), err)
	}
	gotAddedB, err := os.ReadFile(filepath.Join(repoB["repo"], "added-b.txt"))
	if err != nil || string(gotAddedB) != "hello-b\n" {
		t.Fatalf("repoB added-b.txt = %q (err=%v)", string(gotAddedB), err)
	}
}

func TestMergeWorkingStatesRollsBackAllReposOnConflict(t *testing.T) {
	repoA := newMergeFixture(t, "a1")
	repoB := newMergeFixture(t, "b1")

	origA := "a\nb\nc\nd\ne\nf\ng\n"
	origB := "a\nb\nLOCAL\nd\ne\nf\ng\n"
	reviewTestWrite(t, filepath.Join(repoB["repo"], "f.txt"), origB)
	reviewTestWrite(t, filepath.Join(repoA["a1"], "f.txt"), "A\nb\nc\nd\ne\nf\ng\n")
	reviewTestWrite(t, filepath.Join(repoA["a1"], "new-a.txt"), "should-rollback\n")
	reviewTestWrite(t, filepath.Join(repoB["b1"], "f.txt"), "a\nb\nCONFLICT\nd\ne\nf\ng\n")

	err := MergeWorkingStates([]WorkingStateMerge{
		{DstDir: repoA["repo"], SrcDirs: []string{repoA["a1"]}},
		{DstDir: repoB["repo"], SrcDirs: []string{repoB["b1"]}},
	})
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got %v", err)
	}

	gotA, readErr := os.ReadFile(filepath.Join(repoA["repo"], "f.txt"))
	if readErr != nil || string(gotA) != origA {
		t.Fatalf("repoA must roll back atomically on repoB conflict: got %q (err=%v)", string(gotA), readErr)
	}
	if _, statErr := os.Stat(filepath.Join(repoA["repo"], "new-a.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("repoA untracked file must be rolled back on conflict, statErr=%v", statErr)
	}
	gotB, readErr := os.ReadFile(filepath.Join(repoB["repo"], "f.txt"))
	if readErr != nil || string(gotB) != origB {
		t.Fatalf("repoB must keep original content on conflict: got %q (err=%v)", string(gotB), readErr)
	}
}

func TestMergeWorkingStatesRejectsDuplicateTargetDir(t *testing.T) {
	repoA := newMergeFixture(t, "a1", "a2")
	err := MergeWorkingStates([]WorkingStateMerge{
		{DstDir: repoA["repo"], SrcDirs: []string{repoA["a1"]}},
		{DstDir: repoA["repo"], SrcDirs: []string{repoA["a2"]}},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate merge target") {
		t.Fatalf("expected duplicate merge target error, got %v", err)
	}
}
