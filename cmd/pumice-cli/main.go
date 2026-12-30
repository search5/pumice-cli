package main

import (
	"os"
	"runtime"

	"github.com/search5/pumice-cli/internal/cli"
	"github.com/search5/pumice-cli/internal/config"
)

func main() {
	path, err := config.Path()
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(2)
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "unknown"
	}
	os.Exit(cli.Run(os.Args[1:], cli.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, cli.Env{ConfigPath: path, Hostname: host, GOOS: runtime.GOOS}))
}
