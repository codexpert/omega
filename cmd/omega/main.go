// Omega is a terminal command centre for servers, GitHub and cloud services.
package main

import (
	"context"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/codexpert/omega/internal/app"
	"github.com/codexpert/omega/internal/cli"
	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/tui"
)

// version is set by scripts/build.sh for releases.
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		os.Exit(cli.Run(os.Args[1:], app.CLI(version)))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "omega:", err)
		os.Exit(1)
	}
}

func run() error {
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("the interface needs a terminal; see omega help for commands")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	a, err := app.New(cfg)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := a.Backend(context.Background(), version)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(tui.New(b)).Run()
	return err
}
