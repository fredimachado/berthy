package fake

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
)

// runJQ records the call and runs the real jq with the same arguments and stdio, so the tests see
// every jq argument the sh script passes.
func runJQ(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fx, ok := openFixture("jq", args, stderr)
	if !ok {
		return 99
	}
	if fx.st.RealJQ == "" {
		fx.violate("fake jq has no real jq")
		return 99
	}
	cmd := exec.Command(fx.st.RealJQ, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 99
	}
	return 0
}
