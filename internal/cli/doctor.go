package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/0xfelixli/manta/internal/api"
	"github.com/0xfelixli/manta/internal/diag"
	"github.com/0xfelixli/manta/internal/sysproxy"
)

var (
	doctorFix  bool
	doctorDeep bool
	doctorJSON bool
)

func init() {
	doctorCmd.Flags().BoolVar(&doctorFix, "fix", false, "Automatically repair common issues (stale PID, LAN DNS bypassing TUN)")
	doctorCmd.Flags().BoolVar(&doctorDeep, "deep", false, "Run active exit-IP stability probe (4 fresh connections) to detect upstream IP rotation")
	doctorCmd.Flags().BoolVar(&doctorJSON, "json", false, "Output diagnostic report as structured JSON")
	rootCmd.AddCommand(doctorCmd)
}

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
	Fixed  bool   `json:"fixed,omitempty"`
}

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Run end-to-end proxy, TUN, DNS, and connectivity diagnostics",
	RunE: func(cmd *cobra.Command, args []string) error {
		paths, cfg, mgr, client, err := loadContext()
		if err != nil {
			return err
		}

		var checks []doctorCheck

		// 1. Daemon & Controller API
		running, pid := mgr.IsRunning()
		var liveCfg *api.ConfigsResp
		if !running {
			c := doctorCheck{
				Name:   "Daemon & Controller",
				Status: "fail",
				Detail: "manta daemon is not running",
				Hint:   "Run `manta up --tun` or `manta up --sys`",
			}
			if doctorFix {
				if _, err := os.Stat(paths.PIDFile); err == nil {
					_ = os.Remove(paths.PIDFile)
					c.Detail += " (cleaned stale PID file)"
					c.Fixed = true
				}
			}
			checks = append(checks, c)
		} else {
			ver, vErr := client.Version()
			cfgResp, cErr := client.GetConfigs()
			if vErr != nil || cErr != nil {
				checks = append(checks, doctorCheck{
					Name:   "Daemon & Controller",
					Status: "fail",
					Detail: fmt.Sprintf("pid %d alive, but controller %s unreachable", pid, cfg.Controller),
					Hint:   "Check `manta logs` or restart with `manta down && manta up --tun`",
				})
			} else {
				liveCfg = cfgResp
				checks = append(checks, doctorCheck{
					Name:   "Daemon & Controller",
					Status: "ok",
					Detail: fmt.Sprintf("online (pid %d • mihomo %s • mode %s)", pid, ver.Version, strings.ToUpper(cfgResp.Mode)),
				})
			}
		}

		// 2. Mixed Inbound Port
		inboundAddr := fmt.Sprintf("127.0.0.1:%d", cfg.MixedPort)
		if conn, err := net.DialTimeout("tcp", inboundAddr, 1*time.Second); err == nil {
			_ = conn.Close()
			checks = append(checks, doctorCheck{
				Name:   "Inbound Proxy Port",
				Status: "ok",
				Detail: fmt.Sprintf("listening on %s (HTTP + SOCKS5)", inboundAddr),
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:   "Inbound Proxy Port",
				Status: "fail",
				Detail: fmt.Sprintf("%s is not accepting connections", inboundAddr),
				Hint:   "Ensure manta is running and port is not blocked",
			})
		}

		// 3. Traffic Capture (TUN / System Proxy)
		tunActive := liveCfg != nil && liveCfg.Tun.Enable
		sysActive := sysproxy.FastIsEnabled()
		switch {
		case tunActive && sysActive:
			checks = append(checks, doctorCheck{
				Name:   "Traffic Capture",
				Status: "ok",
				Detail: fmt.Sprintf("TUN (%s) + macOS System Proxy both active", emptyOr(liveCfg.Tun.Stack, "mixed")),
			})
		case tunActive:
			checks = append(checks, doctorCheck{
				Name:   "Traffic Capture",
				Status: "ok",
				Detail: fmt.Sprintf("TUN (%s) capturing all system & terminal traffic", emptyOr(liveCfg.Tun.Stack, "mixed")),
			})
		case sysActive:
			checks = append(checks, doctorCheck{
				Name:   "Traffic Capture",
				Status: "ok",
				Detail: "macOS System Proxy active (browser/apps proxied; use `manta up --tun` for terminal)",
			})
		default:
			checks = append(checks, doctorCheck{
				Name:   "Traffic Capture",
				Status: "warn",
				Detail: "neither TUN nor macOS System Proxy is enabled",
				Hint:   "Run `manta up --tun` or `manta sysproxy on`",
			})
		}

		// 4. macOS DNS & Fake-IP Hijack Check (when TUN is active)
		if runtime.GOOS == "darwin" && tunActive {
			dnsOut, _ := exec.Command("scutil", "--dns").Output()
			dnsText := string(dnsOut)
			lanDNSBypass := false
			for _, line := range strings.Split(dnsText, "\n") {
				l := strings.TrimSpace(line)
				if strings.HasPrefix(l, "nameserver[0]") &&
					(strings.Contains(l, "192.168.") || strings.Contains(l, "10.") || strings.Contains(l, "fe80:")) {
					lanDNSBypass = true
					break
				}
			}

			dnsFixed := false
			if lanDNSBypass && doctorFix {
				sysproxy.EnsureTunDNS()
				time.Sleep(300 * time.Millisecond)
				lanDNSBypass = false
				dnsFixed = true
			}

			hostOut, _ := exec.Command("dscacheutil", "-q", "host", "-a", "name", "google.com").Output()
			hostStr := string(hostOut)
			if strings.Contains(hostStr, "198.18.") {
				checks = append(checks, doctorCheck{
					Name:   "TUN DNS & Fake-IP",
					Status: "ok",
					Detail: "google.com resolves to Fake-IP (198.18.x.x) via utun hijack",
					Fixed:  dnsFixed,
				})
			} else if lanDNSBypass {
				checks = append(checks, doctorCheck{
					Name:   "TUN DNS & Fake-IP",
					Status: "warn",
					Detail: "macOS DNS points to LAN router (192.168.x.1 / fe80::1), bypassing utun",
					Hint:   "Run `manta doctor --fix` to switch DNS into utun Fake-IP hijack",
				})
			} else {
				checks = append(checks, doctorCheck{
					Name:   "TUN DNS & Fake-IP",
					Status: "warn",
					Detail: "google.com did not resolve to 198.18.x.x (may be using cached or direct DNS)",
					Hint:   "Run `manta conn close-all` or `manta doctor --fix`",
				})
			}
		}

		// 5. GeoIP / GeoSite Databases
		geoDB := filepath.Join(paths.RootDir, "geoip.metadb")
		countryDB := filepath.Join(paths.RootDir, "Country.mmdb")
		if st, err := os.Stat(geoDB); err == nil && st.Size() > 100*1024 {
			checks = append(checks, doctorCheck{
				Name:   "GeoIP Database",
				Status: "ok",
				Detail: fmt.Sprintf("geoip.metadb ready (%.1f MB)", float64(st.Size())/(1<<20)),
			})
		} else if st, err := os.Stat(countryDB); err == nil && st.Size() > 100*1024 {
			checks = append(checks, doctorCheck{
				Name:   "GeoIP Database",
				Status: "ok",
				Detail: fmt.Sprintf("Country.mmdb ready (%.1f MB)", float64(st.Size())/(1<<20)),
			})
		} else {
			checks = append(checks, doctorCheck{
				Name:   "GeoIP Database",
				Status: "warn",
				Detail: "GeoIP database not found yet (domestic CN routing may fall through)",
				Hint:   "mihomo downloads geoip.metadb automatically on first startup",
			})
		}

		// 6. Subscription Profile & Quota
		if cfg.ActiveProfile == "" {
			checks = append(checks, doctorCheck{
				Name:   "Subscription Profile",
				Status: "warn",
				Detail: "no active subscription profile configured",
				Hint:   "Run `manta sub add main <subscription-url>`",
			})
		} else if meta, ok := cfg.Profiles[cfg.ActiveProfile]; ok {
			status := "ok"
			detail := fmt.Sprintf("active: %s", cfg.ActiveProfile)
			hint := ""
			if q := meta.QuotaSummary(); q != "" {
				detail += " (" + q + ")"
			}
			if meta.Total > 0 && (meta.Upload+meta.Download)*100/meta.Total >= 90 {
				status = "warn"
				hint = "Traffic quota is above 90%"
			}
			if meta.Expire > 0 && time.Now().Unix() > meta.Expire {
				status = "fail"
				hint = "Subscription has expired; renew or update profile"
			}
			checks = append(checks, doctorCheck{
				Name:   "Subscription Profile",
				Status: status,
				Detail: detail,
				Hint:   hint,
			})
		}

		// 7. Live Outbound Proxy Connectivity & Exit IP
		var exitInfo *api.ExitIPInfo
		if running {
			proxyURL, _ := url.Parse("http://" + inboundAddr)
			hc := &http.Client{
				Timeout:   5 * time.Second,
				Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
			}
			start := time.Now()
			resp, err := hc.Get("https://www.gstatic.com/generate_204")
			rtt := time.Since(start).Milliseconds()
			if err != nil {
				checks = append(checks, doctorCheck{
					Name:   "Outbound Connectivity",
					Status: "fail",
					Detail: fmt.Sprintf("proxy request failed: %v", err),
					Hint:   "Run `manta node best` to switch to a healthy node",
				})
			} else {
				_ = resp.Body.Close()
				detail := fmt.Sprintf("HTTP %d via proxy in %dms", resp.StatusCode, rtt)
				if info, ipErr := api.FetchExitIP(cfg.MixedPort); ipErr == nil {
					exitInfo = info
					detail += fmt.Sprintf(" • Exit: %s (%s)", info.IP, info.CountryCode)
					if risk := diag.ClassifyIPRisk(info); risk != nil && risk.Datacenter {
						detail += fmt.Sprintf(" [%s datacenter]", risk.Provider)
					}
				}
				checks = append(checks, doctorCheck{
					Name:   "Outbound Connectivity",
					Status: "ok",
					Detail: detail,
				})
			}
		}

		// 8. Routing Consistency & Proxy Group Stability
		if running && liveCfg != nil {
			proxies, pErr := client.GetProxies()
			rules, _ := client.GetRules()
			var conns []api.ConnectionItem
			if cs, cErr := client.GetConnections(); cErr == nil && cs != nil {
				conns = cs.Connections
			}
			if pErr == nil {
				rep := diag.Analyze(liveCfg.Mode, rules, proxies, conns, exitInfo)
				plan := diag.BuildOptimizePlan(rep, proxies)

				pinnedOK := false
				alignedOK := false
				staleCleared := false
				if doctorFix {
					if len(plan.PinActions) > 0 {
						allOK := true
						for _, act := range plan.PinActions {
							if err := client.SelectProxy(act.Group, act.Node); err != nil {
								allOK = false
							}
						}
						pinnedOK = allOK
					}
					if len(plan.AlignActions) > 0 {
						allOK := true
						for _, act := range plan.AlignActions {
							if err := client.SelectProxy(act.Group, act.Node); err != nil {
								allOK = false
							}
						}
						alignedOK = allOK
					}
					if plan.CloseConnections {
						if err := client.CloseAllConnections(); err == nil {
							_ = client.FlushFakeIP()
							staleCleared = true
						}
					}
				}

				if rep.StaleConns > 0 {
					if staleCleared {
						checks = append(checks, doctorCheck{
							Name:   "Stale Connections",
							Status: "ok",
							Detail: fmt.Sprintf("cleared %d stale connection(s) from previous profile", rep.StaleConns),
							Fixed:  true,
						})
					} else {
						checks = append(checks, doctorCheck{
							Name:   "Stale Connections",
							Status: "warn",
							Detail: fmt.Sprintf("%d stale conn(s) from previous profile (%s)", rep.StaleConns, strings.Join(rep.StaleConnSamples, ", ")),
							Hint:   "Run `manta conn close-all` or `manta doctor --fix`",
						})
					}
				}

				if len(rep.SplitIssues) == 0 {
					checks = append(checks, doctorCheck{
						Name:   "Routing Consistency",
						Status: "ok",
						Detail: "Session-affinity domains (Google/Gemini, OpenAI, Claude) share consistent exits",
					})
				} else if alignedOK {
					checks = append(checks, doctorCheck{
						Name:   "Routing Consistency",
						Status: "ok",
						Detail: fmt.Sprintf("aligned %d group switch(es) to eliminate split-exit routing", len(plan.AlignActions)),
						Fixed:  true,
					})
				} else {
					parts := make([]string, 0, len(rep.SplitIssues))
					for _, iss := range rep.SplitIssues {
						parts = append(parts, iss.Summary)
					}
					checks = append(checks, doctorCheck{
						Name:   "Routing Consistency",
						Status: "warn",
						Detail: strings.Join(parts, "; "),
						Hint:   "Run `manta doctor --fix` or optimize in `manta tui` (4 Diagnostics)",
					})
				}

				var dynWarns []diag.DynamicGroupIssue
				for _, d := range rep.DynamicIssues {
					if d.Severity == diag.SeverityHigh || d.Severity == diag.SeverityWarn {
						dynWarns = append(dynWarns, d)
					}
				}
				if len(dynWarns) == 0 {
					checks = append(checks, doctorCheck{
						Name:   "Proxy Group Stability",
						Status: "ok",
						Detail: "Active proxy chains do not use LoadBalance or URLTest auto-switching",
					})
				} else if pinnedOK {
					checks = append(checks, doctorCheck{
						Name:   "Proxy Group Stability",
						Status: "ok",
						Detail: fmt.Sprintf("pinned %d dynamic group(s) to fixed leaf nodes", len(plan.PinActions)),
						Fixed:  true,
					})
				} else {
					parts := make([]string, 0, len(dynWarns))
					for _, d := range dynWarns {
						parts = append(parts, fmt.Sprintf("%s (%s)", d.TopGroup, d.DynamicType))
					}
					checks = append(checks, doctorCheck{
						Name:   "Proxy Group Stability",
						Status: "warn",
						Detail: fmt.Sprintf("Auto-switching groups active: %s", strings.Join(parts, ", ")),
						Hint:   "Run `manta doctor --fix` or pin fixed nodes in `manta tui` (4 Diagnostics)",
					})
				}
			}

			// 9. Optional Deep Probe: Multi-connection exit IP rotation check
			if doctorDeep {
				probeCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				probeRep, probeErr := api.ProbeExitIPStability(probeCtx, cfg.MixedPort, 4)
				cancel()
				if probeErr != nil {
					checks = append(checks, doctorCheck{
						Name:   "Exit IP Stability",
						Status: "warn",
						Detail: fmt.Sprintf("stability probe failed: %v", probeErr),
						Hint:   "Ensure outbound proxy connectivity is healthy and retry",
					})
				} else if probeRep.Rotating {
					checks = append(checks, doctorCheck{
						Name:   "Exit IP Stability",
						Status: "warn",
						Detail: fmt.Sprintf("Upstream IP rotation detected (%d/%d samples): %s", probeRep.Succeeded, probeRep.Samples, strings.Join(probeRep.UniqueIPs, " ≠ ")),
						Hint:   "Upstream node rotates exit IPs across connections; switch to a single-exit node",
					})
				} else {
					ip := "-"
					if len(probeRep.UniqueIPs) > 0 {
						ip = probeRep.UniqueIPs[0]
					}
					checks = append(checks, doctorCheck{
						Name:   "Exit IP Stability",
						Status: "ok",
						Detail: fmt.Sprintf("%d/%d fresh connections consistent (%s via %s)", probeRep.Succeeded, probeRep.Samples, ip, probeRep.Endpoint),
					})
				}

				aiCtx, aiCancel := context.WithTimeout(context.Background(), 10*time.Second)
				aiRep := api.ProbeAIUnlock(aiCtx, cfg.MixedPort)
				aiCancel()
				aiParts := make([]string, 0, len(aiRep.Results))
				for _, r := range aiRep.Results {
					switch r.Status {
					case "ok":
						aiParts = append(aiParts, fmt.Sprintf("%s ✓ (%dms)", r.Service, r.LatencyMs))
					case "captcha":
						aiParts = append(aiParts, fmt.Sprintf("%s ⚠ CAPTCHA", r.Service))
					case "blocked":
						aiParts = append(aiParts, fmt.Sprintf("%s ✗ Blocked", r.Service))
					default:
						aiParts = append(aiParts, fmt.Sprintf("%s ✗ %s", r.Service, r.Detail))
					}
				}
				if aiRep.AllAvailable() {
					checks = append(checks, doctorCheck{
						Name:   "AI Services Unlock",
						Status: "ok",
						Detail: strings.Join(aiParts, " • "),
					})
				} else {
					checks = append(checks, doctorCheck{
						Name:   "AI Services Unlock",
						Status: "warn",
						Detail: strings.Join(aiParts, " • "),
						Hint:   "Run `manta node best --for ai` or press 'o' in `manta tui` (4 Diagnostics)",
					})
				}
			}
		}

		healthy := true
		for _, c := range checks {
			if c.Status == "fail" {
				healthy = false
			}
		}

		if doctorJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{
				"healthy": healthy,
				"checks":  checks,
			})
		}

		summaryBadge := cliOnline.Render("● HEALTHY")
		if !healthy {
			summaryBadge = cliOffline.Render("✗ ISSUES FOUND")
		}
		fmt.Printf("%s  %s  %s\n\n", cliBadge.Render("MANTA DOCTOR"), summaryBadge, cliMuted.Render(fmt.Sprintf("(%d checks)", len(checks))))

		for _, c := range checks {
			icon := cliOnline.Render("✓")
			if c.Status == "warn" {
				icon = cliWarn.Render("⚠")
			} else if c.Status == "fail" {
				icon = cliOffline.Render("✗")
			}
			fixedTag := ""
			if c.Fixed {
				fixedTag = " " + cliOnline.Render("[fixed]")
			}
			fmt.Printf("  %s  %-22s %s%s\n", icon, cliVal.Render(c.Name), c.Detail, fixedTag)
			if c.Hint != "" {
				fmt.Printf("     %s %s\n", cliMuted.Render("↳"), cliMuted.Render(c.Hint))
			}
		}
		return nil
	},
}
