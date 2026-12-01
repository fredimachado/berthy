package agentclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// OperationEvent is one complete frame from an operation's event stream.
type OperationEvent struct {
	ID   uint64
	Kind string
	Data json.RawMessage
}

// OperationEventOptions selects the replay cursor, progress events and bounded snapshot mode.
type OperationEventOptions struct {
	After    uint64
	Progress bool
	Snapshot bool
}

// ReadOperationEvents makes one event stream attempt. Snapshot mode reads the entire bounded
// body before delivering frames. An HTTP refusal has a non-200 Result and no error.
func ReadOperationEvents(ctx context.Context, client *http.Client, target *Target,
	id string, opts OperationEventOptions, accept func(OperationEvent) error,
) (last uint64, result Result, err error) {
	address := operationURL(target, id, "/events")
	if opts.Progress {
		address.RawQuery = "progress=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return opts.After, Result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+target.Token)
	if opts.After != 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatUint(opts.After, 10))
	}
	resp, err := SendRequest(ctx, client, req, target.Token)
	if err != nil {
		return opts.After, Result{}, err
	}
	defer resp.Body.Close() //nolint:errcheck // The response read determines the result.
	result = Result{Status: resp.StatusCode, Older: IsOlderAgent(resp)}
	var body io.Reader = resp.Body
	if result.Status != http.StatusOK || opts.Snapshot {
		const limit = 1 << 20
		data, err := io.ReadAll(io.LimitReader(body, limit+1))
		if result.Status != http.StatusOK {
			if err == nil && len(data) <= limit {
				result.Data = data
			}
			return opts.After, result, nil
		}
		if err != nil {
			return opts.After, result, err
		}
		if len(data) > limit {
			return opts.After, result, ErrInvalidResponse
		}
		body = bytes.NewReader(data)
	}
	last, err = readOperationEvents(body, opts.After, accept)
	return last, result, err
}

type operationEventValidationError string

func (e operationEventValidationError) Error() string { return string(e) }
func (e operationEventValidationError) Unwrap() error { return ErrInvalidResponse }

// readOperationEvents commits only frames terminated by a blank line.
func readOperationEvents(r io.Reader, after uint64, accept func(OperationEvent) error) (last uint64, err error) {
	const maxLine = 1 << 20
	invalid := operationEventValidationError("invalid operation event frame")
	oversized := operationEventValidationError("operation event line too large")
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxLine+1)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			if i+1 > maxLine {
				return 0, nil, oversized
			}
			return i + 1, bytes.TrimSuffix(data[:i], []byte("\r")), nil
		}
		if atEOF && len(data) != 0 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return 0, nil, nil
	})
	last = after
	var event OperationEvent
	var idSet, kindSet, dataSet, pending bool
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if idSet || kindSet || dataSet {
				if !kindSet || !dataSet || (idSet && event.Kind == "terminal") || (!idSet && event.Kind != "terminal") || !utf8.Valid(event.Data) || !json.Valid(event.Data) {
					return last, invalid
				}
				if !idSet || event.ID > last {
					event.Data = append(json.RawMessage(nil), event.Data...)
					if idSet {
						last = event.ID
					}
					if err := accept(event); err != nil {
						if errors.Is(err, ErrStopEvents) {
							return last, nil
						}
						return last, err
					}
				}
			}
			event = OperationEvent{}
			idSet, kindSet, dataSet, pending = false, false, false, false
			continue
		}
		pending = true
		if line[0] == ':' {
			continue
		}
		key, value, ok := strings.Cut(string(line), ":")
		if !ok {
			return last, invalid
		}
		value = strings.TrimPrefix(value, " ")
		switch key {
		case "id":
			if idSet || value == "" {
				return last, invalid
			}
			for _, ch := range value {
				if ch < '0' || ch > '9' {
					return last, invalid
				}
			}
			event.ID, err = strconv.ParseUint(value, 10, 64)
			if err != nil || event.ID == 0 {
				return last, invalid
			}
			idSet = true
		case "event":
			if kindSet || value == "" {
				return last, invalid
			}
			for _, ch := range value {
				if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '_' {
					return last, invalid
				}
			}
			event.Kind, kindSet = value, true
		case "data":
			if dataSet {
				return last, invalid
			}
			event.Data, dataSet = json.RawMessage(value), true
		default:
			return last, invalid
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return last, oversized
		}
		return last, err
	}
	if pending {
		return last, io.ErrUnexpectedEOF
	}
	return last, nil
}
