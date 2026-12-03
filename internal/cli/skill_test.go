package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"berthy/internal/manifest"
	berthyskill "berthy/skills/berthy"
)

func TestSkillDrift(t *testing.T) {
	code, skill, errs := runCLI("skill", "print")
	if code != 0 || errs != "" {
		t.Fatalf("skill print exit %d, stderr %q", code, errs)
	}
	for _, problem := range skillCommandProblems(berthyskill.Text) {
		t.Error(problem)
	}
	sections := regexp.MustCompile(`\(sections: ([^)]+)\)`).FindStringSubmatch(skill)
	if len(sections) == 0 {
		t.Fatal("skill docs section list is missing")
	}
	got := strings.Split(strings.ReplaceAll(sections[1], "`", ""), ", ")
	if want := manifest.SectionNames(); !slices.Equal(got, want) {
		t.Errorf("skill docs sections = %v, want %v", got, want)
	}

	_, example, found := strings.Cut(strings.ReplaceAll(skill, "\r\n", "\n"), "```yaml\n")
	example, _, closed := strings.Cut(example, "\n```")
	if !found || !closed {
		t.Fatal("skill example manifest fence is missing")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "berthy.yml"), []byte(example+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(dir, "dev"); err != nil {
		t.Errorf("skill example manifest: %v", err)
	}
}

func skillCommandProblems(skill string) []string {
	var problems []string
	start := regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])berthy[ \t]+([a-z][a-z0-9_-]*)`)
	for n, line := range strings.Split(skill, "\n") {
		for _, segment := range strings.Split(line, "`") {
			matches := start.FindAllStringSubmatchIndex(segment, -1)
			for i, match := range matches {
				end := len(segment)
				if i+1 < len(matches) {
					end = matches[i+1][0]
				}
				cmd := segment[match[2]:match[3]]
				args := strings.Fields(segment[match[1]:end])
				if err := checkSkillCommand(cmd, args); err != nil {
					problems = append(problems, fmt.Sprintf("SKILL.md:%d: berthy %s: %v", n+1, cmd, err))
				}
			}
		}
	}
	return problems
}

func checkSkillCommand(cmd string, args []string) error {
	if !slices.Contains(publicCommands, cmd) {
		return fmt.Errorf("unknown command %q", cmd)
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") {
			args[i] = strings.TrimRight(arg, ".,;:!?)]")
		}
	}
	if slices.Contains(readCommandNames, cmd) {
		return checkSkillReadFlags(cmd, args)
	}
	if !isDeploymentCommand(cmd) || (cmd == "config" && len(args) > 0 && args[0] == configSchemaSubcommand) {
		return nil
	}
	flags, err := parseDeploymentArgs(cmd, args)
	if err != nil {
		return err
	}
	// A plain-text invocation may have prose after its last argument.
	for {
		if _, ok := changeKey(cmd, flags.pos); ok {
			if flag, key := refusedFlag(cmd, flags); flag != "" {
				return fmt.Errorf("%s is not a flag of %s", flag, key)
			}
			return nil
		}
		if len(flags.pos) <= 1 {
			return fmt.Errorf("unknown subcommand in %q", strings.Join(args, " "))
		}
		flags.pos = flags.pos[:len(flags.pos)-1]
	}
}

func checkSkillReadFlags(cmd string, args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || isHelpFlag(arg) {
			continue
		}
		option, known := readFlags[arg]
		if !known || !option.appliesTo(cmd) {
			return fmt.Errorf("%s is not a flag of %s", arg, cmd)
		}
		if option.takesValue {
			i++
		}
	}
	return nil
}

func TestSkillCommandDrift(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
	}{
		{"fenced command", "```sh\nberthy frobnicate\n```", "unknown command \"frobnicate\""},
		{"plain change flag", "Run berthy deploy APP --bogus.", "unknown flag --bogus"},
		{"inline logs flag", "Read `berthy logs APP -e ENV --tails 500`.", "--tails"},
		{"manifest directory", "Use the .berthy directory.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := skillCommandProblems(tc.text)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Errorf("unexpected diagnostics: %q", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
				t.Errorf("got %q, want one diagnostic containing %q", problems, tc.want)
			}
		})
	}
}

const testSkillStamp = "<!-- berthy skill, written by berthy v1.2.3; berthy skill install replaces this file -->"

func TestSkillPrint(t *testing.T) {
	stampCLI(t, "v1.2.3")
	code, out, errs := runCLI("skill", "print")
	if code != 0 || errs != "" {
		t.Fatalf("skill print exit %d, stderr %q", code, errs)
	}
	if _, body, ok := strings.Cut(out, "\n---\n"+testSkillStamp+"\n"); !strings.HasPrefix(out, "---\nname: berthy\n") || !ok ||
		!strings.HasPrefix(body, "\n# Berthy\n") || strings.Count(out, testSkillStamp) != 1 {
		t.Fatalf("skill print needs one CLI version stamp after the frontmatter, got %.400q", out)
	}
}

func TestSkillInstall(t *testing.T) {
	for _, where := range []string{"default", "dir", "user"} {
		t.Run(where, func(t *testing.T) {
			stampCLI(t, "v1.2.3")
			t.Setenv("BERTHY_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
			t.Chdir(t.TempDir())
			args := []string{"skill", "install"}
			dir := filepath.Join(".agents", "skills")
			switch where {
			case "dir":
				dir = filepath.Join(t.TempDir(), "project skills")
				args = append(args, "--dir", dir)
			case "user":
				old := KeyHome
				home := t.TempDir()
				KeyHome = func() (string, error) { return home, nil }
				t.Cleanup(func() { KeyHome = old })
				dir = filepath.Join(home, dir)
				args = append(args, "--user")
			}
			path := filepath.Join(dir, "berthy", "SKILL.md")
			code, out, errs := runCLI(args...)
			if code != 0 || errs != "" || !strings.Contains(out, path) || !strings.Contains(out, "--dir .claude/skills") {
				t.Fatalf("install exit %d, stdout %q, stderr %q, want path %s and Claude Code option", code, out, errs, path)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, printed, _ := runCLI("skill", "print")
			if !strings.Contains(string(got), testSkillStamp) || string(got) != printed {
				t.Fatal("installed skill differs from stamped print output")
			}
			if runtime.GOOS != "windows" {
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if st.Mode().Perm() != 0644 {
					t.Errorf("file mode = %04o, want 0644", st.Mode().Perm())
				}
			}

			stampCLI(t, "v2.0.0")
			if where == "default" {
				crlf := strings.ReplaceAll(printed, "\n", "\r\n")
				if err := os.WriteFile(path, []byte(crlf), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if code, _, errs := runCLI(args...); code != 0 || errs != "" {
				t.Fatalf("reinstall exit %d, stderr %q", code, errs)
			}
			got, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(printed, "written by berthy v1.2.3", "written by berthy v2.0.0", 1); string(got) != want {
				t.Fatal("reinstall did not replace the skill with the new stamped version")
			}
		})
	}
}

func TestSkillInstallRefusesUnstampedFile(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"no marker", "# My skill\n"},
		{"marker below heading", "# My skill\n\n" + testSkillStamp + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSkillInstallRefusal(t, tc.body) })
	}
}

func checkSkillInstallRefusal(t *testing.T, body string) {
	t.Helper()
	t.Chdir(t.TempDir())
	path := filepath.Join(".agents", "skills", "berthy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	handWritten := "---\nname: berthy\n---\n\n" + body
	if err := os.WriteFile(path, []byte(handWritten), 0644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("skill", "install")
	if code != 1 || out != "" || !strings.Contains(errs, path) || !strings.Contains(errs, "was not written by berthy skill install") {
		t.Errorf("refusal exit %d, stdout %q, stderr %q", code, out, errs)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != handWritten {
		t.Error("install changed the hand-written skill")
	}
}

func TestSkillUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"install", "--bogus"},
		{"install", "--", "anything"},
		{"install", "--dir", "custom", "--user"},
		{"install", "--user", "--dir", "custom", "--help"},
		{"install", "--dir"},
		{"install", "-e", "prod"},
		{"install", "--config", "missing.json"},
		{"print", "--dir", "custom"},
		{"print", "--", "anything"},
	} {
		code, out, errs := runCLI(append([]string{"skill"}, args...)...)
		if code != 2 || out != "" || !strings.Contains(errs, "usage: berthy skill "+args[0]) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, want skill usage and exit 2", args, code, out, errs)
		}
	}
}
