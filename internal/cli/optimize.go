package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/manta/internal/config"
	"github.com/0xfelixli/manta/internal/diag"
)

var (
	optimizeJSON     bool
	optimizeForceAI  bool
	optimizeNoVerify bool
)

func init() {
	optimizeCmd.Flags().BoolVar(&optimizeJSON, "json", false, "Output optimization summary as structured JSON")
	optimizeCmd.Flags().BoolVar(&optimizeForceAI, "force-ai", false, "Force AI node re-ranking and live unlock verification")
	optimizeCmd.Flags().BoolVar(&optimizeNoVerify, "no-verify", false, "Skip live Gemini/Claude/OpenAI unlock verification")
	rootCmd.AddCommand(optimizeCmd)
}

var optimizeCmd = &cobra.Command{
	Use:   "optimize",
	Short: "One-shot auto optimize: clear stale conns, pin dynamic groups, align split routing, and verify AI exit",
	RunE: func(cmd *cobra.Command, args []string) error {
		paths, cfg, mgr, client, err := loadContext()
		if err != nil {
			return err
		}
		if running, _ := mgr.IsRunning(); !running {
			return fmt.Errorf("manta daemon is not running; start with `manta up --tun` or `manta up --sys`")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		res, err := diag.RunAutoOptimize(ctx, diag.OptimizeOptions{
			Client:        client,
			MixedPort:     cfg.MixedPort,
			ForceSwitchAI: optimizeForceAI,
			VerifyAI:      !optimizeNoVerify,
			AddRules: func(newRules []string) (int, error) {
				existing := make(map[string]bool, len(cfg.CustomRules))
				for _, r := range cfg.CustomRules {
					existing[r] = true
				}
				var prepended []string
				for _, r := range newRules {
					if !existing[r] {
						prepended = append(prepended, r)
						existing[r] = true
					}
				}
				if len(prepended) == 0 {
					return 0, nil
				}
				cfg.CustomRules = append(prepended, cfg.CustomRules...)
				if err := config.Save(paths, cfg); err != nil {
					return 0, err
				}
				if err := config.BuildRuntimeConfig(paths, cfg); err != nil {
					return 0, err
				}
				if err := client.ReloadConfig(paths.RuntimeFile); err != nil {
					return 0, err
				}
				return len(prepended), nil
			},
		})
		if err != nil {
			return err
		}

		if optimizeJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}

		if len(res.Actions) == 0 {
			fmt.Printf("%s Already optimal — no routing, group, or AI exit issues found\n", cliOnline.Render("✓"))
		} else {
			fmt.Printf("%s Optimized: %s\n", cliOnline.Render("⚡"), strings.Join(res.Actions, " • "))
		}
		if res.ExitIP != nil && res.ExitIP.IP != "" {
			loc := strings.TrimSpace(res.ExitIP.CountryCode)
			if res.ExitIP.ISP != "" {
				fmt.Printf("  %s %s (%s • %s)\n", cliMuted.Render("Exit IP:"), cliVal.Render(res.ExitIP.IP), loc, res.ExitIP.ISP)
			} else {
				fmt.Printf("  %s %s (%s)\n", cliMuted.Render("Exit IP:"), cliVal.Render(res.ExitIP.IP), loc)
			}
		}
		if res.AIUnlock != nil && len(res.AIUnlock.Results) > 0 {
			var parts []string
			for _, item := range res.AIUnlock.Results {
				if item.Available {
					parts = append(parts, fmt.Sprintf("%s %s", item.Service, cliOnline.Render("✓")))
				} else {
					parts = append(parts, fmt.Sprintf("%s %s (%s)", item.Service, cliOffline.Render("✗"), item.Detail))
				}
			}
			fmt.Printf("  %s %s\n", cliMuted.Render("AI Unlock:"), strings.Join(parts, "  "))
		}
		return nil
	},
}
