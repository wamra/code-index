package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/summarizetest"
)

func TestStatusAndDoctorReportTheSummaryCache(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	mustOK(t, "summarize", "--quiet")
	cache := filepath.Join(filepath.Dir(e.cfgPath), "cache.db")

	var doc struct {
		Indexes []struct {
			SummaryCache struct {
				Path, State string
				Rows        int
				LastRun     *cacheRun `json:"last_run"`
			} `json:"summary_cache"`
		}
	}
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	c := doc.Indexes[0].SummaryCache
	if c.Path != cache || c.State != "ok" || c.Rows == 0 || c.LastRun == nil || c.LastRun.Misses != int(srv.Calls.Load()) {
		t.Errorf("status: %+v %+v", c, c.LastRun)
	}
	if out := mustOK(t, "status"); !strings.Contains(out, "summary cache  "+cache) {
		t.Errorf("status:\n%s", out)
	}
	if out := mustOKOrFail(t, "doctor"); !strings.Contains(out, "summary cache") || !strings.Contains(out, cache) {
		t.Errorf("doctor:\n%s", out)
	}
	t.Setenv("CODE_INDEX_SUMMARY_CACHE", "off")
	if out := mustOK(t, "status"); !strings.Contains(out, "summary cache  off") {
		t.Errorf("status with the cache off:\n%s", out)
	}
}
