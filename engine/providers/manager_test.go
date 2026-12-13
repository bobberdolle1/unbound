package providers

import (
	"context"
	"errors"
	"testing"
)

type fakeCallbackProvider struct {
	name           string
	profiles       []string
	status         Status
	currentProfile string
	stopErr        error
	ignoreStop     bool
}

func (f *fakeCallbackProvider) Name() string                     { return f.name }
func (f *fakeCallbackProvider) CheckPrivileges() (bool, error)   { return true, nil }
func (f *fakeCallbackProvider) GetProfiles() []string            { return append([]string(nil), f.profiles...) }
func (f *fakeCallbackProvider) GetStatus() Status                { return f.status }
func (f *fakeCallbackProvider) GetLogs() []string                { return nil }
func (f *fakeCallbackProvider) SetStatusCallback(func(Status))   {}
func (f *fakeCallbackProvider) SetLogCallback(func(string))      {}
func (f *fakeCallbackProvider) RegisterProfile(string, []string) {}
func (f *fakeCallbackProvider) CurrentProfile() string           { return f.currentProfile }
func (f *fakeCallbackProvider) Start(_ context.Context, p string) error {
	f.currentProfile = p
	f.status = StatusRunning
	return nil
}
func (f *fakeCallbackProvider) Stop() error {
	if f.stopErr != nil || f.ignoreStop {
		return f.stopErr
	}
	f.currentProfile = ""
	f.status = StatusStopped
	return nil
}

func TestProviderManagerRestartExited(t *testing.T) {
	for _, scenario := range []string{"running", "stopped", "crash", "uncertain", "cancelled", "explicit stop", "late stop"} {
		t.Run(scenario, func(t *testing.T) {
			m := NewProviderManager()
			p := &fakeCallbackProvider{name: "owned", profiles: []string{"other", "selected"}}
			m.Register(p)
			if err := m.Start(t.Context(), p.name, "selected"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "running":
			case "uncertain":
				p.status = StatusError
			case "explicit stop":
				if err := m.Stop(); err != nil {
					t.Fatal(err)
				}
			case "late stop":
				p.stopErr = errors.New("stop timeout")
				if m.Stop() == nil {
					t.Fatal("expected timeout")
				}
				p.status, p.currentProfile = StatusStopped, ""
			case "cancelled":
				cancel()
				p.status, p.currentProfile = StatusStopped, ""
			case "stopped":
				p.status, p.currentProfile = StatusStopped, ""
			case "crash":
				p.status, p.currentProfile = StatusError, ""
			}
			restarted, err := m.RestartExited(ctx)
			want := scenario == "stopped" || scenario == "crash"
			if err != nil || restarted != want {
				t.Fatalf("restarted=%t want=%t err=%v", restarted, want, err)
			}
			if want {
				if p.currentProfile != "selected" {
					t.Fatalf("switched profile to %s", p.currentProfile)
				}
				p.status, p.currentProfile = StatusStopped, ""
				if again, err := m.RestartExited(ctx); again || err != nil {
					t.Fatalf("repeated crash loop: %t %v", again, err)
				}
			}
		})
	}
}

func TestProviderManagerPreservesOwnerOnRejectedSwitch(t *testing.T) {
	for _, reason := range []string{"unknown", "cancelled", "stop failed", "still running", "error with child"} {
		t.Run(reason, func(t *testing.T) {
			m := NewProviderManager()
			first := &fakeCallbackProvider{name: "first"}
			next := &fakeCallbackProvider{name: "next", status: StatusStopped}
			m.Register(first)
			m.Register(next)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := m.Start(ctx, first.name, "Recommended"); err != nil {
				t.Fatal(err)
			}
			target := next.name
			switch reason {
			case "unknown":
				target = "not registered"
			case "cancelled":
				cancel()
			case "stop failed", "error with child":
				first.stopErr = errors.New("stop failed")
				if reason == "error with child" {
					first.status = StatusError
				}
			case "still running":
				first.ignoreStop = true
			}
			if err := m.Start(ctx, target, "other"); err == nil {
				t.Fatal("switch unexpectedly succeeded")
			}
			if m.ActiveEngineName() != first.name || m.ActiveProfileName() != "Recommended" || next.status != StatusStopped {
				t.Fatalf("lost original profile or started a second provider: first=%+v next=%+v", first, next)
			}
		})
	}
}

func TestProviderManagerCurrentProfileNameDelegatesEmptyEngineToActiveProvider(t *testing.T) {
	mgr := NewProviderManager()
	p1 := &fakeCallbackProvider{
		name:     "Zapret 2 (winws)",
		profiles: []string{"Recommended (hostfakesplit)", "Alternative 1 (multisplit)"},
		status:   StatusStopped,
	}
	p2 := &fakeCallbackProvider{
		name:     "Zapret 2 (nfqws2)",
		profiles: []string{"Ultimate Bypass (Multi-Strategy)"},
		status:   StatusStopped,
	}
	mgr.Register(p1)
	mgr.Register(p2)

	if got := mgr.CurrentProfileName(""); got != "" {
		t.Fatalf("CurrentProfileName(\"\") before start = %q, want empty", got)
	}

	if err := mgr.Start(context.Background(), p1.Name(), "Alternative 1 (multisplit)"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if got := mgr.CurrentProfileName(""); got != "Alternative 1 (multisplit)" {
		t.Fatalf("CurrentProfileName(\"\") = %q, want %q", got, "Alternative 1 (multisplit)")
	}
	if got := mgr.CurrentProfileName(p1.Name()); got != "Alternative 1 (multisplit)" {
		t.Fatalf("CurrentProfileName(%q) = %q, want %q", p1.Name(), got, "Alternative 1 (multisplit)")
	}
	if got := mgr.CurrentProfileName(p2.Name()); got != "" {
		t.Fatalf("CurrentProfileName(%q) for inactive engine = %q, want empty", p2.Name(), got)
	}
	if got := mgr.ActiveProfileName(); got != "Alternative 1 (multisplit)" {
		t.Fatalf("ActiveProfileName() = %q, want %q", got, "Alternative 1 (multisplit)")
	}

	if err := mgr.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if got := mgr.CurrentProfileName(""); got != "" {
		t.Fatalf("CurrentProfileName(\"\") after stop = %q, want empty", got)
	}
}
