package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
)

// Scenarios of features/model_readiness.feature that belong to the drivers and
// to the check (Prepare and Gate).

// ---- steps ----

func whenAskedWhetherReady(t *testing.T, r Readier) State {
	t.Helper()
	st, err := r.Ready(context.Background())
	if err != nil {
		t.Fatalf("Ready returned %v", err)
	}
	return st
}

func thenState(t *testing.T, got, want State) {
	t.Helper()
	if got != want {
		t.Errorf("the state is %v, want %v", got, want)
	}
}

// thenNothingWasSentToTheModel: only reads (GET) reached the server.
func thenNothingWasSentToTheModel(t *testing.T, rs *readyServer) {
	t.Helper()
	if n := rs.count("POST"); n != 0 {
		t.Errorf("%d request(s) that could send text were made: %s", n, rs.paths())
	}
}

// ---- scenarios ----

func TestBDDReadinessDrivers(t *testing.T) {
	t.Run("S-ready-01 Ollama reports the state of its model", func(t *testing.T) {
		for _, tc := range []struct {
			situation string
			routes    map[string][2]string
			want      State
		}{
			{"the model is installed and loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", psGemma}}, Ready},
			{"the model is installed, not loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", `{"models":[]}`}}, Cold},
			{"another model is loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", `{"models":[{"name":"x:1","model":"x:1"}]}`}}, Cold},
			{"the model is not installed", map[string][2]string{"GET /api/tags": {"200", `{"models":[]}`}}, Missing},
			{"the loaded list cannot be read", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"500", ""}}, Ready},
			{"the model list answers 500", map[string][2]string{"GET /api/tags": {"500", ""}}, Down},
		} {
			t.Run(tc.situation, func(t *testing.T) {
				rs := newReadyServer(t, tc.routes)
				thenState(t, whenAskedWhetherReady(t, ollamaSum(t, rs.URL, "gemma4:e4b")), tc.want)
				thenState(t, whenAskedWhetherReady(t, ollamaEmb(t, rs.URL, "gemma4:e4b").(Readier)), tc.want)
				thenNothingWasSentToTheModel(t, rs)
			})
		}
	})

	t.Run("S-ready-02 LM Studio reports the state of its model", func(t *testing.T) {
		for _, tc := range []struct {
			situation, listing string
			want               State
		}{
			{"the model is loaded", `{"models":[{"key":"qwen/q3","loaded_instances":[{"id":"qwen/q3"}]}]}`, Ready},
			{"the model is not loaded", `{"models":[{"key":"qwen/q3","loaded_instances":[]}]}`, Cold},
			{"the model is absent", `{"models":[{"key":"other","loaded_instances":[]}]}`, Missing},
		} {
			t.Run(tc.situation, func(t *testing.T) {
				rs := newReadyServer(t, lmRoutes(tc.listing))
				thenState(t, whenAskedWhetherReady(t, openaiSum(t, rs.URL, "qwen/q3", "")), tc.want)
				thenState(t, whenAskedWhetherReady(t, openaiEmb(t, rs.URL+"/v1", EmbedConfig{Model: "qwen/q3"}).(Readier)), tc.want)
				thenNothingWasSentToTheModel(t, rs)
			})
		}
	})

	t.Run("S-ready-03 A server without LM Studio's model list is assumed ready and nothing is loaded", func(t *testing.T) {
		for _, tc := range []struct {
			situation string
			routes    map[string][2]string
		}{
			{"the LM Studio list path is not found", map[string][2]string{"GET /v1/models": {"200", `{"data":[]}`}}},
			{"the LM Studio list path is not allowed", map[string][2]string{"GET /api/v1/models": {"405", ""}, "GET /v1/models": {"200", `{"data":[]}`}}},
			{"the LM Studio list is not JSON", map[string][2]string{"GET /api/v1/models": {"200", `<html>`}, "GET /v1/models": {"200", `{}`}}},
			{"the list entries say nothing of loading", map[string][2]string{"GET /api/v1/models": {"200", `{"data":[{"id":"m"}]}`}, "GET /v1/models": {"200", `{}`}}},
		} {
			t.Run(tc.situation, func(t *testing.T) {
				rs := newReadyServer(t, tc.routes)
				s := openaiSum(t, rs.URL, "m", "")
				thenState(t, whenAskedWhetherReady(t, s), Ready)
				if err := s.Warm(context.Background()); err != nil {
					t.Fatal(err)
				}
				thenNothingWasSentToTheModel(t, rs) // in particular no load request
			})
		}
	})

	t.Run("S-ready-04 LM Studio loads a cold model on request", func(t *testing.T) {
		rs := newReadyServer(t, lmRoutes(`{"models":[{"key":"qwen/q3","loaded_instances":[]}]}`))
		s := openaiSum(t, rs.URL, "qwen/q3", "")
		thenState(t, whenAskedWhetherReady(t, s), Cold)
		if err := s.Warm(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b := rs.bodies["POST /api/v1/models/load"]; rs.count("POST /api/v1/models/load") != 1 || b["model"] != "qwen/q3" {
			t.Errorf("want one load request naming the model, got %s %+v", rs.paths(), b)
		}
		if rs.count("POST /v1/") != 0 {
			t.Errorf("a request that sends text was made: %s", rs.paths())
		}
	})

	t.Run("S-ready-05 A hosted OpenAI-compatible server is never warmed and never billed by the check", func(t *testing.T) {
		for _, status := range []string{"200", "401", "403"} {
			t.Run(status, func(t *testing.T) {
				rs := newReadyServer(t, map[string][2]string{"GET /v1/models": {status, `{"data":[]}`}, "POST /v1/chat/completions": {"200", ""}, "POST /v1/embeddings": {"200", ""}})
				redirect := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					r2 := r.Clone(r.Context())
					r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(rs.URL, "http://")
					return http.DefaultTransport.RoundTrip(r2)
				})}
				if !Hosted(OpenAI, "https://api.example.com") {
					t.Fatal("the test address must be hosted")
				}
				s := &OpenAISummarizer{BaseURL: "https://api.example.com", Model: "gpt", HTTP: redirect}
				e := &OpenAIEmbedder{BaseURL: "https://api.example.com", Model: "emb", HTTP: redirect}
				for _, r := range []Readier{s, e} {
					thenState(t, whenAskedWhetherReady(t, r), Ready)
					if err := r.Warm(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				if got := rs.paths(); got != "GET /v1/models GET /v1/models" {
					t.Errorf("requests other than the model listing were sent: %s", got)
				}
			})
		}
	})

	t.Run("S-ready-06 Anthropic is ready unless the service is down, and is never warmed", func(t *testing.T) {
		for _, tc := range []struct {
			status int
			want   State
		}{{200, Ready}, {401, Ready}, {500, Down}, {529, Down}} {
			t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
				rs := newReadyServer(t, map[string][2]string{"GET /v1/models": {fmt.Sprint(tc.status), "{}"}})
				s, err := NewSummarizer(SummarizeConfig{Provider: Anthropic, BaseURL: rs.URL, Model: "m"})
				if err != nil {
					t.Fatal(err)
				}
				r := s.(Readier)
				thenState(t, whenAskedWhetherReady(t, r), tc.want)
				if err := r.Warm(context.Background()); err != nil {
					t.Fatal(err)
				}
				if rs.paths() != "GET /v1/models" {
					t.Errorf("requests other than the model listing were sent: %s", rs.paths())
				}
			})
		}
	})

	t.Run("S-ready-07 Bedrock is always ready and the check makes no call", func(t *testing.T) {
		api := &fakeAPI{
			invoke: func(int, *bedrockruntime.InvokeModelInput) (*bedrockruntime.InvokeModelOutput, error) {
				return nil, errors.New("called")
			},
			converse: func(int, *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
				return nil, errors.New("called")
			},
		}
		for _, r := range []Readier{bedrockEmb(t, api, EmbedConfig{Model: "amazon.titan-embed-text-v2:0"}), bedrockSum(t, api, "m")} {
			thenState(t, whenAskedWhetherReady(t, r), Ready)
			if err := r.Warm(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if len(api.invokes) != 0 || len(api.converses) != 0 {
			t.Errorf("model calls were made: %d invokes, %d converses", len(api.invokes), len(api.converses))
		}
	})
}

func TestBDDReadinessCheck(t *testing.T) {
	t.Run("S-ready-08 The warm-up mode decides whether the driver is asked to load", func(t *testing.T) {
		for _, tc := range []struct {
			state      State
			mode       string
			loads      int
			wantResult State
		}{
			{Ready, WarmupAuto, 0, Ready}, {Ready, WarmupOn, 1, Ready}, {Ready, WarmupOff, 0, Ready},
			{Cold, WarmupAuto, 1, Ready}, {Cold, WarmupOn, 1, Ready}, {Cold, WarmupOff, 0, Cold},
			{Missing, WarmupOn, 0, Missing}, {Down, WarmupOn, 0, Down},
		} {
			t.Run(fmt.Sprintf("%v/%s", tc.state, tc.mode), func(t *testing.T) {
				f := &fakeReadier{state: tc.state}
				got, err := Prepare(context.Background(), f, tc.mode, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				if f.warmings != tc.loads {
					t.Errorf("the driver was asked to load %d time(s), want %d", f.warmings, tc.loads)
				}
				thenState(t, got, tc.wantResult)
			})
		}
	})

	t.Run("S-ready-09 A load that takes longer than the warm-up limit gives up and says so", func(t *testing.T) {
		never := &fakeReadier{state: Cold, warm: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		start := time.Now()
		_, err := Prepare(context.Background(), never, WarmupAuto, 50*time.Millisecond)
		var we *WarmError
		if !errors.As(err, &we) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want a load that did not finish in time", err)
		}
		we.Model = "m"
		if !strings.Contains(we.Error(), "model m did not finish loading") {
			t.Errorf("the message %q does not name the model and the unfinished load", we.Error())
		}
		if errors.Is(err, ErrDown) {
			t.Errorf("a load that did not finish is not an unreachable server")
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("took %s for a limit of 50ms", took)
		}
	})

	t.Run("S-ready-10 A failed check is remembered for the process, so the stage does not repeat it", func(t *testing.T) {
		ResetPrepared()
		t.Cleanup(ResetPrepared)
		missing := &fakeReadier{state: Missing}
		var first, second *MissingError
		err1 := Gate(context.Background(), missing, WarmupAuto, time.Second, "m", "http://h")
		err2 := Gate(context.Background(), missing, WarmupAuto, time.Second, "m", "http://h")
		if !errors.As(err1, &first) || !errors.As(err2, &second) || *first != *second {
			t.Fatalf("the second answer %v is not the first %v", err2, err1)
		}
		if missing.readies != 1 {
			t.Errorf("the server was asked %d times, want once", missing.readies)
		}
		// a load that did not finish is not waited for twice
		slow := &fakeReadier{state: Cold, warm: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		for i := 0; i < 2; i++ {
			var we *WarmError
			if err := Gate(context.Background(), slow, WarmupAuto, 20*time.Millisecond, "slow", "w"); !errors.As(err, &we) {
				t.Fatalf("attempt %d: %v", i+1, err)
			}
		}
		if slow.warmings != 1 {
			t.Errorf("the failed load was tried %d times, want once", slow.warmings)
		}
	})
}
