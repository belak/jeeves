// Command jeeves keeps folders of media matching their metadata.
package main

import (
	"os"

	"github.com/belak/jeeves/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
