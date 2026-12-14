package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// Steps shared by the summarize matrix and the tests below.

// chatPaths is where each HTTP summarizer posts its request.
var chatPaths = map[string]string{
	Ollama:    "/api/chat",
	OpenAI:    "/v1/chat/completions",
	Anthropic: "/v1/messages",
}

// replyBody is a reply with the given text in each provider's own shape.
func replyBody(providerName, text string) string {
	q := strconv.Quote(text)
	switch providerName {
	case Ollama:
		return `{"message":{"content":` + q + `}}`
	case OpenAI:
		return `{"choices":[{"message":{"content":` + q + `}}]}`
	}
	return `{"content":[{"type":"text","text":` + q + `}]}`
}

// givenChatServer is a server whose model list names no remote model (so the
// check made before text is sent passes) and whose chat endpoint answers every
// request with status and body. It counts the chat requests.
func givenChatServer(t *testing.T, providerName string, status int, body string) (url string, chats *atomic.Int32) {
	t.Helper()
	chats = &atomic.Int32{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"m:latest","model":"m:latest"}]}`)
		case chatPaths[providerName]:
			chats.Add(1)
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, chats
}

func givenSummarizer(t *testing.T, providerName, url string) Summarizer {
	t.Helper()
	s, err := NewSummarizer(SummarizeConfig{Provider: providerName, BaseURL: url, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// summarizeWant is what one Summarize call must return and cost.
type summarizeWant struct {
	text     string
	class    error  // nil for a reply
	reason   string // of an ItemError
	authCode int
	requests int32
}

// expectedSummarize is the oracle of the matrix, from the error classes of
// provider.go and the doc comments of the three Summarize methods: a reply is
// returned trimmed; 401 and 403 are ErrAuth with the status; 404, 408, 429 and
// 5xx are ErrDown; any other 4xx and an answer that cannot be decoded are
// ItemErrors that name the cause. openai and anthropic retry a 429 three times
// before giving up; ollama does not retry.
func expectedSummarize(providerName, answer string) summarizeWant {
	w := summarizeWant{requests: 1}
	switch answer {
	case "reply":
		w.text = "a short summary"
	case "empty-reply":
	case "no-reply":
		// A JSON answer without the message, choices or content. The doc comments
		// of openai and anthropic say what is returned (choices[0], the first
		// text block), and without it they fail the item. The doc comment of the
		// ollama driver does not say; it returns an empty text and no error,
		// which is pinned here as it is. The summarize run turns an empty text
		// into the item failure "empty", so only the stored reason differs.
		if providerName != Ollama {
			w.class, w.reason = ErrItem, "bad response"
		}
	case "not-json":
		w.class, w.reason = ErrItem, "bad response"
	case "400":
		w.class, w.reason = ErrItem, "http 400"
	case "401", "403":
		w.class = ErrAuth
		w.authCode, _ = strconv.Atoi(answer)
	case "404", "408", "500":
		w.class = ErrDown
	case "429":
		w.class = ErrDown
		if providerName != Ollama {
			w.requests = 4
		}
	default:
		panic("no expectation for " + answer)
	}
	return w
}

func TestSummarizeMatrix(t *testing.T) {
	// Full: 33 combinations; the retry of a 429 depends on the provider.
	m := matrixtest.Matrix{
		Name: "summarize by provider and server answer",
		Dims: []matrixtest.Dim{
			{Name: "provider", Levels: []string{Ollama, OpenAI, Anthropic}},
			{Name: "answer", Levels: []string{"reply", "empty-reply", "no-reply", "not-json", "400", "401", "403", "404", "408", "429", "500"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		p, answer := c.Get("provider"), c.Get("answer")
		status, body := 200, ""
		switch answer {
		case "reply":
			body = replyBody(p, "  a short summary \n")
		case "empty-reply":
			body = replyBody(p, "")
		case "no-reply":
			body = map[string]string{Ollama: `{"done":true}`, OpenAI: `{"choices":[]}`, Anthropic: `{"content":[]}`}[p]
		case "not-json":
			body = "<html>busy</html>"
		default:
			status, _ = strconv.Atoi(answer)
			body = `{"error":"refused"}`
		}
		url, chats := givenChatServer(t, p, status, body)
		sum := givenSummarizer(t, p, url)

		got, err := sum.Summarize(context.Background(), "system text", "user text", 0)

		want := expectedSummarize(p, answer)
		if got != want.text {
			t.Errorf("text = %q, want %q", got, want.text)
		}
		if want.class == nil {
			if err != nil {
				t.Errorf("err = %v, want none", err)
			}
		} else if !errors.Is(err, want.class) {
			t.Errorf("err = %v, want class %v", err, want.class)
		}
		for _, other := range []error{ErrAuth, ErrDown, ErrItem} {
			if other != want.class && errors.Is(err, other) {
				t.Errorf("err = %v also matches %v", err, other)
			}
		}
		if want.reason != "" {
			var ie *ItemError
			if !errors.As(err, &ie) || ie.Reason != want.reason {
				t.Errorf("err = %v, want the item reason %q", err, want.reason)
			}
		}
		if code := AuthCode(err); code != want.authCode {
			t.Errorf("auth code = %d, want %d", code, want.authCode)
		}
		if n := chats.Load(); n != want.requests {
			t.Errorf("chat requests = %d, want %d", n, want.requests)
		}
	})
}

// The anthropic reply is the first text block: a block without a type counts
// as text, and blocks of another type before it are passed over.
func TestAnthropicReplyIsTheFirstTextBlock(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		item             bool
	}{
		{"a block without a type", `{"content":[{"text":" x "}]}`, "x", false},
		{"a tool_use block first", `{"content":[{"type":"tool_use","id":"t1","name":"f","input":{}},{"type":"text","text":"after the tool"}]}`, "after the tool", false},
		{"two text blocks", `{"content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]}`, "first", false},
		{"no text block at all", `{"content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, _ := givenChatServer(t, Anthropic, 200, tc.body)
			got, err := givenSummarizer(t, Anthropic, url).Summarize(context.Background(), "s", "u", 0)
			var ie *ItemError
			if got != tc.want || (err != nil) != tc.item || (tc.item && (!errors.As(err, &ie) || ie.Reason != "bad response")) {
				t.Errorf("Summarize = %q, %v; want %q, item failure %v", got, err, tc.want, tc.item)
			}
		})
	}
}

// The health of a summarizer is the health of its model list.
func TestSummarizerHealth(t *testing.T) {
	ctx := context.Background()
	tags := server(t, 200, `{"models":[{"name":"m:latest","model":"m:latest"}]}`, nil)
	if err := givenSummarizer(t, Ollama, tags.URL).Health(ctx); err != nil {
		t.Errorf("ollama, listed model: %v", err)
	}
	missing, err := NewSummarizer(SummarizeConfig{Provider: Ollama, BaseURL: tags.URL, Model: "absent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := missing.Health(ctx); !errors.Is(err, ErrModelMissing) || !strings.Contains(err.Error(), "model absent not listed at "+tags.URL) {
		t.Errorf("ollama, unlisted model: %v", err)
	}
	down := server(t, 503, "", nil)
	if err := givenSummarizer(t, Ollama, down.URL).Health(ctx); !errors.Is(err, ErrDown) {
		t.Errorf("ollama, failing server: %v", err)
	}
	garbled := server(t, 200, "not a list", nil)
	if err := givenSummarizer(t, Ollama, garbled.URL).Health(ctx); !errors.Is(err, ErrMalformed) {
		t.Errorf("ollama, garbled list: %v", err)
	}

	var got seen
	models := server(t, 200, `{"data":[{"id":"m"}]}`, &got)
	if err := givenSummarizer(t, OpenAI, models.URL).Health(ctx); err != nil || got.Path != "/v1/models" {
		t.Errorf("openai, listed model: %v, last request %+v", err, got)
	}
	other := server(t, 200, `{"data":[{"id":"other"}]}`, nil)
	if err := givenSummarizer(t, OpenAI, other.URL).Health(ctx); err == nil || !strings.Contains(err.Error(), "model m not listed") {
		t.Errorf("openai, unlisted model: %v", err)
	}
	if err := givenSummarizer(t, OpenAI, garbled.URL).Health(ctx); !errors.Is(err, ErrMalformed) {
		t.Errorf("openai, garbled list: %v", err)
	}
	if err := givenSummarizer(t, OpenAI, down.URL).Health(ctx); !errors.Is(err, ErrDown) {
		t.Errorf("openai, failing server: %v", err)
	}
}

// A key that may not list models (403) is probed with a one-word request.
func TestOpenAISummarizerHealthProbesWhenTheListIsForbidden(t *testing.T) {
	var chats atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusForbidden)
		case "/v1/chat/completions":
			chats.Add(1)
			fmt.Fprint(w, replyBody(OpenAI, "pong"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	if err := givenSummarizer(t, OpenAI, s.URL).Health(context.Background()); err != nil || chats.Load() != 1 {
		t.Fatalf("health = %v after %d probe(s), want healthy after 1", err, chats.Load())
	}
}

// A model the local server runs elsewhere is refused before any text is sent.
func TestRemoteModelIsRefusedBeforeTextIsSent(t *testing.T) {
	for _, p := range []string{Ollama, OpenAI} {
		t.Run(p, func(t *testing.T) {
			var chats atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/tags" {
					fmt.Fprint(w, `{"models":[{"name":"m:latest","model":"m:latest","remote_host":"https://elsewhere.example"}]}`)
					return
				}
				chats.Add(1)
				fmt.Fprint(w, replyBody(p, "text"))
			}))
			t.Cleanup(s.Close)
			sum := givenSummarizer(t, p, s.URL)
			ctx := context.Background()

			err := Verify(ctx, sum)
			var re *RemoteModelError
			if !errors.Is(err, ErrRemoteModel) || !errors.As(err, &re) || re.Model != "m" {
				t.Fatalf("Verify = %v, want a refusal of model m", err)
			}
			if msg := err.Error(); !strings.Contains(msg, `model "m" refused`) || !strings.Contains(msg, "choose a model that runs locally") {
				t.Errorf("message = %q", msg)
			}
			if !IsSystemic(err) {
				t.Error("a refused model must stop a run, not fail one item")
			}
			if out, err := sum.Summarize(ctx, "s", "u", 1); out != "" || !errors.Is(err, ErrRemoteModel) {
				t.Errorf("Summarize = %q, %v", out, err)
			}
			if err := sum.Health(ctx); !errors.Is(err, ErrRemoteModel) {
				t.Errorf("Health = %v", err)
			}
			if chats.Load() != 0 {
				t.Errorf("%d request(s) carried text", chats.Load())
			}
		})
	}
	// a driver that cannot be asked passes
	if err := Verify(context.Background(), "not a driver"); err != nil {
		t.Errorf("Verify of a value without Verify = %v", err)
	}
}

func TestEmbedderQueryAndPrefixes(t *testing.T) {
	ctx := context.Background()
	var got seen
	s := server(t, 200, `{"embeddings":[`+vecJSON(3)+`]}`, &got)
	e, err := NewEmbedder(EmbedConfig{Provider: Ollama, BaseURL: s.URL, Model: "m", DocPrefix: Str("doc: "), QueryPrefix: Str("query: ")})
	if err != nil {
		t.Fatal(err)
	}
	if DocPrefixOf(e) != "doc: " || QueryPrefixOf(e) != "query: " {
		t.Errorf("prefixes = %q, %q", DocPrefixOf(e), QueryPrefixOf(e))
	}
	v, err := e.(*OllamaEmbedder).Query(ctx, "find me")
	if err != nil || len(v) != 3 {
		t.Fatalf("Query = %v, %v", v, err)
	}
	if in, _ := got.Body["input"].([]any); len(in) != 1 || in[0] != "query: find me" {
		t.Errorf("sent %v, want the query with its prefix", got.Body["input"])
	}

	s2 := server(t, 200, `{"data":[{"index":0,"embedding":`+vecJSON(3)+`}]}`, &got)
	o, err := NewEmbedder(EmbedConfig{Provider: OpenAI, BaseURL: s2.URL, Model: "m", DocPrefix: Str("d "), QueryPrefix: Str("q ")})
	if err != nil {
		t.Fatal(err)
	}
	if DocPrefixOf(o) != "d " || QueryPrefixOf(o) != "q " {
		t.Errorf("openai prefixes = %q, %q", DocPrefixOf(o), QueryPrefixOf(o))
	}
	if v, err := o.(*OpenAIEmbedder).Query(ctx, "find me"); err != nil || len(v) != 3 {
		t.Fatalf("openai Query = %v, %v", v, err)
	}
	if in, _ := got.Body["input"].([]any); len(in) != 1 || in[0] != "q find me" {
		t.Errorf("openai sent %v, want the query with its prefix", got.Body["input"])
	}

	// an embedder that does not know its prefixes has none
	if DocPrefixOf(plainEmbedder{}) != "" || QueryPrefixOf(plainEmbedder{}) != "" {
		t.Error("an embedder without prefixes must report empty ones")
	}
	// one query must come back as one vector
	if _, err := Query(ctx, plainEmbedder{n: 2}, "q"); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "got 2 embeddings for 1 query") {
		t.Errorf("two vectors for one query: %v", err)
	}
	if _, err := Query(ctx, plainEmbedder{err: ErrDown}, "q"); !errors.Is(err, ErrDown) {
		t.Errorf("failing embedder: %v", err)
	}
}

// plainEmbedder is an Embedder without prefixes that returns n vectors or err.
type plainEmbedder struct {
	n   int
	err error
}

func (p plainEmbedder) Embed(context.Context, []string, string) ([][]float32, error) {
	return make([][]float32, p.n), p.err
}
func (plainEmbedder) Dims() int                    { return 0 }
func (plainEmbedder) Fingerprint() string          { return "plain" }
func (plainEmbedder) Health(context.Context) error { return nil }

func TestErrorTextsAndClasses(t *testing.T) {
	if got := (&AuthError{}).Error(); got != "authentication failed" {
		t.Errorf("AuthError without a status = %q", got)
	}
	if got := (&AuthError{Code: 403}).Error(); got != "authentication failed (HTTP 403)" {
		t.Errorf("AuthError 403 = %q", got)
	}
	if got := (&ItemError{Reason: "timeout"}).Error(); got != "item: timeout" {
		t.Errorf("ItemError = %q", got)
	}
	if got := ErrMalformed.Error(); got != "bad response" || !errors.Is(ErrMalformed, ErrBroken) || IsSystemic(ErrMalformed) {
		t.Errorf("ErrMalformed = %q, broken %v, systemic %v", got, errors.Is(ErrMalformed, ErrBroken), IsSystemic(ErrMalformed))
	}
	if AuthCode(ErrDown) != 0 || AuthCode(nil) != 0 {
		t.Error("only an AuthError carries a status")
	}
	var te error = &timeoutError{}
	if te.Error() != "request timed out" || !errors.Is(te, ErrDown) || errors.Is(te, ErrItem) {
		t.Errorf("timeoutError = %q, down %v", te.Error(), errors.Is(te, ErrDown))
	}
}

func TestCapRunes(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abcdef", 3, "abc"},
		{"ééé", 4, "ééé"}, // 6 bytes, 3 runes: nothing to cut
		{"éééé", 2, "éé"}, // cut by runes, not bytes
		{"", 0, ""},
		{"abc", 0, ""},
	} {
		if got := CapRunes(tc.in, tc.n); got != tc.want {
			t.Errorf("CapRunes(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestLocalHostAndKeyState(t *testing.T) {
	for base, want := range map[string]bool{
		"http://localhost:11434":    true,
		"127.0.0.1:1234":            true,
		"http://192.168.1.20:8080":  true,
		"http://studio.local":       true,
		"http://api.example.com/v1": false,
		"https://8.8.8.8":           false,
		"http://[::1]:11434":        true,
		"http://%zz":                false, // not a URL
		"":                          false,
	} {
		if got := LocalHost(base); got != want {
			t.Errorf("LocalHost(%q) = %v, want %v", base, got, want)
		}
	}
	t.Setenv("PROVIDER_TEST_KEY_SET", "secret")
	t.Setenv("PROVIDER_TEST_KEY_EMPTY", "")
	for name, want := range map[string]string{
		"":                        "(none configured)",
		"PROVIDER_TEST_KEY_SET":   "PROVIDER_TEST_KEY_SET: set",
		"PROVIDER_TEST_KEY_EMPTY": "PROVIDER_TEST_KEY_EMPTY: unset",
	} {
		got := KeyState(name)
		if got != want {
			t.Errorf("KeyState(%q) = %q, want %q", name, got, want)
		}
		if strings.Contains(got, "secret") {
			t.Errorf("KeyState(%q) leaks the value: %q", name, got)
		}
	}
}
