package version

import "fmt"

// Build-time variables populated via -ldflags.
var (
	Version = "dev"
	Commit  = "none"
	Date    = ""
)

// Summary returns a concise version label such as "v0.6.0 (abc1234)" or "dev".
func Summary() string {
	if Commit != "" && Commit != "none" {
		return fmt.Sprintf("%s (%s)", Version, Commit)
	}
	return Version
}
