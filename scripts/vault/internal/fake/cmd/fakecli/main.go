package main

import (
	"os"

	"kedgr/scripts/vault/internal/fake"
)

func main() {
	os.Exit(fake.Run(os.Args, os.Stdin, os.Stdout, os.Stderr))
}
