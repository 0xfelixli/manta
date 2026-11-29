package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/manta/internal/version"
)

var versionJSON bool

func init() {
	versionCmd.Flags().BoolVar(&versionJSON, "json", false, "Output version metadata as JSON")
	rootCmd.AddCommand(versionCmd)
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print manta version, build info, and embedded mihomo version",
	RunE: func(cmd *cobra.Command, args []string) error {
		mihomoVer := ""
		if _, _, mgr, client, err := loadContext(); err == nil {
			if running, _ := mgr.IsRunning(); running {
				if v, err := client.Version(); err == nil && v != nil {
					mihomoVer = v.Version
				}
			}
		}

		if versionJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]string{
				"version":        version.Version,
				"commit":         version.Commit,
				"date":           version.Date,
				"go":             runtime.Version(),
				"platform":       runtime.GOOS + "/" + runtime.GOARCH,
				"mihomo_version": mihomoVer,
			})
		}

		fmt.Printf("%s  %s\n", cliBadge.Render("MANTA"), cliVal.Render(version.Summary()))
		if version.Date != "" {
			fmt.Printf("Built:    %s\n", version.Date)
		}
		fmt.Printf("Runtime:  %s (%s/%s)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
		if mihomoVer != "" {
			fmt.Printf("Mihomo:   %s (online)\n", mihomoVer)
		}
		return nil
	},
}
