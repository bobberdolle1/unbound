package autotunevnext

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"unbound/engine/backendcap"
	"unbound/engine/observatory"
	"unbound/engine/strategyir"
)

type scopeResolverFixture struct {
	addresses []netip.Addr
	err       error
}

func (f scopeResolverFixture) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return f.addresses, f.err
}

func scopeTarget() Target {
	return Target{URL: "https://www.youtube.com/generate_204", Transport: observatory.TransportTCP, AddressFamily: observatory.AddressFamilyAny}
}

func TestScopeStopsAfterFirstVerifiedRecovery(t *testing.T) {
	req := request(tlsStrategy("first"), tlsStrategy("second"), tlsStrategy("third"))
	scope := ServiceScopeSnapshot{Target: req.Target, Edges: []ServiceScopeEdge{{IP: net.ParseIP("192.0.2.1"), Family: observatory.AddressFamilyIPv4}}}
	failure := observation("failed", false, "192.0.2.1", req.Target.URL)
	// Baseline, one unsuccessful comparison, then a verified recovery.
	observations := append([]observatory.ObservationResult{failure, failure, failure, failure}, verifiedSequence("fixed")...)
	executor := &fakeExecutor{}
	got := RunServiceScope(context.Background(), req, scope, &fakeObserver{results: observations}, executor, supportedPreflight{PreflightSupported}, fakeAssets{})
	if got.Status != StatusCompletedSelected || !got.StateRestored || len(got.Experiments) != 2 || got.SelectedStrategyID != got.Experiments[1].StrategyID || got.ServiceScope.Status != ServiceScopeVerifiedFixed {
		t.Fatalf("unexpected selection: %+v", got)
	}
	if countCalls(executor.calls, "activate") != 2 || countCalls(executor.calls, "deactivate") != 2 || countCalls(executor.calls, "restore") != 1 {
		t.Fatalf("unexpected candidate lifecycle: %v", executor.calls)
	}
}

func TestScopeRestoreFailureInvalidatesFirstVerifiedRecovery(t *testing.T) {
	req := request(tlsStrategy("first"), tlsStrategy("second"))
	scope := ServiceScopeSnapshot{Target: req.Target, Edges: []ServiceScopeEdge{{IP: net.ParseIP("192.0.2.1"), Family: observatory.AddressFamilyIPv4}}}
	observations := append([]observatory.ObservationResult{observation("base", false, "192.0.2.1", req.Target.URL)}, verifiedSequence("fixed")...)
	executor := &fakeExecutor{verifyRestoredErr: errors.New("profile not restored")}
	got := RunServiceScope(context.Background(), req, scope, &fakeObserver{results: observations}, executor, supportedPreflight{PreflightSupported}, fakeAssets{})
	if got.Status != StatusStateRestoreFailed || got.StateRestored || got.SelectedStrategyID != "" || got.SelectedFingerprint != "" || countCalls(executor.calls, "activate") != 1 {
		t.Fatalf("restore failure must invalidate selection: %+v calls=%v", got, executor.calls)
	}
}

type cancellingScopeObserver struct {
	cancel context.CancelFunc
	calls  int
}

func (o *cancellingScopeObserver) Observe(_ context.Context, url string, _ observatory.Options) (observatory.ObservationResult, error) {
	o.calls++
	if o.calls == 2 {
		o.cancel()
	}
	return observation("timeout", false, "192.0.2.1", url), nil
}

func TestScopeCancelledDuringClassifiedFailureDoesNotActivate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := request(tlsStrategy("first"))
	scope := ServiceScopeSnapshot{Target: req.Target, Edges: []ServiceScopeEdge{{IP: net.ParseIP("192.0.2.1"), Family: observatory.AddressFamilyIPv4}}}
	executor := &fakeExecutor{}
	got := RunServiceScope(ctx, req, scope, &cancellingScopeObserver{cancel: cancel}, executor, supportedPreflight{PreflightSupported}, fakeAssets{})
	if got.Status != StatusCancelled || !got.StateRestored || got.SelectedStrategyID != "" || countCalls(executor.calls, "activate") != 0 {
		t.Fatalf("cancelled run: %+v calls=%v", got, executor.calls)
	}
}

func TestResolveServiceScopeCanonicalDeduplicated(t *testing.T) {
	scope, err := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: []netip.Addr{netip.MustParseAddr("2001:db8::2"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("2001:db8::1")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(scope.Edges) != 4 || scope.Edges[0].IP.String() != "192.0.2.1" || scope.Edges[1].IP.String() != "192.0.2.2" || scope.Edges[2].IP.String() != "2001:db8::1" || scope.Edges[3].IP.String() != "2001:db8::2" {
		t.Fatalf("non-canonical scope: %#v", scope.Edges)
	}
	if scope.Fingerprint() == "" {
		t.Fatal("missing deterministic scope fingerprint")
	}
}

func TestResolveServiceScopeCanonicalizesHostsIPv4(t *testing.T) {
	ctx := context.Background()
	target := scopeTarget()
	target.AddressFamily = observatory.AddressFamilyIPv4
	native := netip.MustParseAddr("192.0.2.1")
	mapped := netip.MustParseAddr("::ffff:192.0.2.1")
	dns, err := ResolveServiceScope(ctx, target, scopeResolverFixture{addresses: []netip.Addr{native}})
	if err != nil {
		t.Fatal(err)
	}
	for _, addresses := range [][]netip.Addr{{mapped}, {mapped, native}} {
		scope, err := ResolveServiceScope(ctx, target, scopeResolverFixture{addresses: addresses})
		if err != nil {
			t.Fatal(err)
		}
		if len(scope.Edges) != 1 || len(scope.Edges[0].IP) != net.IPv4len || scope.Fingerprint() != dns.Fingerprint() {
			t.Fatalf("hosts and DNS produced different IPv4 scopes: %+v", scope.Edges)
		}
	}
	target.AddressFamily = observatory.AddressFamilyIPv6
	if _, err := ResolveServiceScope(ctx, target, scopeResolverFixture{addresses: []netip.Addr{mapped}}); !errors.Is(err, ErrServiceScopeEmpty) {
		t.Fatalf("IPv4-mapped address entered IPv6 scope: %v", err)
	}
}

func TestResolveServiceScopeFailsClosed(t *testing.T) {
	tooMany := make([]netip.Addr, MaxServiceScopeEdges+1)
	for i := range tooMany {
		tooMany[i] = netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
	}
	if _, err := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: tooMany}); !errors.Is(err, ErrServiceScopeTooLarge) {
		t.Fatalf("overflow err=%v", err)
	}
	if _, err := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{}); !errors.Is(err, ErrServiceScopeEmpty) {
		t.Fatalf("empty err=%v", err)
	}
	for _, address := range []netip.Addr{
		{}, netip.IPv4Unspecified(), netip.IPv6Unspecified(),
		netip.MustParseAddr("::ffff:0.0.0.0"), netip.MustParseAddr("::ffff:192.0.2.1%eth0"),
	} {
		if _, err := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: []netip.Addr{address}}); !errors.Is(err, ErrServiceScopeInvalid) {
			t.Fatalf("invalid address %v: %v", address, err)
		}
	}
}

func TestServiceScopeSubsetNeverAdmitsNewEdge(t *testing.T) {
	validated, _ := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")}})
	current, _ := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")}})
	if !current.IsSubsetOf(validated) {
		t.Fatal("removed edge rejected")
	}
	newEdge, _ := ResolveServiceScope(context.Background(), scopeTarget(), scopeResolverFixture{addresses: []netip.Addr{netip.MustParseAddr("192.0.2.3")}})
	if newEdge.IsSubsetOf(validated) {
		t.Fatal("new edge trusted")
	}
}

func TestAggregateServiceScope(t *testing.T) {
	fixed := aggregateServiceScope([]EdgeEvidence{{State: EdgeFixedByProfile}, {State: EdgeUnaffectedReachable}})
	if fixed.Status != ServiceScopeVerifiedFixed {
		t.Fatalf("fixed=%+v", fixed)
	}
	for _, edge := range []EdgeEvidence{{State: EdgeStillFailing}, {State: EdgeTargetRegression}, {State: EdgeInconclusive}} {
		got := aggregateServiceScope([]EdgeEvidence{{State: EdgeFixedByProfile}, edge})
		if got.Status == ServiceScopeVerifiedFixed {
			t.Fatalf("unsafe aggregate=%+v", got)
		}
	}
}

func TestRenderWindowsServiceScopeCaptureExactDeterministic(t *testing.T) {
	capture := exactCapture(backendcap.CaptureWinDivert, strategyir.IPFamilyAny, strategyir.DirectionOutbound, strategyir.PortRange{Start: 443, End: 443})
	edges := []ServiceScopeEdge{{IP: net.ParseIP("2001:db8::1"), Family: observatory.AddressFamilyIPv6}, {IP: net.ParseIP("192.0.2.2"), Family: observatory.AddressFamilyIPv4}, {IP: net.ParseIP("192.0.2.1"), Family: observatory.AddressFamilyIPv4}, {IP: net.ParseIP("192.0.2.2"), Family: observatory.AddressFamilyIPv4}}
	filter, err := RenderWindowsServiceScopeCapture(capture, edges)
	if err != nil || !strings.Contains(filter, "ip.DstAddr == 192.0.2.1") || !strings.Contains(filter, "ip.DstAddr == 192.0.2.2") || !strings.Contains(filter, "ipv6.DstAddr == 2001:db8::1") {
		t.Fatalf("filter=%q err=%v", filter, err)
	}
	if _, err := RenderWindowsServiceScopeCapture(capture, nil); err == nil {
		t.Fatal("accepted empty scope")
	}
}
