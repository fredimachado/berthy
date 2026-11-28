package cli

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type guideSample struct {
	name        string
	line        int
	first, last int
	text        string
}

var guideMarker = regexp.MustCompile(`^<!-- berthy-output: ([A-Za-z0-9][A-Za-z0-9._-]*\.golden)(?: lines=([0-9]+)-([0-9]+))? -->$`)
var guideFence = regexp.MustCompile("^(`{3,}|~{3,})")

func readGuideSamples(guide string) ([]guideSample, error) {
	lines := strings.Split(strings.ReplaceAll(guide, "\r\n", "\n"), "\n")
	var samples []guideSample
	var fence string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if fence != "" {
			if strings.TrimSpace(line) == fence {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "<!-- berthy-output") {
			match := guideMarker.FindStringSubmatch(line)
			if match == nil {
				return nil, fmt.Errorf("docs/user-guide.md:%d: invalid output marker", i+1)
			}
			sample := guideSample{name: match[1], line: i + 3}
			if match[2] != "" {
				var err error
				sample.first, err = strconv.Atoi(match[2])
				if err != nil {
					return nil, fmt.Errorf("docs/user-guide.md:%d: %s invalid line range", i+1, sample.name)
				}
				sample.last, err = strconv.Atoi(match[3])
				if err != nil || sample.first < 1 || sample.last < sample.first {
					return nil, fmt.Errorf("docs/user-guide.md:%d: %s invalid line range", i+1, sample.name)
				}
			}
			if i+1 >= len(lines) || lines[i+1] != "```text" {
				return nil, fmt.Errorf("docs/user-guide.md:%d: %s expected text fence", i+1, sample.name)
			}
			start := i + 2
			end := start
			for end < len(lines) && lines[end] != "```" {
				end++
			}
			if end == len(lines) {
				return nil, fmt.Errorf("docs/user-guide.md:%d: %s unclosed output fence", i+1, sample.name)
			}
			if end > start {
				sample.text = strings.Join(lines[start:end], "\n") + "\n"
			}
			samples = append(samples, sample)
			i = end
			continue
		}
		if match := guideFence.FindStringSubmatch(line); match != nil {
			fence = match[1]
		}
	}
	return samples, nil
}

func checkGuideSample(t *testing.T, sample guideSample, capture string) {
	t.Helper()
	capture = strings.ReplaceAll(capture, "\r\n", "\n")
	if sample.first != 0 {
		lines := strings.SplitAfter(capture, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if sample.last > len(lines) {
			t.Errorf("docs/user-guide.md:%d: %s lines %d-%d exceed %d captured lines", sample.line-2, sample.name, sample.first, sample.last, len(lines))
			return
		}
		capture = strings.Join(lines[sample.first-1:sample.last], "")
	}
	if capture == sample.text {
		return
	}
	wantLines, gotLines := strings.Split(sample.text, "\n"), strings.Split(capture, "\n")
	for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
		if i >= len(wantLines) {
			t.Errorf("docs/user-guide.md:%d: %s unexpected captured line %q", sample.line+i, sample.name, gotLines[i])
			return
		}
		if i >= len(gotLines) {
			t.Errorf("docs/user-guide.md:%d: %s missing captured line %q", sample.line+i, sample.name, wantLines[i])
			return
		}
		if wantLines[i] != gotLines[i] {
			t.Errorf("docs/user-guide.md:%d: %s guide %q, capture %q", sample.line+i, sample.name, wantLines[i], gotLines[i])
			return
		}
	}
}

func TestGuideOutputMarkers(t *testing.T) {
	guide := "Intro\r\n<!-- berthy-output: ps.golden -->\r\n```text\r\nfirst \r\n\r\n```\r\n```bash\r\n<!-- berthy-output: ignored.golden -->\r\n```\r\n<!-- berthy-output: ps.golden lines=2-3 -->\r\n```text\r\n  kind: image\r\n  name: web\r\n```\r\n"
	want := []guideSample{
		{name: "ps.golden", line: 4, text: "first \n\n"},
		{name: "ps.golden", line: 12, first: 2, last: 3, text: "  kind: image\n  name: web\n"},
	}
	got, err := readGuideSamples(guide)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("samples = %#v, want %#v", got, want)
	}
	for name, input := range map[string]string{
		"malformed prefix": "<!-- berthy-output ps.golden -->\n```text\nx\n```\n",
		"broken marker":    "<!-- berthy-output: ps.golden lines=3-2 -->\n```text\nx\n```\n",
		"missing close":    "<!-- berthy-output: ps.golden -->\n```text\nx\n",
		"missing fence":    "<!-- berthy-output: ps.golden -->\ntext\n",
		"unsafe filename":  "<!-- berthy-output: ../ps.golden -->\n```text\nx\n```\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readGuideSamples(input); err == nil {
				t.Error("expected an error")
			}
		})
	}
}
