package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const fakeServerEnv = "MCPDRIVER_FAKE_SERVER"

// TestMain makes the test binary a small MCP server when it is started as one, so the driver has a real server process to run.
func TestMain(m *testing.M) {
	switch os.Getenv(fakeServerEnv) {
	case "1":
		serveFake()
		return
	case "wrapper":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), fakeServerEnv+"=hold-pipes")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			os.Exit(1)
		}
		return
	case "hold-pipes":
		serveFake()
		conn, err := net.Dial("tcp", os.Getenv("MCPDRIVER_FAKE_RELEASE"))
		if err != nil {
			os.Exit(1)
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	os.Exit(m.Run())
}

func serveFake() {
	if os.Getenv("MCPDRIVER_FAKE_STRAY") == "before" {
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"stdout-version-sentinel"}`)
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "fake", Version: "9.9"}, nil)
	type in struct {
		Text string `json:"text,omitempty"`
	}
	sdk.AddTool(s, &sdk.Tool{Name: "echo", Description: "echo"}, func(ctx context.Context, _ *sdk.CallToolRequest, i in) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{
			StructuredContent: map[string]any{"said": i.Text},
			Content:           []sdk.Content{&sdk.TextContent{Text: "said " + i.Text}},
		}, nil, nil
	})
	sdk.AddTool(s, &sdk.Tool{Name: "boom", Description: "always a tool error"}, func(context.Context, *sdk.CallToolRequest, in) (*sdk.CallToolResult, any, error) {
		return nil, nil, fmt.Errorf("refused: nothing to see")
	})
	sdk.AddTool(s, &sdk.Tool{Name: "leak", Description: "returns its own environment token"}, func(context.Context, *sdk.CallToolRequest, in) (*sdk.CallToolResult, any, error) {
		token := os.Getenv("BERTHY_FAKE_TOKEN")
		fmt.Fprintln(os.Stderr, "server log mentions", token)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "token is " + token}}, StructuredContent: map[string]any{"t": token}}, nil, nil
	})
	greet := &sdk.Prompt{Name: "greet", Description: "greets a name", Arguments: []*sdk.PromptArgument{{Name: "name", Required: true}}}
	s.AddPrompt(greet, func(_ context.Context, req *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
		name, ok := req.Params.Arguments["name"]
		if !ok {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "name is required"}
		}
		return &sdk.GetPromptResult{Messages: []*sdk.PromptMessage{{Role: "user", Content: &sdk.TextContent{Text: "hello " + name}}}}, nil
	})
	if err := s.Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	switch os.Getenv("MCPDRIVER_FAKE_STRAY") {
	case "line":
		fmt.Fprintln(os.Stdout, "stray", os.Getenv("BERTHY_FAKE_TOKEN"))
	case "fragment":
		fmt.Fprint(os.Stdout, "tail ", os.Getenv("BERTHY_FAKE_TOKEN"))
	case "diagnostic":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","diagnostic":"finished"}`)
	case "diagnostic-with-id":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"diagnostic":"finished"}`)
	case "both-payloads":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":null,"error":{"code":-32603,"message":"extra payload"}}`)
	case "null-result":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":null}`)
	case "frame-with-suffix":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":null} stray suffix`)
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "calls.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeCommand() string { return `"` + os.Args[0] + `"` }

func runFakeScript(t *testing.T, body string) (raw []byte, stdout, stderr string) {
	t.Helper()
	t.Setenv(fakeServerEnv, "1")
	script := writeScript(t, body)
	out := filepath.Join(t.TempDir(), "results.json")
	var outBuf, errBuf bytes.Buffer
	if code := run([]string{"--command", fakeCommand(), "--script", script, "--out", out, "--timeout", "1m"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("exit %d: %s", code, errBuf.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return raw, outBuf.String(), errBuf.String()
}

func requireStdoutNonFrames(t *testing.T, raw []byte, want int) {
	t.Helper()
	var got struct {
		Count *int `json:"stdout_non_frames"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Count == nil {
		t.Error("results omit stdout_non_frames")
	} else if *got.Count != want {
		t.Errorf("stdout_non_frames = %d, want %d", *got.Count, want)
	}
}

func TestDriverRecordsARefusedToolCall(t *testing.T) {
	raw, stdout, _ := runFakeScript(t, `[{"tool":"no_such_tool"},{"tool":"echo","args":{"text":"after"}}]`)
	var got results
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "" || len(got.Calls) != 2 {
		t.Fatalf("calls %+v, protocol error %q", got.Calls, got.Error)
	}
	if c := got.Calls[0]; c.Index != 0 || c.Tool != "no_such_tool" || !c.IsError || c.ErrorCode != jsonrpc.CodeInvalidParams || !strings.Contains(c.Text, "unknown tool") {
		t.Errorf("refusal: %+v", c)
	}
	if c := got.Calls[1]; c.Index != 1 || c.Tool != "echo" || c.IsError || c.Text != "said after" {
		t.Errorf("answer after refusal: %+v", c)
	}
	if !strings.Contains(stdout, "2 calls, 1 errors") {
		t.Errorf("summary %q", stdout)
	}
	requireStdoutNonFrames(t, raw, 0)
}

func TestDriverCountsAStrayStdoutLineAfterTheLastReply(t *testing.T) {
	requirePrivateStrayOutput(t, "line", "stray ")
}

func TestDriverCountsAnUnterminatedTrailingFragment(t *testing.T) {
	requirePrivateStrayOutput(t, "fragment", "tail ")
}

func TestDriverCountsAnObjectWithoutAnRPCMessage(t *testing.T) {
	requirePrivateStrayOutput(t, "diagnostic", "finished")
}

func TestDriverCountsAResponseWithoutResultOrError(t *testing.T) {
	requirePrivateStrayOutput(t, "diagnostic-with-id", "finished")
}

func TestDriverCountsAResponseWithBothResultAndError(t *testing.T) {
	requirePrivateStrayOutput(t, "both-payloads", "extra payload")
}

func TestDriverAcceptsANullResult(t *testing.T) {
	t.Setenv("MCPDRIVER_FAKE_STRAY", "null-result")
	raw, _, _ := runFakeScript(t, `[{"tool":"echo","args":{"text":"last"}}]`)
	requireStdoutNonFrames(t, raw, 0)
}

func TestDriverCountsAFrameWithTrailingText(t *testing.T) {
	requirePrivateStrayOutput(t, "frame-with-suffix", "stray suffix")
}

func TestDriverTimeoutInterruptsInheritedPipes(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeServerEnv, "wrapper")
	t.Setenv("MCPDRIVER_FAKE_RELEASE", listener.Addr().String())

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var driveErr error
	var res results
	var stderr bytes.Buffer
	go func() {
		defer close(done)
		driveErr = drive(ctx, []string{os.Args[0]}, nil, &res, &stderr)
	}()
	defer func() {
		_ = listener.Close()
		cancel()
		<-done
	}()
	holder, err := listener.Accept()
	if err != nil {
		t.Fatalf("subprocess did not reach shutdown: %v", err)
	}
	defer holder.Close()

	// The subprocess reached stdin EOF and still holds both output pipes open.
	cancel()
	select {
	case <-done:
		if driveErr == nil || driveErr.Error() != "stdout did not end" || res.Server.Name != "fake" {
			t.Errorf("drive returned %v with server %q, want a shutdown timeout after initialization", driveErr, res.Server.Name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("driver did not return while the subprocess held stdout and stderr open")
	}
}

func TestDriverKeepsMalformedFrameTextOutOfProtocolErrors(t *testing.T) {
	t.Setenv(fakeServerEnv, "1")
	t.Setenv("MCPDRIVER_FAKE_STRAY", "before")
	script := writeScript(t, `[]`)
	out := filepath.Join(t.TempDir(), "results.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--command", fakeCommand(), "--script", script, "--out", out, "--timeout", "1m"}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want a protocol failure", code)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	requireStdoutNonFrames(t, raw, 1)
	for name, output := range map[string]string{"results": string(raw), "stdout": stdout.String(), "stderr": stderr.String()} {
		if strings.Contains(output, "stdout-version-sentinel") {
			t.Errorf("%s contains malformed frame text", name)
		}
	}
}

func requirePrivateStrayOutput(t *testing.T, mode, prefix string) {
	t.Helper()
	t.Setenv("MCPDRIVER_FAKE_STRAY", mode)
	t.Setenv("BERTHY_FAKE_TOKEN", "bty.dev.straysecret")
	raw, stdout, stderr := runFakeScript(t, `[{"tool":"echo","args":{"text":"last"}}]`)
	requireStdoutNonFrames(t, raw, 1)
	for name, output := range map[string]string{"results": string(raw), "stdout": stdout, "stderr": stderr} {
		if strings.Contains(output, "straysecret") || strings.Contains(output, prefix) {
			t.Errorf("%s contains stray output text", name)
		}
	}
}

func TestDriverRunsAScriptAndWritesTheResults(t *testing.T) {
	t.Setenv(fakeServerEnv, "1")
	script := writeScript(t, `[{"tool":"echo","args":{"text":"hi"}},{"tool":"boom"},{"tool":"echo"}]`)
	out := filepath.Join(t.TempDir(), "results.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--command", fakeCommand(), "--script", script, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got results
	raw, err := os.ReadFile(out)
	if err != nil || json.Unmarshal(raw, &got) != nil {
		t.Fatalf("results: %v %s", err, raw)
	}
	if got.Server.Name != "fake" || got.Server.Version != "9.9" || strings.Join(got.Tools, ",") != "boom,echo,leak" || got.Error != "" {
		t.Fatalf("server %+v tools %v error %q", got.Server, got.Tools, got.Error)
	}
	if len(got.Calls) != 3 {
		t.Fatalf("calls %+v", got.Calls)
	}
	if c := got.Calls[0]; c.Tool != "echo" || c.IsError || c.Text != "said hi" || c.Structured.(map[string]any)["said"] != "hi" {
		t.Errorf("echo: %+v", c)
	}
	if c := got.Calls[1]; !c.IsError || !strings.Contains(c.Text, "refused: nothing to see") {
		t.Errorf("a tool error must be recorded as one: %+v", c)
	}
	if got.Calls[2].Index != 2 || got.Calls[2].IsError {
		t.Errorf("a call without args: %+v", got.Calls[2])
	}
	if !strings.Contains(stdout.String(), "3 tools, 1 prompts, 3 calls, 1 errors") {
		t.Errorf("summary %q", stdout.String())
	}
}

func TestDriverRunsPromptsAndRecordsWhatTheServerAnswers(t *testing.T) {
	t.Setenv(fakeServerEnv, "1")
	script := writeScript(t, `[{"prompt":"greet","arguments":{"name":"web"}},{"prompt":"greet"},{"prompt":"no_such"}]`)
	out := filepath.Join(t.TempDir(), "results.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--command", fakeCommand(), "--script", script, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got results
	raw, err := os.ReadFile(out)
	if err != nil || json.Unmarshal(raw, &got) != nil {
		t.Fatalf("results: %v %s", err, raw)
	}
	if len(got.Prompts) != 1 || got.Prompts[0].Name != "greet" || got.Prompts[0].Description != "greets a name" {
		t.Fatalf("prompts %+v", got.Prompts)
	}
	if a := got.Prompts[0].Arguments; len(a) != 1 || a[0].Name != "name" || !a[0].Required {
		t.Fatalf("prompt arguments %+v", a)
	}
	if len(got.Calls) != 3 {
		t.Fatalf("calls %+v", got.Calls)
	}
	if c := got.Calls[0]; c.Prompt != "greet" || c.Arguments["name"] != "web" || c.IsError || c.Text != "hello web" {
		t.Errorf("prompt answer: %+v", c)
	}
	if c := got.Calls[1]; !c.IsError || c.ErrorCode != -32602 || !strings.Contains(c.Text, "name is required") {
		t.Errorf("a refused prompt must be recorded as an answer with its code: %+v", c)
	}
	if c := got.Calls[2]; !c.IsError || c.ErrorCode != -32602 || !strings.Contains(c.Text, "no_such") {
		t.Errorf("an unknown prompt must be recorded as an answer: %+v", c)
	}
	if !strings.Contains(stdout.String(), "3 tools, 1 prompts, 3 calls, 2 errors") {
		t.Errorf("summary %q", stdout.String())
	}
}

func TestDriverNeverWritesATokenValue(t *testing.T) {
	t.Setenv(fakeServerEnv, "1")
	t.Setenv("BERTHY_FAKE_TOKEN", "bty.dev.supersecretvalue")
	t.Setenv("OTHER_SECRET", "another-secret-value")
	script := writeScript(t, `[{"tool":"leak"}]`)
	out := filepath.Join(t.TempDir(), "results.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--command", fakeCommand(), "--script", script, "--out", out, "--redact-env", "OTHER_SECRET"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	raw, _ := os.ReadFile(out)
	for _, secret := range []string{"supersecretvalue", "another-secret-value"} {
		if strings.Contains(string(raw), secret) || strings.Contains(stderr.String(), secret) || strings.Contains(stdout.String(), secret) {
			t.Fatalf("%s was written:\nresults %s\nstderr %s", secret, raw, stderr.String())
		}
	}
	if !strings.Contains(string(raw), "token is [redacted]") {
		t.Fatalf("results %s", raw)
	}
}

func TestDriverFailsOnProtocolErrors(t *testing.T) {
	script := writeScript(t, `[{"tool":"echo"}]`)
	out := filepath.Join(t.TempDir(), "results.json")
	var stdout, stderr bytes.Buffer
	// A command that is not an MCP server: it exits without answering.
	if code := run([]string{"--command", fakeCommand() + " -test.run=^$", "--script", script, "--out", out}, &stdout, &stderr); code != 1 {
		t.Fatalf("a server that does not speak MCP: exit %d", code)
	}
	if raw, err := os.ReadFile(out); err != nil || !strings.Contains(string(raw), `"error"`) {
		t.Fatalf("the failure is not in the results: %v %s", err, raw)
	}
}

func TestDriverRefusesBadUsage(t *testing.T) {
	good := writeScript(t, `[]`)
	out := filepath.Join(t.TempDir(), "r.json")
	for name, args := range map[string][]string{
		"no flags":          {},
		"no script":         {"--command", "x", "--out", out},
		"unterminated":      {"--command", `x "y`, "--script", good, "--out", out},
		"script not json":   {"--command", "x", "--script", writeScript(t, `nope`), "--out", out},
		"call without tool": {"--command", "x", "--script", writeScript(t, `[{"args":{}}]`), "--out", out},
		"call with both":    {"--command", "x", "--script", writeScript(t, `[{"tool":"echo","prompt":"greet"}]`), "--out", out},
		"missing script":    {"--command", "x", "--script", filepath.Join(t.TempDir(), "none.json"), "--out", out},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	got, err := splitCommand(`/bin/berthy mcp -e "my env" --config 'C:\a b\c.json'  x`)
	want := []string{"/bin/berthy", "mcp", "-e", "my env", "--config", `C:\a b\c.json`, "x"}
	if err != nil || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q %v", got, err)
	}
}
