package summarizetest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func chat(t *testing.T, srv *Server, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(srv.URL+"/api/chat", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	var out struct {
		Message struct{ Role, Content string } `json:"message"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("reply %s: %v", b, err)
	}
	if out.Message.Role != "assistant" {
		t.Errorf("role = %q", out.Message.Role)
	}
	return resp.StatusCode, out.Message.Content
}

func request(system, user string) string {
	b, _ := json.Marshal(map[string]any{"messages": []map[string]string{
		{"role": "system", "content": system}, {"role": "user", "content": user},
	}})
	return string(b)
}

func TestDefaultReplyNamesWhatWasAsked(t *testing.T) {
	srv := New("m")
	defer srv.Close()
	for user, want := range map[string]string{
		"Kind: function\nName: Get-Widget\nFile: a.ps1": "Does the thing described by Get-Widget.",
		"File: lib/b.sh\nsome text":                     "Does the thing described by lib/b.sh.",
		"nothing to go by":                              "Does the thing described by the code.",
	} {
		if status, text := chat(t, srv, request("sys", user)); status != 200 || text != want {
			t.Errorf("user %q: %d %q, want %q", user, status, text, want)
		}
	}
	if srv.Calls.Load() != 3 || len(srv.Users()) != 3 {
		t.Errorf("calls %d, users %v", srv.Calls.Load(), srv.Users())
	}
}

func TestReplyHookDownAndBadRequests(t *testing.T) {
	srv := New("m1", "m2")
	defer srv.Close()
	onCall := 0
	srv.OnCall = func() { onCall++ }
	srv.Reply = func(system, user string) (string, int) {
		if user == "refuse" {
			return "", http.StatusTooManyRequests
		}
		return system + "|" + user, 0
	}
	if status, text := chat(t, srv, request("S", "U")); status != 200 || text != "S|U" {
		t.Errorf("reply hook: %d %q", status, text)
	}
	if status, _ := chat(t, srv, request("S", "refuse")); status != http.StatusTooManyRequests {
		t.Errorf("refusal status = %d", status)
	}
	if status, _ := chat(t, srv, `{not json`); status != http.StatusBadRequest {
		t.Errorf("malformed body status = %d", status)
	}
	srv.Down.Store(true)
	if status, _ := chat(t, srv, request("S", "later")); status != http.StatusServiceUnavailable {
		t.Errorf("down status = %d", status)
	}
	// every request is a call; only the ones that were parsed are remembered
	if srv.Calls.Load() != 4 || onCall != 4 {
		t.Errorf("calls %d, OnCall ran %d times; want 4", srv.Calls.Load(), onCall)
	}
	if got := srv.Users(); len(got) != 2 || got[0] != "U" || got[1] != "refuse" {
		t.Errorf("users = %v", got)
	}

	resp, err := http.Get(srv.URL + "/api/tags")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tg struct {
		Models []struct{ Name string } `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tg); err != nil || len(tg.Models) != 2 || tg.Models[1].Name != "m2" {
		t.Errorf("tags = %+v (%v)", tg, err)
	}
}

func TestWarmUpRequestsAreCountedApartAndLoadTheModel(t *testing.T) {
	srv := New("m")
	defer srv.Close()
	ps := func() []string {
		resp, err := http.Get(srv.URL + "/api/ps")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Models []struct{ Name string } `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, m := range out.Models {
			names = append(names, m.Name)
		}
		return names
	}
	if got := ps(); len(got) != 1 || got[0] != "m" {
		t.Fatalf("by default every listed model is loaded: %v", got)
	}
	srv.SetLoaded()
	if got := ps(); len(got) != 0 {
		t.Fatalf("SetLoaded(): %v", got)
	}
	if status, _ := chat(t, srv, `{"model":"m","messages":[]}`); status != 200 {
		t.Fatalf("warm-up status %d", status)
	}
	if srv.Warms.Load() != 1 || srv.Calls.Load() != 0 || len(srv.Users()) != 0 {
		t.Errorf("warms %d, calls %d, users %v: a warm-up is no call", srv.Warms.Load(), srv.Calls.Load(), srv.Users())
	}
	if got := ps(); len(got) != 1 || got[0] != "m" || srv.Ps.Load() != 3 {
		t.Errorf("after the warm-up: %v, ps requests %d", got, srv.Ps.Load())
	}
}
