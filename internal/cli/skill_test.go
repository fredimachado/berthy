package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"berthy/internal/manifest"
)

func TestSkillDrift(t *testing.T) {
	code, skill, errs := runCLI("skill", "print")
	if code != 0 || errs != "" {
		t.Fatalf("skill print exit %d, stderr %q", code, errs)
	}
	commands := regexp.MustCompile("`berthy ([a-z][a-z-]*)([ \\t][^`]+)?`")
	for _, match := range commands.FindAllStringSubmatch(skill, -1) {
		cmd := match[1]
		if !slices.Contains(publicCommands, cmd) {
			t.Errorf("skill names unknown command %q in %s", cmd, match[0])
			continue
		}
		args := strings.Fields(match[2])
		if !isDeploymentCommand(cmd) || (cmd == "config" && len(args) > 0 && args[0] == configSchemaSubcommand) {
			continue
		}
		flags, err := parseDeploymentArgs(cmd, args)
		if err != nil {
			t.Errorf("skill command %s: %v", match[0], err)
			continue
		}
		if _, ok := changeKey(cmd, flags.pos); !ok {
			t.Errorf("skill names unknown subcommand in %s", match[0])
		} else if flag, key := refusedFlag(cmd, flags); flag != "" {
			t.Errorf("skill uses %s on %s, which does not accept it", flag, key)
		}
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
	t.Chdir(t.TempDir())
	path := filepath.Join(".agents", "skills", "berthy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	const handWritten = "---\nname: berthy\n---\n\n# My skill\n"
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
