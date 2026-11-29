package cli

import (
	"github.com/spf13/cobra"

	"github.com/0xfelixli/manta/internal/api"
	"github.com/0xfelixli/manta/internal/config"
	"github.com/0xfelixli/manta/internal/core"
	"github.com/0xfelixli/manta/internal/version"
)

var rootCmd = &cobra.Command{
	Use:           "manta",
	Short:         "Manta — a sleek CLI proxy manager powered by mihomo",
	Version:       version.Summary(),
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	rootCmd.CompletionOptions.DisableDefaultCmd = true
}

// Execute runs the root CLI command.
func Execute() error {
	return rootCmd.Execute()
}

func loadContext() (config.Paths, *config.AppConfig, *core.Manager, *api.Client, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return config.Paths{}, nil, nil, nil, err
	}
	cfg, err := config.Load(paths)
	if err != nil {
		return config.Paths{}, nil, nil, nil, err
	}
	mgr := core.NewManager(paths, cfg)
	client := api.NewClient(cfg.Controller, cfg.Secret)
	return paths, cfg, mgr, client, nil
}
