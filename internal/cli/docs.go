package cli

import (
	"fmt"
	"io"
	"strings"

	"berthy/internal/manifest"
)

// runDocs prints the manifest reference, or one section of it. It is local: it reads the reference built into this binary,
// so it needs no agent, no manifest and no CLI configuration.
func runDocs(args []string, out, errout io.Writer) int {
	if code, ok := manualHelp(args, out, errout, "docs [SECTION]", nil, nil); ok {
		return code
	}
	var section string
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(errout, "unknown flag %s\n", a)
			return 2
		case section != "":
			fmt.Fprintln(errout, "docs takes at most one section")
			return 2
		default:
			section = a
		}
	}
	text, err := manifest.ReferenceText(section)
	if err != nil {
		fmt.Fprintln(errout, err)
		return 2
	}
	fmt.Fprint(out, text)
	return 0
}

const configSchemaSubcommand = "schema"

func configSchemaFlags(overlay *bool) localFlags {
	return localFlags{localBoolFlag("--overlay", overlay)}
}

// runConfigSchema prints the JSON Schema of the manifest, or with --overlay of an overlay. It is local, like docs, and takes
// no -e: the schema is the same for every environment.
func runConfigSchema(args []string, out, errout io.Writer) int {
	var overlay bool
	flags := configSchemaFlags(&overlay)
	if code, ok := flags.help(args, out, errout, "config schema [flags]"); ok {
		return code
	}
	if arg, ok := flags.parse(args); !ok {
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(errout, "%s is not a flag of config schema\n", arg)
		} else {
			fmt.Fprintln(errout, "config schema takes no argument")
		}
		return 2
	}
	schema, err := manifest.JSONSchema(overlay)
	if err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	if _, err := out.Write(schema); err != nil {
		fmt.Fprintln(errout, "cannot write schema")
		return 1
	}
	return 0
}
