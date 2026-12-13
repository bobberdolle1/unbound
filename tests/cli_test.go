package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func engineStarted(output string) bool {
	return strings.Contains(output, "Engine started") ||
		strings.Contains(output, "started successfully") ||
		strings.Contains(output, "Press Ctrl+C")
}

func firstCLIProfile(t *testing.T, binary string) string {
	t.Helper()
	cmd := exec.Command(binary, "--list-profiles", "--json")
	cmd.Env = isolatedConfigEnv(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("could not list native profiles: %v\n%s", err, output)
	}
	var catalog map[string][]string
	if err := json.Unmarshal(output, &catalog); err != nil {
		t.Fatalf("invalid --list-profiles JSON: %v\n%s", err, output)
	}
	for _, profiles := range catalog {
		if len(profiles) > 0 {
			return profiles[0]
		}
	}
	t.Fatal("native profile catalog is empty")
	return ""
}

// A temporary HOME does not isolate system SOCKS, WinDivert or NFQUEUE.
func requirePhysicalCLI(t *testing.T) {
	t.Helper()
	if os.Getenv("UNBOUND_PHYSICAL_ACCEPT") != "1" {
		t.Skip("physical CLI activation requires UNBOUND_PHYSICAL_ACCEPT=1 on a lab host")
	}
}

func TestCLIHeadlessMode(t *testing.T) {
	requirePhysicalCLI(t)
	tempBinary := buildTestBinary(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	profileName := firstCLIProfile(t, tempBinary)

	t.Logf("Executing CLI mode with --cli --profile='%s' --debug", profileName)

	cmd := exec.CommandContext(ctx, tempBinary, "--cli", "--profile="+profileName, "--debug", "--run-duration=1s")
	cmd.Env = isolatedConfigEnv(t)
	outputBytes, err := cmd.CombinedOutput()
	outputStr := string(outputBytes)
	started := engineStarted(outputStr)
	cleanOutput := strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, outputStr)

	t.Logf("CLI Output (raw length: %d, cleaned length: %d):\n%s", len(outputStr), len(cleanOutput), cleanOutput)
	t.Logf("First 100 bytes (hex): %x", outputBytes[:min(100, len(outputBytes))])

	if !started {
		t.Fatalf("CLI exited before the engine reported a successful start: %v\n%s", err, cleanOutput)
	}

	t.Logf("Output contains UNBOUND: %v", strings.Contains(cleanOutput, "UNBOUND"))
	t.Logf("Output contains Profile: %v", strings.Contains(cleanOutput, "Profile"))
	t.Logf("Output contains Checking: %v", strings.Contains(cleanOutput, "Checking"))
	t.Logf("Output contains Engine: %v", strings.Contains(cleanOutput, "Engine"))

	if ctx.Err() == context.DeadlineExceeded {
		t.Fatal("CLI did not report a successful engine start before the timeout")
	}

	if err != nil {
		t.Fatalf("CLI exited with an error after startup: %v\n%s", err, cleanOutput)
	}

	if !strings.Contains(cleanOutput, "Debug: ENABLED") {
		t.Fatal("CLI did not enable debug mode")
	}
	if !strings.Contains(cleanOutput, "Engine stopped") || strings.Contains(cleanOutput, "Error stopping engine") {
		t.Fatal("CLI did not complete graceful engine shutdown")
	}

	t.Run("Console Attachment", func(t *testing.T) {
		cleanOutput := strings.Map(func(r rune) rune {
			if r < 32 && r != '\n' && r != '\r' && r != '\t' {
				return -1
			}
			return r
		}, outputStr)

		hasCliInit := strings.Contains(cleanOutput, "UNBOUND") ||
			strings.Contains(cleanOutput, "Headless CLI Mode") ||
			strings.Contains(cleanOutput, "Profile:")

		if !hasCliInit {
			t.Error("Output does not contain CLI mode initialization banner")
		}
	})

	t.Run("List Manager Initialization", func(t *testing.T) {
		cleanOutput := strings.Map(func(r rune) rune {
			if r < 32 && r != '\n' && r != '\r' && r != '\t' {
				return -1
			}
			return r
		}, outputStr)

		hasListCheck := strings.Contains(cleanOutput, "Checking for updated bypass lists") ||
			strings.Contains(cleanOutput, "lists") ||
			strings.Contains(cleanOutput, "discord") ||
			strings.Contains(cleanOutput, "telegram") ||
			strings.Contains(cleanOutput, "fallback") ||
			strings.Contains(cleanOutput, "Warning:")

		if !hasListCheck {
			t.Error("Output does not contain evidence of list manager initialization")
		}
	})

	t.Run("Engine Initialization", func(t *testing.T) {
		cleanOutput := strings.Map(func(r rune) rune {
			if r < 32 && r != '\n' && r != '\r' && r != '\t' {
				return -1
			}
			return r
		}, outputStr)

		hasEngineStart := engineStarted(cleanOutput)

		if !hasEngineStart {
			t.Error("Output does not contain evidence of engine initialization")
		}
	})

	t.Run("No Panic Detection", func(t *testing.T) {
		if strings.Contains(outputStr, "panic:") || strings.Contains(outputStr, "runtime error") {
			t.Error("Detected panic or runtime error in output")
		}
	})

	t.Run("Graceful Execution", func(t *testing.T) {
		if strings.Contains(outputStr, "fatal error") {
			t.Error("Detected fatal error in output")
		}
	})
}

func TestCLIWithInvalidProfile(t *testing.T) {
	requirePhysicalCLI(t)
	bin := buildTestBinary(t)
	out, code := runBinaryWithEnv(t, bin, 30*time.Second, isolatedConfigEnv(t),
		"--cli", "--profile=NonExistentProfile", "--run-duration=1s")
	if code <= 0 || !strings.Contains(out, "Failed to start engine:") ||
		!strings.Contains(out, "NonExistentProfile") || engineStarted(out) {
		t.Fatalf("expected rejection before engine activation, exit=%d\n%s", code, out)
	}
}
