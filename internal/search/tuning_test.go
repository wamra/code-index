package search

import (
	"testing"

	"github.com/wamra/code-index/internal/config"
)

func TestTuningDefaultsAreTheBuiltInNumbers(t *testing.T) {
	d := config.SearchConfig{}.Resolved()
	if got := candidates(d, 10); got != 30 {
		t.Errorf("candidates(k=10) = %d, want 30", got)
	}
	if got := candidates(d, 20); got != 60 {
		t.Errorf("candidates(k=20) = %d, want 60", got)
	}
	if got := knnCandidates(d, 30, false); got != 30 {
		t.Errorf("knn without a path filter = %d", got)
	}
	if got := knnCandidates(d, 30, true); got != 150 {
		t.Errorf("knn with a path filter = %d, want 150", got)
	}
	if got := knnCandidates(d, 500, true); got != 1000 {
		t.Errorf("knn cap = %d, want 1000", got)
	}
}

func TestTuningKnobsReachTheCounts(t *testing.T) {
	c := config.SearchConfig{CandidateMultiplier: 2, MinCandidates: 7, PathFilterMultiplier: 4, PathFilterMax: 50}.Resolved()
	if got := candidates(c, 3); got != 7 {
		t.Errorf("min_candidates: %d", got)
	}
	if got := candidates(c, 10); got != 20 {
		t.Errorf("candidate_multiplier: %d", got)
	}
	if got := knnCandidates(c, 20, true); got != 50 {
		t.Errorf("path_filter_max: %d", got)
	}
	if got := knnCandidates(c, 10, true); got != 40 {
		t.Errorf("path_filter_multiplier: %d", got)
	}
}
