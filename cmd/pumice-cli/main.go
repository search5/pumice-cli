package main

import (
	"os"
	"runtime"

	"golang.org/x/term"

	"github.com/search5/pumice-cli/internal/cli"
	"github.com/search5/pumice-cli/internal/config"
	"github.com/search5/pumice-cli/internal/obsidian"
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
	home, _ := os.UserHomeDir()
	os.Exit(cli.Run(os.Args[1:], cli.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, cli.Env{
		ConfigPath: path, Hostname: host, GOOS: runtime.GOOS,
		Home: home, Getenv: os.Getenv,
		Interactive:     term.IsTerminal(int(os.Stdin.Fd())),
		ObsidianRunning: func() bool { return obsidian.IsRunning(runtime.GOOS) },
	}))
}
