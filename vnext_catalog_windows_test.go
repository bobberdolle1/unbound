//go:build windows

package main

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"unbound/engine"
	"unbound/engine/autotunevnext"
	"unbound/engine/backendcap"
	"unbound/engine/observatory"
)

// Exercise even the candidates which a successful earlier selection skips.
// This loads WinDivert on a dedicated host, but targets only TEST-NET-1 and
// generates no traffic. Reachability is tested separately by product AutoTune.
func TestPhysicalWindowsVNextCatalogLifecycle(t *testing.T) {
	if os.Getenv("UNBOUND_PHYSICAL_ACCEPT") != "1" {
		t.Skip("requires an isolated Windows lab with WinDivert privileges")
	}
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	manager, paths := newHeadlessManager(false)
	defer func() {
		if err := engine.CleanupExtractedAssets(); err != nil {
			t.Error(err)
		}
	}()
	runtime, err := autotunevnext.NewWindowsRuntime(autotunevnext.RuntimeOptions{Provider: newProductRuntimeProvider(manager), Assets: paths})
	if err != nil {
		t.Fatal(err)
	}
	var edges []autotunevnext.ServiceScopeEdge
	for i := 1; i <= autotunevnext.MaxServiceScopeEdges; i++ {
		edges = append(edges, autotunevnext.ServiceScopeEdge{IP: net.IPv4(192, 0, 2, byte(i)), Family: observatory.AddressFamilyIPv4})
	}
	for _, strategy := range productCatalog(t, "catalog.example.com") {
		if !t.Run(strategy.ID, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			const backend = backendcap.Zapret2Windows
			compiled := backendcap.Compile(strategy, backend)
			if compiled.Status != backendcap.StatusCompiled {
				t.Fatalf("compile: %s", compiled.Status)
			}
			check := runtime.Check(ctx, autotunevnext.HostPreflightRequest{Backend: backend, Requirements: compiled.DerivedRequirements, RequiredAssets: compiled.RequiredAssets, Capture: compiled.Plan.Capture})
			if check.Status != autotunevnext.PreflightSupported {
				t.Fatalf("preflight: %v", check.Reasons)
			}
			resolved, err := runtime.Resolve(ctx, backend, compiled.RequiredAssets)
			if err != nil {
				t.Fatal(err)
			}
			plan := compiled.Plan
			plan.EngineArgv, err = autotunevnext.MaterializeEngineArgv(plan.EngineArgv, resolved)
			if err != nil {
				t.Fatal(err)
			}
			candidate := autotunevnext.ExecutableCandidate{Strategy: strategy, Fingerprint: compiled.StrategyFingerprint, Backend: backend, Plan: plan, Assets: resolved, TargetEdges: edges}
			snapshot, err := runtime.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), autotunevnext.ManagedCleanupTimeout)
				defer stop()
				if err := runtime.Deactivate(cleanup); err != nil {
					t.Error(err)
				}
				if err := runtime.Restore(cleanup, snapshot); err != nil {
					t.Error(err)
				}
				if err := runtime.VerifyRestored(cleanup, snapshot); err != nil {
					t.Error(err)
				}
			}()
			if err := runtime.EstablishDirect(ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			if err := runtime.Activate(ctx, candidate); err != nil {
				t.Fatal(err)
			}
			if err := runtime.VerifyActive(ctx, candidate); err != nil {
				t.Fatal(err)
			}
		}) {
			break
		}
	}
}
