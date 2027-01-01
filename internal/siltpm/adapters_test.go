package siltpm

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestPickAgent(t *testing.T) {
	for _, name := range []string{"codex", "claude", "agy", "gemini", "opencode", "custom"} {
		if _, err := pickAgent(name); err != nil {
			t.Fatalf("pickAgent(%q) failed: %v", name, err)
		}
	}
	if _, err := pickAgent("unknown"); err == nil {
		t.Fatal("expected error for unknown adapter")
	}
}

func TestParseAgyOutput(t *testing.T) {
	// Structured output takes precedence.
	got, err := parseAgyOutput([]byte(`{"status":"SUCCESS","response":"{\"result\":\"HELLO SILT\"}","structured_output":{"result":"HELLO SILT"}}`))
	if err != nil || got != "HELLO SILT" {
		t.Fatalf("got %q, err %v", got, err)
	}
	// Fallback to plain response when structured_output is absent.
	got, err = parseAgyOutput([]byte(`{"status":"SUCCESS","response":"PLAIN OK"}`))
	if err != nil || got != "PLAIN OK" {
		t.Fatalf("got %q, err %v", got, err)
	}
	for _, bad := range []string{
		`not-json`,
		`{"status":"ERROR","error":"bad model"}`,
		`{"status":"CANCELED","response":"partial"}`,
		`{"status":"SUCCESS","response":"   "}`,
		`{"status":"SUCCESS","structured_output":{"result":""}}`,
		`{"status":"SUCCESS","error":"unexpected","response":"ok"}`,
		`{}`,
	} {
		if _, err := parseAgyOutput([]byte(bad)); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}
	big := `{"status":"SUCCESS","structured_output":{"result":"` + strings.Repeat("a", maxAdapterResult+1) + `"}}`
	if _, err := parseAgyOutput([]byte(big)); err == nil {
		t.Fatal("expected oversized error")
	}
}

func TestParseOpencodeStream(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"step_start","timestamp":1}`,
		`{"type":"text","timestamp":2,"part":{"type":"text","text":"HELLO "}}`,
		`{"type":"text","timestamp":3,"part":{"type":"text","text":"SILT"}}`,
		`{"type":"step_finish","timestamp":4}`,
	}, "\n")
	got, err := parseOpencodeStream([]byte(stream))
	if err != nil || got != "HELLO SILT" {
		t.Fatalf("got %q, err %v", got, err)
	}
	// Stream without step_finish still returns valid text (OpenCode v2 compatibility).
	noFinish := `{"type":"text","part":{"type":"text","text":"OK"}}`
	if got, err := parseOpencodeStream([]byte(noFinish)); err != nil || got != "OK" {
		t.Fatalf("got %q, err %v", got, err)
	}
	for _, bad := range []string{
		`{bad`,
		`{"type":"error","error":"boom"}`,
		`{"type":"step_finish"}`,
		`{"type":"text","part":{"type":"text","text":"   "}}`,
	} {
		if _, err := parseOpencodeStream([]byte(bad)); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}
}

func TestParseCustomOutput(t *testing.T) {
	got, err := parseCustomOutput([]byte(`{"result":"DONE"}`))
	if err != nil || got != "DONE" {
		t.Fatalf("got %q, err %v", got, err)
	}
	for _, bad := range []string{`{}`, `{"result":""}`, `bad`} {
		if _, err := parseCustomOutput([]byte(bad)); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}
}

func TestCustomAdapterEnvAndExecution(t *testing.T) {
	t.Setenv("SILTPM_CUSTOM_AGENT", "")
	if _, err := (custom{}).Propose(context.Background(), "t", nil); err == nil {
		t.Fatal("expected missing SILTPM_CUSTOM_AGENT error")
	}
	// Use the current test binary itself as a safe cross-platform executable
	// via TestHelperCustomAgent (returns immediately unless env sentinel is set).
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SILTPM_CUSTOM_AGENT", exe)
	t.Setenv("SILTPM_CUSTOM_AGENT_ARGS", `["-test.run=TestHelperCustomAgent"]`)
	t.Setenv("SILTPM_TEST_HELPER", "1")
	got, err := (custom{}).Propose(context.Background(), "upper", []byte("hi"))
	// filteredEnv strips SILTPM_TEST_HELPER, so helper exits 0 with no JSON -> expect parse error.
	if err == nil {
		t.Fatalf("expected parse error when helper env is stripped, got %q", got)
	}
}

func TestHelperCustomAgent(t *testing.T) {
	if os.Getenv("SILTPM_TEST_HELPER") != "1" {
		return
	}
	_, _ = os.Stdout.WriteString(`{"result":"HELPER_OK"}`)
}
