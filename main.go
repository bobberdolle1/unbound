package main

import (
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unbound/engine"
	"unbound/engine/autotunevnext"
	"unbound/engine/providers"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	attachConsole()
	if err := verifyAdjacentBundle(); err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка целостности пакета UNBOUND: %v\n", err)
		os.Exit(1)
	}
	cliMode := flag.Bool("cli", false, "Run in headless CLI mode")
	profileName := flag.String("profile", "", "Profile to use in CLI mode (default: interactive selection)")
	autoTuneMode := flag.Bool("autotune", false, "Start a profile only if it restores TLS targets without regressions")
	autoTuneVNextMode := flag.Bool("autotune-vnext", false, "Run experimental AutoTune vNext without activating a selected strategy")
	autoTuneVNextTarget := flag.String("autotune-vnext-target", "", "Explicit HTTPS target for --autotune-vnext")
	servicePreset := flag.String("service-preset", "", "Bounded multi-host service preset for --autotune-vnext (youtube or discord)")
	applyServiceStrategy := flag.String("apply-service-strategy", "", "Revalidate and temporarily run this service strategy ID (requires --run-duration)")
	testMode := flag.Bool("test", false, "Run quick connectivity diagnostic probe for targets and exit")
	observeURL := flag.String("observe", "", "Run a read-only TCP/TLS/HTTP observation for an HTTPS URL")
	observeProtocol := flag.String("observe-protocol", "tcp", "Observation transport: tcp or quic")
	observeFamily := flag.String("observe-ip-family", "any", "Observation address family: 4, 6, or any")
	observeTimeout := flag.Duration("observe-timeout", 0, "Overall read-only observation timeout")
	observeSave := flag.Bool("observe-save", false, "Persist a redacted observation JSON under Unbound data")
	var attributeFiles, attributeControlFiles, autoTuneVNextControls stringList
	flag.Var(&attributeFiles, "attribute", "Read an observation JSON file for pure failure attribution; repeat for multiple target files")
	flag.Var(&attributeControlFiles, "attribute-control", "Read an observation JSON file as a compatible control cohort; repeat as needed")
	flag.Var(&autoTuneVNextControls, "autotune-vnext-control", "HTTPS control target for --autotune-vnext; repeat as needed")
	installService := flag.Bool("install-service", false, "Register autostart service for Unbound")
	uninstallService := flag.Bool("uninstall-service", false, "Remove autostart service for Unbound")
	jsonOutput := flag.Bool("json", false, "Output profile list, status, or observation in JSON format")
	trayMode := flag.Bool("tray", false, "Start minimized to system tray")
	debugMode := flag.Bool("debug", false, "Enable verbose debug logging")
	showVersion := flag.Bool("version", false, "Print the version and exit")
	listProfiles := flag.Bool("list-profiles", false, "List the profiles available on this platform and exit")
	controlMode := flag.Bool("control", false, "Run interactive Control Center menu in CLI")
	runDuration := flag.Duration("run-duration", 0, "Stop CLI automatically after this duration (0 = wait for signal)")
	acceptanceTest := flag.Bool("acceptance-test", false, "Run elevated WinDivert kernel driver acceptance test and exit")
	flag.Usage = func() {
		fmt.Printf("UNBOUND v%s (%s/%s)\n", engine.Version, runtime.GOOS, runtime.GOARCH)
		fmt.Println("Usage: unbound [options]")
		fmt.Println("Options:")
		flag.PrintDefaults()
		fmt.Println("\nExamples:")
		fmt.Println("  unbound --cli                                Run headless CLI mode")
		fmt.Println("  unbound --cli --autotune                     Start a profile only on improvement")
		fmt.Println("  unbound --cli --autotune-vnext --autotune-vnext-target https://example.com")
		fmt.Println("  unbound --cli --autotune-vnext --service-preset youtube")
		fmt.Println("  unbound --cli --profile=\"Alternative 2\"       Start CLI with specific profile")
		fmt.Println("  unbound --test                               Run quick connectivity diagnostic probe")
		fmt.Println("  unbound --observe https://example.com --json Run read-only stage observation")
		fmt.Println("  unbound --list-profiles --json               List profiles in JSON format")
		fmt.Println("  unbound --install-service                    Enable OS autostart service")
		fmt.Println("  unbound --uninstall-service                  Disable OS autostart service")
		fmt.Println("  unbound --control                            Open the interactive Control Center")
	}

	flag.Parse()
	if err := validateServiceApply(*autoTuneVNextMode, *servicePreset, *applyServiceStrategy, *runDuration); err != nil {
		log.Fatal(err)
	}
	if !isBindingsBuild() {
		if relaunched, err := relaunchElevatedIfNeeded(requiresElevationForMode(*showVersion, *testMode, *observeURL != "", len(attributeFiles) > 0, *listProfiles, *cliMode, *autoTuneMode || *autoTuneVNextMode, *installService, *uninstallService, *controlMode, *acceptanceTest)); err != nil {
			log.Fatalf("Failed to request administrator privileges: %v", err)
		} else if relaunched {
			return
		}
	}

	if *acceptanceTest {
		code := runAcceptanceTest()
		if err := engine.CleanupExtractedAssets(); err != nil {
			fmt.Printf("Runtime cleanup: FAIL (%v)\n", err)
			if code == 0 {
				code = 6
			}
		}
		if code == 0 && runtime.GOOS == "windows" {
			fmt.Println(" ALL CHECKS PASSED: KERNEL_RUNTIME_VERIFIED")
		}
		os.Exit(code)
	}

	if *showVersion {
		identity := engine.CurrentBuildIdentity()
		if *jsonOutput {
			if err := json.NewEncoder(os.Stdout).Encode(identity); err != nil {
				log.Fatalf("encode build identity: %v", err)
			}
		} else {
			fmt.Printf("unbound %s (%s/%s)\n", identity.Version, identity.OS, identity.Arch)
		}
		return
	}

	if *observeURL != "" {
		runObservation(*observeURL, *observeProtocol, *observeFamily, *observeTimeout, *observeSave, *jsonOutput)
		return
	}
	if len(attributeFiles) > 0 {
		runAttribution(attributeFiles, attributeControlFiles, *jsonOutput)
		return
	}

	if *testMode {
		runTestProbe()
		return
	}

	if *installService {
		if err := setAutoStartCLI(true); err != nil {
			log.Fatalf("Failed to enable auto-start: %v", err)
		}
		fmt.Println("✓ Auto-start enabled successfully")
		return
	}

	if *uninstallService {
		if err := setAutoStartCLI(false); err != nil {
			log.Fatalf("Failed to disable auto-start: %v", err)
		}
		fmt.Println("✓ Auto-start disabled successfully")
		return
	}

	if *listProfiles {
		if *jsonOutput {
			runListProfilesJSON(*debugMode)
		} else {
			runListProfiles(*debugMode)
		}
		return
	}
	if *controlMode {
		runControlCenterMenu(*debugMode)
		return
	}

	if *cliMode || *autoTuneMode || *autoTuneVNextMode {
		if err := runHeadlessMode(*profileName, *autoTuneMode, *autoTuneVNextMode, *autoTuneVNextTarget, *servicePreset, *applyServiceStrategy, autoTuneVNextControls, *debugMode, *runDuration); err != nil {
			log.Fatal(err)
		}
		return
	}
	app := NewApp()
	app.startMinimized = *trayMode
	app.debugMode = *debugMode

	// Single-instance guard: a second launch (double-click, installer
	// "run after finish", scheduled task racing a manual start) must never
	// spawn a competing engine instance. Forward to the first process and
	// bring its window up instead.
	singleInstanceID := "unbound-bobberdolle1"
	if user := os.Getenv("USERNAME"); user != "" {
		singleInstanceID += "-" + strings.ToLower(user)
	} else if user := os.Getenv("USER"); user != "" {
		singleInstanceID += "-" + strings.ToLower(user)
	}

	err := wails.Run(&options.App{
		Title:             "UNBOUND",
		Width:             940,
		Height:            700,
		MinWidth:          360,
		MinHeight:         560,
		Frameless:         true,
		DisableResize:     false,
		HideWindowOnClose: true,
		// The window is never created visible when autostart/boot asked for a
		// quiet start: --tray sets StartHidden so there is no show-then-hide
		// flash on the desktop.
		StartHidden:   app.startMinimized,
		OnBeforeClose: app.onBeforeClose,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 10, G: 10, B: 10, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []interface{}{
			app,
		},
		Menu: getAppMenu(app),
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: singleInstanceID,
			OnSecondInstanceLaunch: func(secondInstanceData options.SecondInstanceData) {
				app.ShowFromTray()
			},
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			DisableWindowIcon:    false,
		},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarHiddenInset(),
			About: &mac.AboutInfo{
				Title:   "UNBOUND",
				Message: "Ultimate DPI bypass engine",
			},
		},
	})

	if err != nil {
		log.Fatal(err)
	}
}

func requiresElevationForMode(showVersion, testMode, observeMode, attributeMode, listProfiles, cliMode, autoTuneMode, installService, uninstallService, controlMode, acceptanceTest bool) bool {
	if acceptanceTest {
		return true
	}
	return !(showVersion || testMode || observeMode || attributeMode || listProfiles || cliMode || autoTuneMode || installService || uninstallService || controlMode)
}

func runAcceptanceTest() int {
	fmt.Printf("=== UNBOUND v%s — Elevated WinDivert Kernel Acceptance ===\n", engine.Version)

	if runtime.GOOS != "windows" {
		fmt.Printf("[SKIP] WinDivert acceptance test is only applicable on Windows (current: %s)\n", runtime.GOOS)
		return 0
	}

	// 1. Verify elevation
	hasPriv, err := checkAdminPrivileges()
	if err != nil || !hasPriv {
		fmt.Println("Administrator: FAIL (Elevation required. Run from an elevated prompt)")
		return 1
	}
	fmt.Println("Administrator: PASS")

	// 2. Extract and verify engine assets
	assets, err := engine.ExtractAssets()
	if err != nil {
		fmt.Printf("Engine assets integrity: FAIL (Extraction failed: %v)\n", err)
		return 2
	}
	winwsPath := filepath.Join(assets.BinDir, "winws2.exe")
	if _, err := os.Stat(winwsPath); err != nil {
		fmt.Printf("Engine assets integrity: FAIL (winws2.exe not found at %s: %v)\n", winwsPath, err)
		return 2
	}
	fmt.Println("Engine assets integrity: PASS")

	// 3. Construct canonical bidirectional test filter via GenerateWinDivertFilterForIPs
	targetIP := net.ParseIP("1.1.1.1")
	testFilter, err := engine.GenerateWinDivertFilterForIPs([]net.IP{targetIP}, []int{443}, "tcp")
	if err != nil {
		fmt.Printf("Filter construction: FAIL (%v)\n", err)
		return 3
	}

	// 4. Launch winws2 with official base scripts and candidate desync args
	runner, err := engine.NewDefaultCandidateRunner()
	if err != nil {
		fmt.Printf("Runner initialization: FAIL (%v)\n", err)
		return 3
	}
	cand := engine.StrategyCandidate{
		ID:          "acceptance_cand",
		Name:        "Acceptance MultiSplit",
		Protocol:    "TLS1.3",
		Zapret2Args: []string{"--payload=tls_client_hello", "--lua-desync=multisplit:pos=midsld"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := executeAcceptanceProbe(ctx, runner, cand, testFilter, targetIP); err != nil {
		fmt.Printf("\nACCEPTANCE FAILED:\nStage: %s\nRoot cause: %v\n", "WinDivert TLS 1.3 packet desync handshake", err)
		return 5
	}
	return 0
}

func executeAcceptanceProbe(ctx context.Context, runner engine.CandidateRunner, cand engine.StrategyCandidate, testFilter string, targetIP net.IP) error {
	proc, err := runner.StartCandidate(ctx, cand, testFilter)
	if err != nil {
		return fmt.Errorf("winws2 start failed: %w", err)
	}
	pid := proc.PID()
	fmt.Printf("winws2 PID: %d\n", pid)

	// Verify exact CAPTURE_READY state
	if proc.State() != engine.ProcessStateCaptureReady {
		return errors.Join(fmt.Errorf("CAPTURE_READY: FAIL (Unexpected process state %v)", proc.State()), proc.Stop())
	}
	fmt.Println("CAPTURE_READY: PASS")
	fmt.Printf("Captured remote IP: %s\n", targetIP.String())

	// Run real TLS 1.3 handshake probe pinned to captured IP
	ce := engine.NewConnectivityEngine(4 * time.Second)
	ce.PinHost("cloudflare-dns.com", targetIP)
	probeRes := ce.ProbeTLSVersion(ctx, "cloudflare-dns.com:443", tls.VersionTLS13)
	if probeRes.Status != engine.StatusPass {
		return errors.Join(fmt.Errorf("TLS handshake: FAIL (%s: %s)", probeRes.Status, probeRes.Error), proc.Stop())
	}
	fmt.Println("TLS handshake: PASS")

	// Verify candidate process still alive after TLS handshake
	if !proc.Alive() {
		return errors.Join(fmt.Errorf("Candidate alive after TLS: FAIL (Process died during handshake: %v)", proc.WaitErr()), proc.Stop())
	}
	fmt.Println("Candidate alive after TLS: PASS")

	// Stop requested and verified process exit
	fmt.Println("Stop requested: PASS")
	if stopErr := proc.Stop(); stopErr != nil {
		return fmt.Errorf("Process exit confirmed: FAIL (Stop returned error: %w)", stopErr)
	}
	if proc.Alive() {
		return errors.New("Process exit confirmed: FAIL (Process still running after Stop)")
	}
	fmt.Println("Process exit confirmed: PASS")
	return nil
}

// newHeadlessManager performs the setup shared by --cli and --list-profiles.
func newHeadlessManager(debugMode bool) (*providers.ProviderManager, *engine.AssetPaths) {
	assets, err := engine.ExtractAssets()
	if err != nil {
		log.Fatalf("Failed to extract assets: %v", err)
	}

	listsDir, err := engine.GetListsDir()
	if err != nil {
		listsDir = assets.ListDir
	}

	manager := providers.NewProviderManager()
	registerHeadlessProvider(manager, assets, listsDir, debugMode)
	return manager, assets
}

func runListProfilesJSON(debugMode bool) {
	manager, _ := newHeadlessManager(debugMode)
	defer func() { _ = engine.CleanupExtractedAssets() }()
	res := make(map[string][]string)
	for _, name := range manager.GetEngineNames() {
		res[name] = manager.GetProfiles(name)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
}

func runListProfiles(debugMode bool) {
	attachConsole()

	manager, _ := newHeadlessManager(debugMode)
	defer func() { _ = engine.CleanupExtractedAssets() }()
	fmt.Printf("UNBOUND v%s (%s/%s) — Available Profiles:\n", engine.Version, runtime.GOOS, runtime.GOARCH)
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	for _, name := range manager.GetEngineNames() {
		fmt.Printf("Engine: %s\n", name)
		for i, profile := range manager.GetProfiles(name) {
			fmt.Printf("  [%d] %s\n", i+1, profile)
		}
	}
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
}

func runTestProbe() {
	fmt.Println("\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("🔍 UNBOUND - Connectivity Diagnostic Probe")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	targets := []struct{ Name, URL string }{
		{"YouTube", "https://www.youtube.com"},
		{"Discord", "https://discord.com"},
		{"Instagram", "https://www.instagram.com"},
		{"Cloudflare", "https://1.1.1.1"},
		{"Ozon", "https://www.ozon.ru"},
	}
	for _, t := range targets {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		lat, err := engine.SimplePing(ctx, t.URL)
		cancel()
		if err == nil {
			fmt.Printf("  ✓ %-12s OK   (%d ms)\n", t.Name, lat.Milliseconds())
		} else {
			fmt.Printf("  ✗ %-12s FAIL (%v)\n", t.Name, err)
		}
	}
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
}

func validateAutoTuneVNextCLIOptions(runAutoTune, runAutoTuneVNext bool, autoTuneVNextTarget, servicePreset string) error {
	if !runAutoTuneVNext {
		if strings.TrimSpace(servicePreset) != "" {
			return errors.New("--service-preset requires --autotune-vnext")
		}
		return nil
	}
	if runAutoTune {
		return errors.New("--autotune and --autotune-vnext are distinct modes")
	}
	hasTarget := strings.TrimSpace(autoTuneVNextTarget) != ""
	hasPreset := strings.TrimSpace(servicePreset) != ""
	if hasTarget && hasPreset {
		return errors.New("--autotune-vnext-target and --service-preset are mutually exclusive")
	}
	if !hasTarget && !hasPreset {
		return errors.New("--autotune-vnext requires --autotune-vnext-target or --service-preset")
	}
	if hasPreset {
		if _, _, err := lookupProductServiceGraphPreset(servicePreset); err != nil {
			return err
		}
	}
	return nil
}

func validateServiceApply(vnext bool, preset, id string, duration time.Duration) error {
	if id == "" {
		return nil
	}
	if !vnext || strings.TrimSpace(preset) == "" || duration <= 0 {
		return errors.New("--apply-service-strategy requires --autotune-vnext, --service-preset and a positive --run-duration")
	}
	spec, _, err := lookupProductServiceGraphPreset(preset)
	if err != nil {
		return err
	}
	catalog, err := productionVNextStrategyCatalog(spec.Nodes[0].Host)
	if err != nil || indexOfCatalogStrategy(catalog, id) < 0 {
		return errors.New("unknown service strategy ID")
	}
	return nil
}

// Return failures to the caller so cleanup runs before the process exits.
func runHeadlessMode(profileName string, runAutoTune, runAutoTuneVNext bool, autoTuneVNextTarget, servicePreset, applyServiceStrategy string, autoTuneVNextControls stringList, debugMode bool, runDuration time.Duration) error {
	attachConsole()

	if err := validateAutoTuneVNextCLIOptions(runAutoTune, runAutoTuneVNext, autoTuneVNextTarget, servicePreset); err != nil {
		return err
	}

	fmt.Println("\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("🚀 UNBOUND - Headless CLI Mode")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	// On Windows and Linux the engine cannot start without elevation. Check
	// before extracting assets or refreshing lists so an unprivileged CLI call
	// fails immediately without network or filesystem side effects.
	if runtime.GOOS != "darwin" {
		hasPriv, err := checkAdminPrivileges()
		if err != nil {
			return fmt.Errorf("Failed to check privileges: %w", err)
		}
		if !hasPriv {
			if runtime.GOOS == "windows" {
				return errors.New("Administrator privileges required. Run as administrator.")
			}
			return errors.New("Root privileges required. Re-run with sudo.")
		}
	}

	manager, assets := newHeadlessManager(debugMode)
	defer func() { _ = engine.CleanupExtractedAssets() }()
	if runAutoTuneVNext {
		svc := newProductVNextService(manager, assets)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if strings.TrimSpace(servicePreset) != "" {
			if applyServiceStrategy != "" {
				if _, exists, err := loadVNextManagedState(); err != nil || exists {
					return errors.New("temporary activation requires no saved single-host strategy")
				}
				if _, exists, err := loadVNextGraphState(); err != nil || exists {
					return errors.New("temporary activation requires no saved service strategy")
				}
			}
			result, err := svc.RunServiceGraph(ctx, servicePreset, applyServiceStrategy, nil)
			if err != nil {
				return fmt.Errorf("AutoTune vNext service preset failed: %w", err)
			}
			if result.Applied {
				timer := time.NewTimer(runDuration)
				select {
				case <-ctx.Done():
				case <-timer.C:
				}
				timer.Stop()
				if err := svc.RevertServiceGraph(context.Background()); err != nil {
					return fmt.Errorf("ServiceGraph restore failed: %w", err)
				}
				result.Applied = false
				result.Summary = "Временная стратегия отключена, исходное состояние восстановлено."
			}
			return writeVNextResult(result.Status, result)
		}
		result := svc.Run(ctx, AutoTuneVNextRequest{Target: autoTuneVNextTarget, Controls: []string(autoTuneVNextControls)})
		return writeVNextResult(result.Status, result)
	}

	engineNames := manager.GetEngineNames()
	if len(engineNames) == 0 {
		return fmt.Errorf("No bypass engine is available on %s", runtime.GOOS)
	}
	engineName := engineNames[0]

	if runAutoTune {
		fmt.Println("⚡ Running AutoTune benchmark in CLI mode...")
		provider := providers.NewAutoTuneProvider(assets.BinDir, assets.LuaDir, assets.ListDir, assets.EngineSHA256)
		if provider == nil {
			return fmt.Errorf("No engine provider available for AutoTune on %s", runtime.GOOS)
		}
		allProfiles := engine.PrepareAutoTuneProfiles(provider, assets.LuaDir)
		progressFn := func(step, total int, profile string, okCount, totalTargets int, msg string) {
			pct := (step * 100) / total
			barLen := 20
			filled := (pct * barLen) / 100
			bar := strings.Repeat("█", filled) + strings.Repeat("░", barLen-filled)
			fmt.Printf("\r[%s] %3d%% | [%d/%d] %s", bar, pct, step, total, msg)
		}
		result, err := engine.RunAutoTuneV2WithProgress(context.Background(), provider, allProfiles, progressFn)
		fmt.Println()
		if err != nil {
			category := "AUTOTUNE_INTERNAL_FAILURE"
			if strings.Contains(err.Error(), "AUTOTUNE_LIFECYCLE_FAILURE") {
				category = "AUTOTUNE_LIFECYCLE_FAILURE"
			}
			payload, _ := json.Marshal(map[string]any{
				"completed":                false,
				"cancelled":                result != nil && result.Cancelled,
				"profiles_total":           len(allProfiles),
				"profiles_attempted":       autoTuneCount(result, func(r *engine.AutoTuneResult) int { return r.ProfilesAttempted }),
				"profiles_completed":       autoTuneCount(result, func(r *engine.AutoTuneResult) int { return r.ProfilesCompleted }),
				"profiles_failed_to_start": autoTuneCount(result, func(r *engine.AutoTuneResult) int { return r.ProfilesFailedToStart }),
				"lifecycle_failures":       autoTuneCount(result, func(r *engine.AutoTuneResult) int { return r.LifecycleFailures }),
				"error_category":           category,
				"error":                    err.Error(),
			})
			fmt.Printf("AUTOTUNE_RESULT_JSON=%s\n", payload)
			return fmt.Errorf("AutoTune failed: %w", err)
		}
		payload, _ := json.Marshal(result)
		fmt.Printf("AUTOTUNE_RESULT_JSON=%s\n", payload)
		if result.NoActionNeeded {
			fmt.Println(result.Explanation)
			return nil
		}
		fmt.Printf("✅ AutoTune completed! Best profile: %s (score: %d)\n", result.ProfileName, result.Score)
		profileName = result.ProfileName
	} else if profileName != "" {
		profiles := manager.GetProfiles(engineName)
		resolved := resolveProfileAlias(profiles, profileName)
		if resolved != "" {
			profileName = resolved
		}
	} else if profileName == "" {
		profiles := manager.GetProfiles(engineName)
		if len(profiles) == 0 {
			return fmt.Errorf("Engine %q exposes no profiles", engineName)
		}

		fmt.Println("\nSelect a bypass profile to activate:")
		fmt.Println("  [A] AutoTune (Benchmark all profiles automatically)")
		for i, p := range profiles {
			fmt.Printf("  [%d] %s\n", i+1, p)
		}
		fmt.Printf("\nEnter choice [1-%d, A] (default: 1): ", len(profiles))

		var choice string
		fmt.Scanln(&choice)
		choice = strings.TrimSpace(strings.ToUpper(choice))

		if choice == "A" {
			fmt.Println("⚡ Starting AutoTune...")
			provider := providers.NewAutoTuneProvider(assets.BinDir, assets.LuaDir, assets.ListDir, assets.EngineSHA256)
			if provider == nil {
				return fmt.Errorf("No engine provider available for AutoTune on %s", runtime.GOOS)
			}
			allProfiles := engine.PrepareAutoTuneProfiles(provider, assets.LuaDir)
			result, err := engine.RunAutoTuneV2WithContext(context.Background(), provider, allProfiles)
			if err != nil {
				return fmt.Errorf("AutoTune failed: %w", err)
			}
			if result.NoActionNeeded {
				fmt.Println(result.Explanation)
				return nil
			}
			profileName = result.ProfileName
		} else {
			idx := 0
			if choice != "" {
				fmt.Sscanf(choice, "%d", &idx)
				idx--
			}
			if idx >= 0 && idx < len(profiles) {
				profileName = profiles[idx]
			} else {
				profileName = profiles[0]
			}
		}
	}
	fmt.Printf("Engine:  %s\n", engineName)
	fmt.Printf("Profile: %s\n", profileName)
	if debugMode {
		fmt.Println("Debug: ENABLED")
	}
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	hasPriv, err := manager.CheckPrivileges()
	if err != nil {
		return fmt.Errorf("Failed to check privileges: %w", err)
	}
	if !hasPriv {
		if runtime.GOOS == "windows" {
			return errors.New("Administrator privileges required. Run as administrator.")
		}
		return errors.New("Root privileges required. Re-run with sudo.")
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	ctx := context.Background()
	if err := manager.Start(ctx, engineName, profileName); err != nil {
		return fmt.Errorf("Failed to start engine: %w", err)
	}

	fmt.Println("✓ Engine started successfully")
	fmt.Println("Press Ctrl+C to stop...")

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		var lastPrintedCount int
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				logs := manager.GetLogs()
				if len(logs) > lastPrintedCount {
					for _, line := range logs[lastPrintedCount:] {
						fmt.Printf("[LOG] %s\n", line)
					}
					lastPrintedCount = len(logs)
				}
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				targets := []struct{ Name, URL string }{
					{"YouTube", "https://www.youtube.com"},
					{"Discord", "https://discord.com"},
				}
				var parts []string
				for _, t := range targets {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					lat, err := engine.SimplePing(ctx, t.URL)
					cancel()
					if err == nil {
						parts = append(parts, fmt.Sprintf("%s: %dms", t.Name, lat.Milliseconds()))
					} else {
						parts = append(parts, fmt.Sprintf("%s: BLOCKED", t.Name))
					}
				}
				fmt.Printf("[PING] %s\n", strings.Join(parts, " | "))
			}
		}
	}()
	if runDuration > 0 {
		timer := time.NewTimer(runDuration)
		defer timer.Stop()
		select {
		case <-sigChan:
		case <-timer.C:
			fmt.Printf("Run duration %s elapsed; stopping...\n", runDuration)
		}
	} else {
		<-sigChan
	}

	fmt.Println("\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("Shutting down gracefully...")
	close(done)

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- manager.Stop()
	}()

	select {
	case err := <-stopDone:
		if err != nil {
			return fmt.Errorf("Error stopping engine: %w", err)
		}
	case <-time.After(5 * time.Second):
		log.Printf("Warning: engine stop timed out after 5 seconds, forcing exit")
		os.Exit(1)
	}
	fmt.Println("✓ Engine stopped")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	return nil
}

func writeVNextResult(status string, result any) error {
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return fmt.Errorf("encode AutoTune vNext result: %w", err)
	}
	switch autotunevnext.Status(status) {
	case autotunevnext.StatusLifecycleFailed, autotunevnext.StatusStateRestoreFailed, autotunevnext.StatusPreflightFailed, autotunevnext.StatusCancelled:
		return fmt.Errorf("AutoTune vNext: %s", status)
	}
	return nil
}

func autoTuneCount(result *engine.AutoTuneResult, get func(*engine.AutoTuneResult) int) int {
	if result == nil {
		return 0
	}
	return get(result)
}

func resolveProfileAlias(available []string, input string) string {
	inputLower := strings.ToLower(strings.TrimSpace(input))
	if inputLower == "" {
		return ""
	}
	for _, p := range available {
		if strings.ToLower(p) == inputLower {
			return p
		}
	}
	for _, p := range available {
		if strings.Contains(strings.ToLower(p), inputLower) {
			return p
		}
	}
	keywords := map[string]string{
		"rec": "recommended", "univ": "universal", "alt1": "alternative 1",
		"alt2": "alternative 2", "alt3": "alternative 3", "adv1": "advanced 1",
		"adv2": "advanced 2", "adv3": "advanced 3", "adv4": "advanced 4", "adv5": "advanced 5",
		"ult": "ultimate", "disc": "discord", "yt": "youtube", "tg": "telegram",
	}
	if kw, ok := keywords[inputLower]; ok {
		for _, p := range available {
			if strings.Contains(strings.ToLower(p), kw) {
				return p
			}
		}
	}
	return input
}

func editBypassListCLI(listName string) {
	listsDir, err := engine.GetListsDir()
	if err != nil {
		fmt.Printf("❌ Ошибка получения директории списков: %v\n", err)
		return
	}
	targetPath := filepath.Join(listsDir, listName)
	if _, err := os.Stat(targetPath); os.IsNotExist(err) {
		_ = os.WriteFile(targetPath, []byte("# Добавьте домены/IP по одному на строку\n"), 0644)
	}

	fmt.Printf("Открываем %s...\n", targetPath)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("notepad", targetPath)
	case "darwin":
		cmd = exec.Command("open", "-e", targetPath)
	default:
		editor := os.Getenv("EDITOR")
		if editor == "" {
			editor = "nano"
		}
		cmd = exec.Command(editor, targetPath)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		fmt.Printf("Warning: не удалось открыть редактор: %v\nПуть к файлу: %s\n", err, targetPath)
	}
}

func setAutoStartCLI(enabled bool) error {
	app := NewApp()
	s, err := app.GetSettings()
	if err != nil {
		return err
	}
	if s.AutoStart == enabled {
		return appApplyAutoStart(enabled)
	}
	s.AutoStart = enabled
	return app.SaveSettings(s)
}

func toggleSecureDNSCLI() {
	app := NewApp()
	s, err := app.GetSettings()
	if err == nil {
		path, pathErr := dnsPath()
		if pathErr != nil {
			err = pathErr
		} else if j, loadErr := loadDNS(path); loadErr != nil {
			err = loadErr
		} else if j != nil && !s.SecureDNS {
			err = app.RecoverDNS()
		} else {
			s.SecureDNS = !s.SecureDNS
			err = app.SaveSettings(s)
		}
	}
	if err != nil {
		fmt.Printf("Ошибка переключения системного DNS: %v\n", err)
		return
	}
	fmt.Println("Системный DNS:", dnsStatusLabel())
}

func runControlCenterMenu(debugMode bool) {
	attachConsole()
	for {
		dnsStatus := dnsStatusLabel()

		fmt.Println("\n===================================================")
		fmt.Printf("  🚀 UNBOUND CONTROL CENTER v%s (%s/%s)\n", engine.Version, runtime.GOOS, runtime.GOARCH)
		fmt.Println("===================================================")
		fmt.Println(" [1] AutoTune — Автоматический поиск и запуск")
		fmt.Println(" [2] Запустить профиль по выбору")
		fmt.Println(" [3] Диагностика подключения (--test)")
		fmt.Println(" [4] Установить в автозапуск / службу")
		fmt.Println(" [5] Удалить из автозапуска / службы")
		fmt.Println(" [6] Редактировать список YouTube (youtube.txt)")
		fmt.Println(" [7] Редактировать список Discord (discord.txt)")
		fmt.Println(" [8] Редактировать список исключений (ipset-exclude.txt)")
		fmt.Printf(" [9] Переключить системный DNS (%s) [Текущий статус: %s]\n", strings.Join(engine.GetSecureDNSServers(), " / "), dnsStatus)
		fmt.Println(" [10] Проверить сетевое окружение")
		fmt.Println(" [11] Очистить кэш Discord")
		fmt.Println(" [12] Выход")
		fmt.Println("===================================================")
		fmt.Print("Выберите пункт меню (1-12): ")

		var choice string
		if _, err := fmt.Scanln(&choice); err != nil && choice == "" {
			return
		}
		choice = strings.TrimSpace(choice)

		switch choice {
		case "1", "2":
			if err := runHeadlessMode("", choice == "1", false, "", "", "", nil, debugMode, 0); err != nil {
				log.Fatal(err)
			}
			return
		case "3":
			runTestProbe()
		case "4":
			if err := setAutoStartCLI(true); err != nil {
				fmt.Printf("❌ Ошибка установки автозапуска: %v\n", err)
			} else {
				fmt.Println("✓ Автозапуск успешно установлен!")
			}
		case "5":
			if err := setAutoStartCLI(false); err != nil {
				fmt.Printf("❌ Ошибка удаления автозапуска: %v\n", err)
			} else {
				fmt.Println("✓ Автозапуск успешно удалён!")
			}
		case "6":
			editBypassListCLI("youtube.txt")
		case "7":
			editBypassListCLI("discord.txt")
		case "8":
			editBypassListCLI("ipset-exclude.txt")
		case "9":
			toggleSecureDNSCLI()
		case "10":
			conflicts := checkConflictsImpl()
			if len(conflicts) == 0 {
				fmt.Println("Известные сетевые инструменты не обнаружены.")
			} else {
				fmt.Println("Сетевое окружение (не означает конфликт):")
				for _, c := range conflicts {
					fmt.Println("  ", c)
				}
			}
		case "11":
			app := NewApp()
			res, err := app.ClearDiscordCache(false)
			if err != nil || (res != nil && res.Status == "FAILED") {
				fmt.Printf("❌ Ошибка очистки кэша Discord: %v\n", err)
			} else if res != nil {
				fmt.Printf("✓ %s\n", res.Message)
			} else {
				fmt.Println("✓ Кэш Discord очищен!")
			}
		case "12":
			return
		default:
			fmt.Println("Неверный выбор, попробуйте снова.")
		}
	}
}
