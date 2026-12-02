// Command mcpdriver drives an MCP server as a client would, for verification. It starts the server command, initializes, lists the
// tools and prompts, makes the calls of a script in order and writes what came back.
//
//	mcpdriver --command "berthy mcp -e ENV --config CFG" --script calls.json --out results.json
//
// calls.json is [{"tool":"list_resources","args":{}}, {"prompt":"explain_failed_deploy","arguments":{"resource_name":"web"}}, ...].
// results.json holds the server's name and version, the tool and prompt names, and one entry per call: a tool's structured
// content, a prompt's text, and whether the server marked it as an error. A refused tool or prompt call is recorded with its
// JSON-RPC error_code and the script continues. The results count the child's stdout lines that are not protocol frames.
// The exit code is non-zero when the protocol fails, such as when the server cannot initialize or a request gets no answer.
// The value of every environment variable whose name starts with BERTHY_ and contains TOKEN, and of those named by --redact-env,
// is replaced by [redacted] in the results and in the server's stderr.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// step is one call of a script: a tool with its arguments, or a prompt with its arguments. It is one or the other.
type step struct {
	Tool      string            `json:"tool,omitempty"`
	Args      map[string]any    `json:"args,omitempty"`
	Prompt    string            `json:"prompt,omitempty"`
	Arguments map[string]string `json:"arguments,omitempty"`
}

type callResult struct {
	Index      int               `json:"index"`
	Tool       string            `json:"tool,omitempty"`
	Args       map[string]any    `json:"args,omitempty"`
	Prompt     string            `json:"prompt,omitempty"`
	Arguments  map[string]string `json:"arguments,omitempty"`
	IsError    bool              `json:"is_error"`
	ErrorCode  int64             `json:"error_code,omitempty"`
	Text       string            `json:"text"`
	Structured any               `json:"structured,omitempty"`
}

// listedPrompt is a prompt the server offers, with its arguments.
type listedPrompt struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Arguments   []listedArgument `json:"arguments,omitempty"`
}

type listedArgument struct {
	Name     string `json:"name"`
	Required bool   `json:"required,omitempty"`
}

type results struct {
	Server struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"server"`
	Tools   []string       `json:"tools"`
	Prompts []listedPrompt `json:"prompts"`
	Calls   []callResult   `json:"calls"`
	// StdoutNonFrames is the number of non-protocol lines in the child's stdout.
	StdoutNonFrames int `json:"stdout_non_frames"`
	// Error is the protocol failure that ended the run, when there was one.
	Error string `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// splitCommand splits a command line into words. Single and double quotes group a word; there are no escapes.
func splitCommand(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote in --command")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// secrets is the values that must not reach a file or a terminal.
func secrets(extra string) []string {
	names := map[string]bool{}
	for _, name := range strings.Split(extra, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names[name] = true
		}
	}
	var values []string
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if value != "" && (names[name] || (strings.HasPrefix(name, "BERTHY_") && strings.Contains(name, "TOKEN"))) {
			values = append(values, value)
		}
	}
	return values
}

func scrub(b []byte, values []string) []byte {
	for _, v := range values {
		b = bytes.ReplaceAll(b, []byte(v), []byte("[redacted]"))
	}
	return b
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcpdriver", flag.ContinueOnError)
	fs.SetOutput(stderr)
	command := fs.String("command", "", "the server command line")
	script := fs.String("script", "", "the JSON file of calls")
	out := fs.String("out", "", "where to write the results")
	redact := fs.String("redact-env", "", "comma-separated names of more environment variables whose values are never written")
	timeout := fs.Duration("timeout", 15*time.Minute, "limit of the whole run")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *command == "" || *script == "" || *out == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: mcpdriver --command \"CMD ARGS\" --script calls.json --out results.json [--redact-env A,B] [--timeout 15m]")
		return 2
	}
	words, err := splitCommand(*command)
	if err != nil || len(words) == 0 {
		fmt.Fprintln(stderr, "invalid --command")
		return 2
	}
	raw, err := os.ReadFile(*script)
	if err != nil {
		fmt.Fprintln(stderr, "cannot read script:", err)
		return 2
	}
	var steps []step
	if err := json.Unmarshal(raw, &steps); err != nil {
		fmt.Fprintln(stderr, "invalid script:", err)
		return 2
	}
	for i, s := range steps {
		switch {
		case s.Tool == "" && s.Prompt == "":
			fmt.Fprintf(stderr, "invalid script: call %d has neither a tool nor a prompt\n", i)
			return 2
		case s.Tool != "" && s.Prompt != "":
			fmt.Fprintf(stderr, "invalid script: call %d has both a tool and a prompt\n", i)
			return 2
		}
	}
	hidden := secrets(*redact)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	var res results
	res.Tools, res.Prompts, res.Calls = []string{}, []listedPrompt{}, []callResult{}
	var serverErr bytes.Buffer
	failure := drive(ctx, words, steps, &res, &serverErr)
	if failure != nil {
		res.Error = failure.Error()
	}
	b, err := json.MarshalIndent(&res, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "cannot encode results:", err)
		return 1
	}
	if err := os.WriteFile(*out, append(scrub(b, hidden), '\n'), 0600); err != nil {
		fmt.Fprintln(stderr, "cannot write results:", err)
		return 1
	}
	if serverErr.Len() > 0 {
		stderr.Write(scrub(serverErr.Bytes(), hidden))
	}
	if failure != nil {
		fmt.Fprintln(stderr, "protocol error:", string(scrub([]byte(failure.Error()), hidden)))
		return 1
	}
	errorAnswers := 0
	for _, c := range res.Calls {
		if c.IsError {
			errorAnswers++
		}
	}
	fmt.Fprintf(stdout, "%d tools, %d prompts, %d calls, %d errors\n", len(res.Tools), len(res.Prompts), len(res.Calls), errorAnswers)
	return 0
}

// frameCounter reads the child's stdout to EOF on its own goroutine. It forwards bytes to the SDK and counts lines
// that do not decode as JSON-RPC messages, including a non-empty fragment at EOF. It keeps only the count.
type frameCounter struct {
	nonFrames int
	done      chan struct{}
}

func (fc *frameCounter) countLine(line []byte) {
	if !isRPCFrame(line) {
		fc.nonFrames++
	}
}

func isRPCFrame(line []byte) bool {
	if !json.Valid(line) {
		return false
	}
	message, err := jsonrpc.DecodeMessage(line)
	if err != nil {
		return false
	}
	if _, response := message.(*jsonrpc.Response); !response {
		return true
	}
	// The SDK accepts responses with neither or both payload fields. Inspect the wire keys so null is still present.
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(line)).Decode(&fields); err != nil {
		return false
	}
	_, hasResult := fields["result"]
	_, hasError := fields["error"]
	return hasResult != hasError
}

// pumpStdout keeps consuming the child's stdout after the SDK closes its end of the pipe.
func pumpStdout(child io.Reader) (sdkSide io.ReadCloser, fc *frameCounter) {
	reader, writer := io.Pipe()
	fc = &frameCounter{done: make(chan struct{})}
	go func() {
		defer close(fc.done)
		defer writer.Close()
		var buf [32 * 1024]byte
		var line []byte
		forward := true
		for {
			n, readErr := child.Read(buf[:])
			for chunk := buf[:n]; len(chunk) > 0; {
				prefix, rest, complete := bytes.Cut(chunk, []byte{'\n'})
				line = append(line, prefix...)
				if complete {
					fc.countLine(line)
					line = line[:0]
				}
				chunk = rest
			}
			if forward && n > 0 {
				_, err := writer.Write(buf[:n])
				forward = err == nil
			}
			if readErr != nil {
				if len(line) > 0 {
					fc.nonFrames++
				}
				return
			}
		}
	}()
	return reader, fc
}

// nopCloser lets the SDK close its transport without closing the child's stdin.
type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func waitForChild(ctx context.Context, cmd *exec.Cmd, stdoutDone, stderrDone <-chan struct{}, interruptOutput func()) error {
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		<-stdoutDone
		<-stderrDone
		_ = cmd.Wait() // Once the child has answered, its exit status does not decide the protocol result.
	}()
	select {
	case <-waited:
		if ctx.Err() == nil {
			return nil
		}
	case <-ctx.Done():
		_ = cmd.Process.Kill() // The context may already have killed the child.
		interruptOutput()
		<-waited
	}
	return errors.New("stdout did not end")
}

// drive connects, lists the tools and makes the calls. It fills res as it goes, so a failure keeps what came before it.
func drive(ctx context.Context, words []string, steps []step, res *results, serverErr *bytes.Buffer) (failure error) {
	cmd := exec.CommandContext(ctx, words[0], words[1:]...)
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("child stdout: %w", err)
	}
	defer childOut.Close()
	childIn, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("child stdin: %w", err)
	}
	defer childIn.Close()
	childErr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("child stderr: %w", err)
	}
	defer childErr.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start child: %w", err)
	}
	sdkOut, frames := pumpStdout(childOut)
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(serverErr, childErr) // Keep stderr already read if shutdown interrupts the pipe.
	}()
	defer func() {
		_ = sdkOut.Close()  // A failed connect can leave the pump waiting for an SDK reader.
		_ = childIn.Close() // Closing stdin after the session lets the child finish.
		err := waitForChild(ctx, cmd, frames.done, stderrDone, func() {
			// Descendants may still hold both write ends after the command is killed.
			_ = childOut.Close()
			_ = childErr.Close()
		})
		res.StdoutNonFrames = frames.nonFrames
		if err != nil {
			failure = err
		} else if failure != nil && frames.nonFrames != 0 {
			// SDK decoding errors can quote fields from a malformed message.
			failure = errors.New("child stdout contained a non-protocol line")
		}
	}()
	client := sdk.NewClient(&sdk.Implementation{Name: "mcpdriver", Version: "v1"}, nil)
	session, err := client.Connect(ctx, &sdk.IOTransport{Reader: sdkOut, Writer: nopCloser{childIn}}, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer session.Close()
	if init := session.InitializeResult(); init != nil && init.ServerInfo != nil {
		res.Server.Name, res.Server.Version = init.ServerInfo.Name, init.ServerInfo.Version
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("tools/list: %w", err)
		}
		res.Tools = append(res.Tools, tool.Name)
	}
	for prompt, err := range session.Prompts(ctx, nil) {
		if err != nil {
			return fmt.Errorf("prompts/list: %w", err)
		}
		res.Prompts = append(res.Prompts, listPrompt(prompt))
	}
	for i, s := range steps {
		if s.Prompt != "" {
			call, err := getPrompt(ctx, session, i, s)
			if err != nil {
				return err
			}
			res.Calls = append(res.Calls, call)
			continue
		}
		args := s.Args
		if args == nil {
			args = map[string]any{}
		}
		out, err := session.CallTool(ctx, &sdk.CallToolParams{Name: s.Tool, Arguments: args})
		var refusal *jsonrpc.Error
		if errors.As(err, &refusal) {
			res.Calls = append(res.Calls, callResult{Index: i, Tool: s.Tool, Args: args, IsError: true, ErrorCode: refusal.Code, Text: refusal.Message})
			continue
		}
		if err != nil {
			return fmt.Errorf("call %d (%s): %w", i, s.Tool, err)
		}
		var text strings.Builder
		for _, c := range out.Content {
			if t, ok := c.(*sdk.TextContent); ok {
				text.WriteString(t.Text)
			}
		}
		res.Calls = append(res.Calls, callResult{Index: i, Tool: s.Tool, Args: args, IsError: out.IsError, Text: text.String(), Structured: out.StructuredContent})
	}
	return nil
}

func listPrompt(p *sdk.Prompt) listedPrompt {
	l := listedPrompt{Name: p.Name, Description: p.Description}
	for _, a := range p.Arguments {
		l.Arguments = append(l.Arguments, listedArgument{Name: a.Name, Required: a.Required})
	}
	return l
}

// getPrompt asks for one prompt. A refusal by the server is its answer, recorded with the JSON-RPC code; a request that got no
// answer is a protocol failure.
func getPrompt(ctx context.Context, session *sdk.ClientSession, index int, s step) (callResult, error) {
	call := callResult{Index: index, Prompt: s.Prompt, Arguments: s.Arguments}
	out, err := session.GetPrompt(ctx, &sdk.GetPromptParams{Name: s.Prompt, Arguments: s.Arguments})
	var refusal *jsonrpc.Error
	switch {
	case errors.As(err, &refusal):
		call.IsError, call.ErrorCode, call.Text = true, refusal.Code, refusal.Message
	case err != nil:
		return call, fmt.Errorf("call %d (prompt %s): %w", index, s.Prompt, err)
	default:
		var text []string
		for _, m := range out.Messages {
			if t, ok := m.Content.(*sdk.TextContent); ok {
				text = append(text, t.Text)
			}
		}
		call.Text = strings.Join(text, "\n")
	}
	return call, nil
}
