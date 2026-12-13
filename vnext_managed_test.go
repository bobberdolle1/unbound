package main

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"unbound/engine"
	"unbound/engine/autotunevnext"
	"unbound/engine/backendcap"
	"unbound/engine/observatory"
	"unbound/engine/strategyir"
)

type managedVNextSequenceObserver struct {
	results []observatory.ObservationResult
	calls   []observatory.Options
}

func (o *managedVNextSequenceObserver) Observe(_ context.Context, _ string, options observatory.Options) (observatory.ObservationResult, error) {
	o.calls = append(o.calls, options)
	if len(o.results) == 0 {
		return observatory.ObservationResult{}, errors.New("unexpected observation")
	}
	result := o.results[0]
	o.results = o.results[1:]
	return result, nil
}

type managedScopeHealthObserver struct {
	mu       sync.Mutex
	executor *productVNextNoopExecutor
	calls    []observatory.Options
}

func (o *managedScopeHealthObserver) Observe(_ context.Context, _ string, options observatory.Options) (observatory.ObservationResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, options)
	return managedVNextObservationAt(o.executor.processAlive, options.ResolvedIP.String()), nil
}

func (o *managedScopeHealthObserver) callCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.calls)
}

func managedVNextObservation(success bool) observatory.ObservationResult {
	now := time.Unix(0, 0).UTC()
	stages := []observatory.StageEvidence{
		{Stage: observatory.StageResolve, Status: observatory.StatusPass, StartedAt: now},
		{Stage: observatory.StageConnect, Status: observatory.StatusPass, StartedAt: now},
		{Stage: observatory.StageHello, Status: observatory.StatusPass, StartedAt: now},
	}
	classification, boundary := observatory.ClassTLSHandshakeTimeout, observatory.StageHandshake
	if success {
		stages = append(stages,
			observatory.StageEvidence{Stage: observatory.StageHandshake, Status: observatory.StatusPass, StartedAt: now},
			observatory.StageEvidence{Stage: observatory.StageHTTP, Status: observatory.StatusPass, StartedAt: now, HTTPStatus: 200, PathComplete: true},
		)
		classification, boundary = observatory.ClassSuccess, observatory.StageHTTP
	} else {
		stages = append(stages, observatory.StageEvidence{Stage: observatory.StageHandshake, Status: observatory.StatusTimeout, StartedAt: now, Class: observatory.ClassTLSHandshakeTimeout})
	}
	primary := 0
	return observatory.ObservationResult{
		SchemaVersion: observatory.SchemaVersion,
		StartedAt:     now,
		FinishedAt:    now.Add(time.Second),
		NetworkContext: observatory.NetworkContext{
			AddressFamily: observatory.AddressFamilyIPv4,
		},
		Target:              observatory.Target{URL: "https://target.test/", Hostname: "target.test", Port: "443", RequestedProtocol: observatory.TransportTCP},
		Attempts:            []observatory.ConnectionAttempt{{ResolvedIP: "192.0.2.1", AddressFamily: observatory.AddressFamilyIPv4, Transport: observatory.TransportTCP, Stages: stages}},
		PrimaryAttemptIndex: &primary,
		FinalBoundary:       boundary,
		Classification:      classification,
	}
}

func managedVNextObservationAt(success bool, edge string) observatory.ObservationResult {
	result := managedVNextObservation(success)
	result.Attempts[0].ResolvedIP = edge
	if net.ParseIP(edge).To4() == nil {
		result.Attempts[0].AddressFamily = observatory.AddressFamilyIPv6
		result.NetworkContext.AddressFamily = observatory.AddressFamilyIPv6
	}
	return result
}

type managedVNextRequestedAssets struct{}

func (managedVNextRequestedAssets) Resolve(_ context.Context, _ backendcap.Backend, ids []string) ([]autotunevnext.ResolvedAsset, error) {
	assets := make([]autotunevnext.ResolvedAsset, 0, len(ids))
	for _, id := range ids {
		assets = append(assets, autotunevnext.ResolvedAsset{ID: id, Kind: autotunevnext.AssetKindBlobSymbol, EngineValue: "test-" + id})
	}
	return assets, nil
}

func appliedManagedVNextService(t *testing.T) (*productVNextService, *productVNextNoopExecutor, *productVNextTestProvider) {
	t.Helper()
	manager, provider := productVNextTestManager(t)
	target, publicTarget, err := normalizeVNextTarget("https://target.test/")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := productionVNextStrategyCatalog("target.test")
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog=%v err=%v", catalog, err)
	}
	strategy := catalog[0]
	fingerprint, err := strategyir.Fingerprint(strategy)
	if err != nil {
		t.Fatal(err)
	}
	executor := &productVNextNoopExecutor{}
	observer := &managedVNextSequenceObserver{results: []observatory.ObservationResult{
		managedVNextObservation(false),
		managedVNextObservation(false),
		managedVNextObservation(true),
	}}
	service := newProductVNextServiceWith(manager, &engine.AssetPaths{}, productVNextDependencies{
		newRuntime: func(autotunevnext.RuntimeProvider, *engine.AssetPaths, func(autotunevnext.PhysicalLog)) (productVNextRuntime, error) {
			return productVNextRuntime{executor: executor, preflight: productVNextSupportedPreflight{}, backend: backendcap.Zapret2Windows}, nil
		},
		newResolver: func(*engine.AssetPaths) (autotunevnext.AssetResolver, error) {
			return managedVNextRequestedAssets{}, nil
		},
		observer: observer,
		run:      autotunevnext.RunCoordinated,
	})
	grant := verifiedSelectionGrant{token: "test-grant", target: target, publicTarget: publicTarget, strategyID: strategy.ID, fingerprint: fingerprint, backend: backendcap.Zapret2Windows, createdAt: time.Now(), expiresAt: time.Now().Add(time.Minute)}
	service.grants[grant.token] = grant
	if status := service.Apply(context.Background(), grant.token); status.State != "APPLIED" || !status.Active {
		t.Fatalf("apply status=%+v", status)
	}
	return service, executor, provider
}

type managedVNextScopeResolver struct {
	scope autotunevnext.ServiceScopeSnapshot
	err   error
}

func (r *managedVNextScopeResolver) ResolveServiceScope(context.Context, autotunevnext.Target) (autotunevnext.ServiceScopeSnapshot, error) {
	return r.scope, r.err
}

func serviceScopeForManagedTarget(target autotunevnext.Target, edges ...string) autotunevnext.ServiceScopeSnapshot {
	scope := autotunevnext.ServiceScopeSnapshot{Target: target}
	for _, edge := range edges {
		scope.Edges = append(scope.Edges, autotunevnext.ServiceScopeEdge{IP: net.ParseIP(edge), Family: observatory.AddressFamilyIPv4})
	}
	return scope
}

func appliedServiceScopeVNextService(t *testing.T) (*productVNextService, *productVNextNoopExecutor, *managedVNextScopeResolver, *managedVNextSequenceObserver) {
	t.Helper()
	manager, _ := productVNextTestManager(t)
	target, publicTarget, err := normalizeVNextTarget("https://target.test/")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := productionVNextStrategyCatalog("target.test")
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog=%v err=%v", catalog, err)
	}
	strategy := catalog[0]
	fingerprint, err := strategyir.Fingerprint(strategy)
	if err != nil {
		t.Fatal(err)
	}
	scopeResolver := &managedVNextScopeResolver{scope: serviceScopeForManagedTarget(target, "192.0.2.1")}
	executor := &productVNextNoopExecutor{}
	observer := &managedVNextSequenceObserver{results: []observatory.ObservationResult{
		managedVNextObservation(false),
		managedVNextObservation(true),
	}}
	service := newProductVNextServiceWith(manager, &engine.AssetPaths{}, productVNextDependencies{
		newRuntime: func(autotunevnext.RuntimeProvider, *engine.AssetPaths, func(autotunevnext.PhysicalLog)) (productVNextRuntime, error) {
			return productVNextRuntime{executor: executor, preflight: productVNextSupportedPreflight{}, backend: backendcap.Zapret2Windows}, nil
		},
		newResolver: func(*engine.AssetPaths) (autotunevnext.AssetResolver, error) {
			return managedVNextRequestedAssets{}, nil
		},
		scopeResolver: scopeResolver,
		observer:      observer,
		run:           autotunevnext.RunCoordinated,
	})
	grant := verifiedSelectionGrant{token: "scope-grant", target: target, publicTarget: publicTarget, strategyID: strategy.ID, fingerprint: fingerprint, backend: backendcap.Zapret2Windows, scope: scopeResolver.scope, createdAt: time.Now(), expiresAt: time.Now().Add(time.Minute)}
	service.grants[grant.token] = grant
	if status := service.Apply(context.Background(), grant.token); status.State != "APPLIED" || !status.Active {
		t.Fatalf("apply status=%+v", status)
	}
	return service, executor, scopeResolver, observer
}

func stubStartEngineRuntime(t *testing.T) {
	t.Helper()
	previousEventsEmit := appRuntimeEventsEmit
	previousLogError := appRuntimeLogError
	previousLogErrorf := appRuntimeLogErrorf
	previousLogInfo := appRuntimeLogInfo
	previousLogInfof := appRuntimeLogInfof
	appRuntimeEventsEmit = func(context.Context, string, ...interface{}) {}
	appRuntimeLogError = func(context.Context, string) {}
	appRuntimeLogErrorf = func(context.Context, string, ...interface{}) {}
	appRuntimeLogInfo = func(context.Context, string) {}
	appRuntimeLogInfof = func(context.Context, string, ...interface{}) {}
	t.Cleanup(func() {
		appRuntimeEventsEmit = previousEventsEmit
		appRuntimeLogError = previousLogError
		appRuntimeLogErrorf = previousLogErrorf
		appRuntimeLogInfo = previousLogInfo
		appRuntimeLogInfof = previousLogInfof
	})
}

func TestVerifiedGrantRequiresSelectedRestoredVerifiedOutcome(t *testing.T) {
	service := newProductVNextService(nil, nil)
	target, public, err := normalizeVNextTarget("https://target.test/path?secret=value")
	if err != nil {
		t.Fatal(err)
	}
	result := autotunevnext.Result{Status: autotunevnext.StatusCompletedSelected, StateRestored: true, Backend: backendcap.Zapret2Windows, SelectedStrategyID: "strategy", SelectedFingerprint: "fingerprint", Experiments: []autotunevnext.CandidateExperiment{{StrategyID: "strategy", Fingerprint: "fingerprint", Outcome: autotunevnext.OutcomeVerifiedFixed}}}
	token := service.issueVerifiedGrant(result, target, public, nil)
	if token == "" {
		t.Fatal("verified result did not receive a grant")
	}
	grant, err := service.resolveGrant(token)
	if err != nil || grant.strategyID != "strategy" || grant.publicTarget != "https://target.test/path" {
		t.Fatalf("grant=%#v err=%v", grant, err)
	}
	result.StateRestored = false
	if token := service.issueVerifiedGrant(result, target, public, nil); token != "" {
		t.Fatal("unrestored result received a grant")
	}
	result.StateRestored = true
	result.Experiments[0].Outcome = autotunevnext.OutcomeRegressionObserved
	if token := service.issueVerifiedGrant(result, target, public, nil); token != "" {
		t.Fatal("non-verified result received a grant")
	}
}

func TestExpiredAndConsumedGrantFailClosed(t *testing.T) {
	service := newProductVNextService(nil, nil)
	service.grants["expired"] = verifiedSelectionGrant{token: "expired", expiresAt: time.Now().Add(-time.Second)}
	if _, err := service.resolveGrant("expired"); err == nil {
		t.Fatal("expired grant was accepted")
	}
	service.grants["used"] = verifiedSelectionGrant{token: "used", expiresAt: time.Now().Add(time.Minute), consumed: true}
	if _, err := service.resolveGrant("used"); err == nil {
		t.Fatal("consumed grant was accepted")
	}
}

func TestManagedStateRoundTripAndCorruptionFailClosed(t *testing.T) {
	dir := t.TempDir()
	restore := engine.SetConfigDirForTest(dir)
	defer restore()
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/path", StrategyID: "strategy", Fingerprint: "fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	loaded, present, err := loadVNextManagedState()
	if err != nil || !present || loaded != state {
		t.Fatalf("loaded=%#v present=%t err=%v", loaded, present, err)
	}
	path, err := getVNextManagedStatePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadVNextManagedState(); err == nil {
		t.Fatal("corrupt state was accepted")
	}
	if err := clearVNextManagedState(); err != nil {
		t.Fatal(err)
	}
	if _, present, err := loadVNextManagedState(); err != nil || present {
		t.Fatalf("present=%t err=%v", present, err)
	}
}

func TestStartupRejectsCatalogFingerprintDrift(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/", StrategyID: "prod-tls-multisplit-1-v1", Fingerprint: "stale-fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	if got := newProductVNextService(nil, nil).RevalidateSaved(context.Background()); got.State != "SAVED_STRATEGY_STALE" {
		t.Fatalf("state=%#v", got)
	}
}

func TestShutdownPreservesDormantManagedIntentAndLegacyTakeoverClearsIt(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/", StrategyID: "strategy", Fingerprint: "fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx = context.Background()
	app.shutdown(context.Background())
	if _, present, err := loadVNextManagedState(); err != nil || !present {
		t.Fatalf("shutdown lost managed intent present=%t err=%v", present, err)
	}
	if err := app.disableManagedVNextIntent(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, present, err := loadVNextManagedState(); err != nil || present {
		t.Fatalf("legacy takeover retained managed intent present=%t err=%v", present, err)
	}
}

func TestManagedStatusReportsDormantIntent(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/", StrategyID: "strategy", Fingerprint: "fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	if got := newProductVNextService(nil, nil).Status(); got.State != "SAVED_REVALIDATION_PENDING" || got.Active || !got.NeedsRevalidation {
		t.Fatalf("status=%+v", got)
	}
}

func TestManualMutationCancelsStartupRevalidationBeforeLegacyTakeover(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/", StrategyID: "strategy", Fingerprint: "fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx = context.Background()
	app.assets = &engine.AssetPaths{}
	app.startManagedVNextRevalidation(context.Background())
	if !app.beginManualProfileChange() {
		t.Fatal("manual mutation was rejected")
	}
	app.endManualProfileChange()
	app.startupWG.Wait()
}

func TestExperimentWhileManagedActiveIsRejected(t *testing.T) {
	service := newProductVNextService(nil, nil)
	service.active = &managedVNextActivation{}
	result := service.Run(context.Background(), AutoTuneVNextRequest{Target: "https://target.test/"})
	if result.Status != string(autotunevnext.StatusInconclusive) || len(result.Limitations) != 1 || result.Limitations[0] != "MANAGED_ACTIVATION_ACTIVE" {
		t.Fatalf("result=%+v", result)
	}
}

func TestStartEngineMissingCustomScriptPreservesManagedStrategy(t *testing.T) {
	stubStartEngineRuntime(t)
	defer engine.SetConfigDirForTest(t.TempDir())()
	defer engine.GetLogger().Close()
	service, executor, provider := appliedManagedVNextService(t)
	app := NewApp()
	app.ctx = t.Context()
	app.manager = service.manager
	app.vNextService = service
	previous := appCheckAdminPrivileges
	appCheckAdminPrivileges = func() (bool, error) { return true, nil }
	defer func() { appCheckAdminPrivileges = previous }()
	before := len(executor.calls)
	if app.StartEngine(provider.Name(), "Custom Profile") == nil {
		t.Fatal("missing script unexpectedly launched")
	}
	if !service.Status().Active || len(executor.calls) != before {
		t.Fatalf("missing script displaced managed strategy: %v", executor.calls)
	}
}

func TestStartEngineTakesOverActiveManagedVNext(t *testing.T) {
	stubStartEngineRuntime(t)
	engine.GetLogger()
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, provider := appliedManagedVNextService(t)
	app := NewApp()
	app.ctx = context.Background()
	app.manager = service.manager
	app.vNextService = service
	previousCheck := appCheckAdminPrivileges
	appCheckAdminPrivileges = func() (bool, error) { return true, nil }
	defer func() { appCheckAdminPrivileges = previousCheck }()
	if err := app.StartEngine(provider.Name(), "profile-X"); err != nil {
		t.Fatalf("StartEngine: %v", err)
	}
	if status := service.Status(); status.State != "DIRECT" || status.Active {
		t.Fatalf("managed status=%+v", status)
	}
	if _, present, err := loadVNextManagedState(); err != nil || present {
		t.Fatalf("persisted state present=%t err=%v", present, err)
	}
	if len(executor.calls) < 6 || executor.calls[len(executor.calls)-2] != "restore" || executor.calls[len(executor.calls)-1] != "verify-restored" {
		t.Fatalf("executor calls=%v", executor.calls)
	}
}

func TestStartEngineClearsDormantManagedVNextIntent(t *testing.T) {
	stubStartEngineRuntime(t)
	engine.GetLogger()
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	manager, provider := productVNextTestManager(t)
	state := persistedVNextState{SchemaVersion: vNextManagedSchema, Enabled: true, Target: "https://target.test/", StrategyID: "strategy", Fingerprint: "fingerprint", Backend: string(backendcap.Zapret2Windows), SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := saveVNextManagedState(state); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx = context.Background()
	app.manager = manager
	previousCheck := appCheckAdminPrivileges
	appCheckAdminPrivileges = func() (bool, error) { return true, nil }
	defer func() { appCheckAdminPrivileges = previousCheck }()
	if err := app.StartEngine(provider.Name(), "profile-X"); err != nil {
		t.Fatalf("StartEngine: %v", err)
	}
	if _, present, err := loadVNextManagedState(); err != nil || present {
		t.Fatalf("persisted state present=%t err=%v", present, err)
	}
}

func TestStartEngineAbortsWhenManagedRestoreFails(t *testing.T) {
	stubStartEngineRuntime(t)
	engine.GetLogger()
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, provider := appliedManagedVNextService(t)
	executor.restoreErr = errors.New("restore")
	app := NewApp()
	app.ctx = context.Background()
	app.manager = service.manager
	app.vNextService = service
	previousCheck := appCheckAdminPrivileges
	appCheckAdminPrivileges = func() (bool, error) { return true, nil }
	defer func() { appCheckAdminPrivileges = previousCheck }()
	if err := app.StartEngine(provider.Name(), "profile-X"); err == nil {
		t.Fatal("StartEngine started legacy profile after failed managed restoration")
	}
	if status := service.Status(); status.State != "STATE_RESTORE_FAILED" || status.Active {
		t.Fatalf("managed status=%+v", status)
	}
	provider.mu.Lock()
	starts := append([]string(nil), provider.starts...)
	provider.mu.Unlock()
	if len(starts) != 1 {
		t.Fatalf("legacy start ran after failed restoration: starts=%v", starts)
	}
}

func TestRestoreFailureStatusStaysFactualUntilRetrySucceeds(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, _ := appliedManagedVNextService(t)
	executor.verifyRestoredErr = errors.New("verify restored")
	if status := service.Revert(context.Background()); status.State != "STATE_RESTORE_FAILED" || status.Active {
		t.Fatalf("initial restore status=%+v", status)
	}
	if status := service.Status(); status.State != "STATE_RESTORE_FAILED" || status.Active {
		t.Fatalf("sticky status=%+v", status)
	}
	executor.verifyRestoredErr = nil
	if status := service.Revert(context.Background()); status.State != "REVERTED" || status.Active {
		t.Fatalf("retry status=%+v", status)
	}
	if status := service.Status(); status.State != "DIRECT" || status.Active {
		t.Fatalf("final status=%+v", status)
	}
}

func TestActiveManagedShutdownPreservesIntent(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	app := NewApp()
	app.ctx = context.Background()
	app.manager = service.manager
	app.vNextService = service
	app.shutdown(context.Background())
	if _, present, err := loadVNextManagedState(); err != nil || !present {
		t.Fatalf("shutdown lost saved intent present=%t err=%v", present, err)
	}
	if status := service.Status(); status.State != "SAVED_REVALIDATION_PENDING" || status.Active || !status.NeedsRevalidation {
		t.Fatalf("shutdown status=%+v", status)
	}
}

func TestHealthFailureSuspendsAndPreservesIntent(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	service.deps.run = func(context.Context, autotunevnext.Request, autotunevnext.Observer, autotunevnext.Executor, autotunevnext.HostPreflight, autotunevnext.AssetResolver) (autotunevnext.Result, error) {
		return autotunevnext.Result{Status: autotunevnext.StatusCompletedNoActionNeeded, StateRestored: true}, nil
	}
	if status := service.RevalidateActive(context.Background()); status.State != "SAVED_NOT_CURRENTLY_NEEDED" || status.Active {
		t.Fatalf("health recovery status=%+v", status)
	}
	if _, present, err := loadVNextManagedState(); err != nil || !present {
		t.Fatalf("health recovery lost intent present=%t err=%v", present, err)
	}
}

func TestHealthRevalidationReactivatesExactSavedStrategy(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	state, present, err := loadVNextManagedState()
	if err != nil || !present {
		t.Fatalf("saved state present=%t err=%v", present, err)
	}
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	observer.results = []observatory.ObservationResult{
		managedVNextObservation(false),
		managedVNextObservation(false),
		managedVNextObservation(false),
		managedVNextObservation(true),
		managedVNextObservation(true),
	}
	service.deps.run = func(_ context.Context, request autotunevnext.Request, _ autotunevnext.Observer, _ autotunevnext.Executor, _ autotunevnext.HostPreflight, _ autotunevnext.AssetResolver) (autotunevnext.Result, error) {
		return autotunevnext.Result{
			Status:              autotunevnext.StatusCompletedSelected,
			StateRestored:       true,
			Backend:             backendcap.Zapret2Windows,
			SelectedStrategyID:  state.StrategyID,
			SelectedFingerprint: state.Fingerprint,
			Experiments:         []autotunevnext.CandidateExperiment{{StrategyID: state.StrategyID, Fingerprint: state.Fingerprint, Outcome: autotunevnext.OutcomeVerifiedFixed}},
		}, nil
	}
	if status := service.RevalidateActive(context.Background()); status.State != "APPLIED" || !status.Active || status.StrategyID != state.StrategyID {
		t.Fatalf("health revalidation status=%+v", status)
	}
}

func TestManagedHealthySameEdgeHealthy(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, _ := appliedManagedVNextService(t)
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	start := len(observer.calls)
	observer.results = []observatory.ObservationResult{managedVNextObservation(true)}
	if err := service.active.activation.VerifyActive(context.Background()); err != nil {
		t.Fatalf("product Apply returned with dead managed process: %v", err)
	}
	if !executor.processAlive {
		t.Fatal("product Apply did not retain an active managed process")
	}

	if !service.ManagedHealthy(context.Background()) {
		t.Fatal("managed health rejected the current exact edge")
	}
	if got := observer.calls[start]; len(got.ResolvedIP) != 0 || got.AddressFamily != observatory.AddressFamilyAny {
		t.Fatalf("health observation was not current-edge discovery: %#v", got)
	}
}

func TestManagedHealthyRejectsDeadManagedProcessBeforeObservation(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, _ := appliedManagedVNextService(t)
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	start := len(observer.calls)
	executor.processAlive = false

	if service.ManagedHealthy(context.Background()) {
		t.Fatal("managed health accepted a dead managed process")
	}
	if len(observer.calls) != start {
		t.Fatalf("managed health observed the network after the process gate: %v", observer.calls[start:])
	}
}

func TestManagedHealthEdgeDriftTriggersRevalidation(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	start := len(observer.calls)
	observer.results = []observatory.ObservationResult{managedVNextObservationAt(true, "192.0.2.2")}

	if service.ManagedHealthy(context.Background()) {
		t.Fatal("managed health accepted a changed target edge")
	}
	if got := observer.calls[start]; len(got.ResolvedIP) != 0 || got.AddressFamily != observatory.AddressFamilyAny {
		t.Fatalf("drift observation reused candidate edge: %#v", got)
	}
}

func TestEdgeDriftDirectNowWorksSuspends(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	observer.results = []observatory.ObservationResult{managedVNextObservationAt(true, "192.0.2.2")}
	if service.ManagedHealthy(context.Background()) {
		t.Fatal("changed target edge did not require revalidation")
	}
	service.deps.run = func(context.Context, autotunevnext.Request, autotunevnext.Observer, autotunevnext.Executor, autotunevnext.HostPreflight, autotunevnext.AssetResolver) (autotunevnext.Result, error) {
		return autotunevnext.Result{Status: autotunevnext.StatusCompletedNoActionNeeded, StateRestored: true}, nil
	}
	if status := service.RevalidateActive(context.Background()); status.State != "SAVED_NOT_CURRENTLY_NEEDED" || status.Active {
		t.Fatalf("drift revalidation status=%+v", status)
	}
}

func TestEdgeDriftReverifiedReappliesNewEdgeWithoutOldEdgeReuse(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _ := appliedManagedVNextService(t)
	state, present, err := loadVNextManagedState()
	if err != nil || !present {
		t.Fatalf("saved state present=%t err=%v", present, err)
	}
	observer := service.deps.observer.(*managedVNextSequenceObserver)
	observer.results = []observatory.ObservationResult{managedVNextObservationAt(true, "192.0.2.2")}
	if service.ManagedHealthy(context.Background()) {
		t.Fatal("changed target edge did not require revalidation")
	}
	start := len(observer.calls)
	observer.results = []observatory.ObservationResult{
		managedVNextObservationAt(false, "192.0.2.2"),
		managedVNextObservationAt(false, "192.0.2.2"),
		managedVNextObservationAt(false, "192.0.2.2"),
		managedVNextObservationAt(true, "192.0.2.2"),
		managedVNextObservationAt(true, "192.0.2.2"),
	}
	service.deps.run = func(_ context.Context, _ autotunevnext.Request, _ autotunevnext.Observer, _ autotunevnext.Executor, _ autotunevnext.HostPreflight, _ autotunevnext.AssetResolver) (autotunevnext.Result, error) {
		return autotunevnext.Result{
			Status:              autotunevnext.StatusCompletedSelected,
			StateRestored:       true,
			Backend:             backendcap.Zapret2Windows,
			SelectedStrategyID:  state.StrategyID,
			SelectedFingerprint: state.Fingerprint,
			Experiments:         []autotunevnext.CandidateExperiment{{StrategyID: state.StrategyID, Fingerprint: state.Fingerprint, Outcome: autotunevnext.OutcomeVerifiedFixed}},
		}, nil
	}
	if status := service.RevalidateActive(context.Background()); status.State != "APPLIED" || !status.Active {
		t.Fatalf("drift revalidation status=%+v", status)
	}
	service.mu.Lock()
	candidate := service.active.activation.Candidate()
	service.mu.Unlock()
	if got := candidate.TargetEdge.String(); got != "192.0.2.2" {
		t.Fatalf("reapplied candidate edge=%s", got)
	}
	for _, options := range observer.calls[start:] {
		if len(options.ResolvedIP) != 0 && options.ResolvedIP.String() == "192.0.2.1" {
			t.Fatalf("old edge was reused after drift: %#v", observer.calls[start:])
		}
	}
}

func TestQuitFailsafeDoesNotPreemptVNextCleanup(t *testing.T) {
	previousSchedule := appScheduleShutdownFailsafe
	previousExit := appForceProcessExit
	previousQuit := appRuntimeQuit
	t.Cleanup(func() {
		appScheduleShutdownFailsafe = previousSchedule
		appForceProcessExit = previousExit
		appRuntimeQuit = previousQuit
	})

	var scheduled time.Duration
	forcedExit := false
	quitCalled := false
	appScheduleShutdownFailsafe = func(delay time.Duration, _ func()) *time.Timer {
		scheduled = delay
		return nil
	}
	appForceProcessExit = func(int) { forcedExit = true }
	appRuntimeQuit = func(context.Context) { quitCalled = true }

	app := NewApp()
	app.ctx = context.Background()
	app.QuitApp()

	wantMinimum := autotunevnext.DefaultPolicy().MaxDuration + autotunevnext.ManagedCleanupTimeout + vNextShutdownFailsafeMargin
	if scheduled < wantMinimum {
		t.Fatalf("failsafe delay=%s, want at least %s", scheduled, wantMinimum)
	}
	if forcedExit {
		t.Fatal("QuitApp forced exit before graceful cleanup")
	}
	if !quitCalled {
		t.Fatal("QuitApp did not request graceful Wails shutdown")
	}
}

func TestServiceScopeManagedHealthRequiresFreshProofForNewEdge(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, resolver, observer := appliedServiceScopeVNextService(t)
	if !executor.processAlive {
		t.Fatal("service-scope Apply returned without an active managed process")
	}
	observer.results = []observatory.ObservationResult{managedVNextObservation(true)}
	if state := service.ManagedHealth(context.Background()); state != ManagedHealthHealthy {
		t.Fatalf("same-scope health=%s", state)
	}
	start := len(observer.calls)
	resolver.scope = serviceScopeForManagedTarget(resolver.scope.Target, "192.0.2.1", "192.0.2.2")
	if state := service.ManagedHealth(context.Background()); state != ManagedHealthNeedsRevalidation {
		t.Fatalf("new-edge health=%s", state)
	}
	if len(observer.calls) != start {
		t.Fatalf("new edge was observed under stale capture authority: %#v", observer.calls[start:])
	}
	if status := service.Status(); !status.NeedsRevalidation || status.State != "SERVICE_SCOPE_CHANGED_REVALIDATION_REQUIRED" {
		t.Fatalf("status=%+v", status)
	}
	if status := service.Suspend(context.Background()); status.State != "SAVED_REVALIDATION_PENDING" || status.Active {
		t.Fatalf("suspend status=%+v", status)
	}
}

func TestServiceScopeManagedHealthResolverFailureNeedsRevalidation(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, resolver, observer := appliedServiceScopeVNextService(t)
	resolver.err = errors.New("resolver unavailable")
	before := len(observer.calls)
	if state := service.ManagedHealth(context.Background()); state != ManagedHealthNeedsRevalidation {
		t.Fatalf("resolver failure health=%s", state)
	}
	if len(observer.calls) != before {
		t.Fatalf("health observed under unresolved scope: %#v", observer.calls[before:])
	}
	if status := service.Status(); !status.NeedsRevalidation || status.State != "SERVICE_SCOPE_CHANGED_REVALIDATION_REQUIRED" {
		t.Fatalf("status=%+v", status)
	}
	if status := service.Revert(context.Background()); status.State != "REVERTED" || status.Active {
		t.Fatalf("revert status=%+v", status)
	}
}

func TestServiceScopeManagedHealthReappearingValidatedButUncapturedEdgeNeedsRevalidation(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	manager, _ := productVNextTestManager(t)
	target, publicTarget, err := normalizeVNextTarget("https://target.test/")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := productionVNextStrategyCatalog("target.test")
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog=%v err=%v", catalog, err)
	}
	strategy := catalog[0]
	fingerprint, err := strategyir.Fingerprint(strategy)
	if err != nil {
		t.Fatal(err)
	}
	executor := &productVNextNoopExecutor{}
	resolver := &managedVNextScopeResolver{scope: serviceScopeForManagedTarget(target, "192.0.2.1", "192.0.2.2")}
	observer := &managedScopeHealthObserver{executor: executor}
	service := newProductVNextServiceWith(manager, &engine.AssetPaths{}, productVNextDependencies{
		newRuntime: func(autotunevnext.RuntimeProvider, *engine.AssetPaths, func(autotunevnext.PhysicalLog)) (productVNextRuntime, error) {
			return productVNextRuntime{executor: executor, preflight: productVNextSupportedPreflight{}, backend: backendcap.Zapret2Windows}, nil
		},
		newResolver: func(*engine.AssetPaths) (autotunevnext.AssetResolver, error) {
			return managedVNextRequestedAssets{}, nil
		},
		scopeResolver: resolver,
		observer:      observer,
		run:           autotunevnext.RunCoordinated,
	})
	grantScope := serviceScopeForManagedTarget(target, "192.0.2.1", "192.0.2.2", "192.0.2.3")
	service.grants["reappearing-capture-scope"] = verifiedSelectionGrant{
		token: "reappearing-capture-scope", target: target, publicTarget: publicTarget, strategyID: strategy.ID,
		fingerprint: fingerprint, backend: backendcap.Zapret2Windows, scope: grantScope,
		createdAt: time.Now(), expiresAt: time.Now().Add(time.Minute),
	}
	if status := service.Apply(context.Background(), "reappearing-capture-scope"); status.State != "APPLIED" || !status.Active {
		t.Fatalf("apply status=%+v", status)
	}
	service.mu.Lock()
	captured := service.active.activation.Candidate().TargetEdges
	service.mu.Unlock()
	if len(captured) != 2 || captured[0].IP.String() != "192.0.2.1" || captured[1].IP.String() != "192.0.2.2" {
		t.Fatalf("active capture=%#v", captured)
	}
	resolver.scope = grantScope
	before := observer.callCount()
	if state := service.ManagedHealth(context.Background()); state != ManagedHealthNeedsRevalidation {
		t.Fatalf("health=%s", state)
	}
	if got := observer.callCount() - before; got != 0 {
		t.Fatalf("health observed uncaptured reappearing edge: %d observations", got)
	}
	if status := service.Status(); !status.NeedsRevalidation || status.State != "SERVICE_SCOPE_CHANGED_REVALIDATION_REQUIRED" {
		t.Fatalf("status=%+v", status)
	}
	if status := service.Revert(context.Background()); status.State != "REVERTED" || status.Active {
		t.Fatalf("revert status=%+v", status)
	}
}

func TestServiceScopeManagedHealthAcceptsCurrentSubset(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, resolver, observer := appliedServiceScopeVNextService(t)
	resolver.scope = serviceScopeForManagedTarget(resolver.scope.Target, "192.0.2.1")
	observer.results = []observatory.ObservationResult{managedVNextObservation(true)}
	if state := service.ManagedHealth(context.Background()); state != ManagedHealthHealthy {
		t.Fatalf("subset health=%s", state)
	}
	if status := service.Revert(context.Background()); status.State != "REVERTED" || status.Active {
		t.Fatalf("revert status=%+v", status)
	}
}

func TestServiceScopeRestartDoesNotReuseRawEdges(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, _, _, _ := appliedServiceScopeVNextService(t)
	path, err := getVNextManagedStatePath()
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(persisted) == "" || containsAll(string(persisted), "192.0.2.1") {
		t.Fatalf("persisted state retained raw scope edges: %s", persisted)
	}
	restarted := newProductVNextService(nil, nil)
	if status := restarted.Status(); status.State != "SAVED_REVALIDATION_PENDING" || status.Active || !status.NeedsRevalidation {
		t.Fatalf("restart status=%+v", status)
	}
	if status := service.Suspend(context.Background()); status.State != "SAVED_REVALIDATION_PENDING" || status.Active {
		t.Fatalf("suspend status=%+v", status)
	}
}

type serviceScopeLifecycleObserver struct {
	executor *productVNextNoopExecutor
	target   string
}

func (o serviceScopeLifecycleObserver) Observe(_ context.Context, rawURL string, options observatory.Options) (observatory.ObservationResult, error) {
	edge := "192.0.2.2"
	if len(options.ResolvedIP) > 0 {
		edge = options.ResolvedIP.String()
	}
	if rawURL == o.target {
		return managedVNextObservationAt(o.executor.processAlive, edge), nil
	}
	return managedVNextObservationAt(true, edge), nil
}

func TestServiceScopeRevalidateUsesOnlyFreshCurrentScope(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	defer engine.GetLogger().Close()
	manager, _ := productVNextTestManager(t)
	target, publicTarget, err := normalizeVNextTarget("https://target.test/")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := productionVNextStrategyCatalog("target.test")
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog=%v err=%v", catalog, err)
	}
	strategy := catalog[0]
	fingerprint, err := strategyir.Fingerprint(strategy)
	if err != nil {
		t.Fatal(err)
	}
	executor := &productVNextNoopExecutor{}
	resolver := &managedVNextScopeResolver{scope: serviceScopeForManagedTarget(target, "192.0.2.1")}
	service := newProductVNextServiceWith(manager, &engine.AssetPaths{}, productVNextDependencies{
		newRuntime: func(autotunevnext.RuntimeProvider, *engine.AssetPaths, func(autotunevnext.PhysicalLog)) (productVNextRuntime, error) {
			return productVNextRuntime{executor: executor, preflight: productVNextSupportedPreflight{}, backend: backendcap.Zapret2Windows}, nil
		},
		newResolver: func(*engine.AssetPaths) (autotunevnext.AssetResolver, error) {
			return managedVNextRequestedAssets{}, nil
		},
		scopeResolver: resolver,
		observer:      serviceScopeLifecycleObserver{executor: executor, target: target.URL},
		run:           autotunevnext.RunCoordinated,
	})
	service.grants["scope-revalidate"] = verifiedSelectionGrant{
		token: "scope-revalidate", target: target, publicTarget: publicTarget, strategyID: strategy.ID,
		fingerprint: fingerprint, backend: backendcap.Zapret2Windows, scope: resolver.scope,
		createdAt: time.Now(), expiresAt: time.Now().Add(time.Minute),
	}
	if status := service.Apply(context.Background(), "scope-revalidate"); status.State != "APPLIED" || !status.Active {
		t.Fatalf("initial Apply=%+v", status)
	}
	resolver.scope = serviceScopeForManagedTarget(target, "192.0.2.2")
	if status := service.RevalidateActive(context.Background()); status.State != "APPLIED" || !status.Active {
		t.Fatalf("revalidate status=%+v", status)
	}
	service.mu.Lock()
	candidate := service.active.activation.Candidate()
	service.mu.Unlock()
	if len(candidate.TargetEdges) != 1 || candidate.TargetEdges[0].IP.String() != "192.0.2.2" {
		t.Fatalf("revalidation retained historical scope: %#v", candidate.TargetEdges)
	}
	if status := service.Revert(context.Background()); status.State != "REVERTED" || status.Active {
		t.Fatalf("revert status=%+v", status)
	}
}

func TestServiceScopeShutdownCleansManagedCaptureAndPreservesIntent(t *testing.T) {
	restore := engine.SetConfigDirForTest(t.TempDir())
	defer restore()
	service, executor, _, _ := appliedServiceScopeVNextService(t)
	app := NewApp()
	app.ctx = context.Background()
	app.manager = service.manager
	app.vNextService = service
	app.shutdown(context.Background())
	if executor.processAlive {
		t.Fatal("shutdown left service-scope managed process active")
	}
	if status := service.Status(); status.State != "SAVED_REVALIDATION_PENDING" || status.Active || !status.NeedsRevalidation {
		t.Fatalf("shutdown status=%+v", status)
	}
	path, err := getVNextManagedStatePath()
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if containsAll(string(persisted), "192.0.2.1") {
		t.Fatalf("shutdown persisted raw scope edge: %s", persisted)
	}
}
